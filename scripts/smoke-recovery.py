#!/usr/bin/env python3
"""真实子进程恢复验收：只终止本脚本创建的临时 Core/Platform，只访问本地 mock。"""
import base64
import http.client
import http.cookiejar
import importlib.util
import json
import os
from pathlib import Path
import secrets
import select
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.parse
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

ROOT = Path(__file__).resolve().parents[1]
sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location('platform_smoke_helpers', ROOT / 'scripts/smoke-platform.py')
helpers = importlib.util.module_from_spec(spec)
spec.loader.exec_module(helpers)


def until(description, condition, timeout=8):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        value = condition()
        if value:
            return value
        time.sleep(0.025)
    raise AssertionError('timed out: ' + description)


class ProviderState:
    def __init__(self):
        self.key = ''
        self.lock = threading.Lock()
        self.calls = {}
        self.holds = {}
        self.disconnected = set()

    def hold(self, name):
        with self.lock:
            self.holds[name] = threading.Event()

    def count(self):
        with self.lock:
            return sum(self.calls.values())

    def accepted(self, name):
        with self.lock:
            return self.calls.get(name, 0) == 1

    def release(self, name):
        self.holds[name].set()

    def release_all(self):
        with self.lock:
            for event in self.holds.values():
                event.set()


class Provider(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_POST(self):
        state = self.server.fixture
        body = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        name = body.get('user', 'explicit-test')
        with state.lock:
            state.calls[name] = state.calls.get(name, 0) + 1
            hold = state.holds.get(name)
        if self.headers.get('Authorization') != 'Bearer ' + state.key:
            self.send_error(401, 'wrong fixture credential')
            return
        stream = body.get('stream', False)
        try:
            if stream:
                self.send_response(200)
                self.send_header('Content-Type', 'text/event-stream')
                self.end_headers()
                self.wfile.write(b'data: {"choices":[{"delta":{"content":"fixture-start"}}]}\n\n')
                self.wfile.flush()
            while hold is not None and not hold.wait(0.025):
                readable, _, _ = select.select([self.connection], [], [], 0)
                if readable and not self.connection.recv(1, socket.MSG_PEEK):
                    with state.lock:
                        state.disconnected.add(name)
                    return
            if stream:
                self.wfile.write(b'data: {"choices":[],"usage":{"total_tokens":7}}\n\ndata: [DONE]\n\n')
            else:
                self.send_response(200)
                self.send_header('Content-Type', 'application/json')
                self.end_headers()
                self.wfile.write(b'{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"total_tokens":7}}')
        except (BrokenPipeError, ConnectionResetError):
            with state.lock:
                state.disconnected.add(name)


class RelayState:
    def __init__(self, port):
        self.port = port
        self.lock = threading.Lock()
        self.gate = None
        self.forwarded_apply = 0

    def arm(self, path, *, forward, sequence=0):
        gate = {'path': path, 'forward': forward, 'sequence': sequence,
                'entered': threading.Event(), 'release': threading.Event(), 'taken': False}
        with self.lock:
            self.gate = gate
        return gate

    def take(self, method, path, body):
        with self.lock:
            gate = self.gate
            if not gate or gate['taken'] or method != 'POST' or path != gate['path']:
                return None
            if gate['sequence'] and json.loads(body).get('sequence', 0) < gate['sequence']:
                return None
            gate['taken'] = True
            return gate


class AdminRelay(BaseHTTPRequestHandler):
    """只注入网络时序；Core 的配置提交、日志 ACK 和 Platform SQLite 都是真实实现。"""
    def log_message(self, *_):
        pass

    def do_GET(self):
        self.proxy()

    def do_POST(self):
        self.proxy()

    def proxy(self):
        state = self.server.fixture
        body = self.rfile.read(int(self.headers.get('Content-Length', 0)))
        gate = state.take(self.command, self.path, body)
        connection = None
        try:
            if gate and not gate['forward']:
                gate['entered'].set()
                if not gate['release'].wait(12):
                    raise AssertionError('unreleased pre-forward fixture gate')
                self.close_connection = True
                return
            connection = http.client.HTTPConnection('127.0.0.1', state.port, timeout=5)
            headers = {name: self.headers[name] for name in ('Authorization', 'Content-Type') if name in self.headers}
            if self.command == 'POST' and self.path == '/admin/v1/runtime/apply':
                with state.lock:
                    state.forwarded_apply += 1
            connection.request(self.command, self.path, body=body, headers=headers)
            response = connection.getresponse()
            raw = response.read(4 * 1024 * 1024 + 1)
            if len(raw) > 4 * 1024 * 1024:
                raise AssertionError('unexpected oversized fixture response')
            if gate:
                gate['entered'].set()
                if not gate['release'].wait(12):
                    raise AssertionError('unreleased post-commit fixture gate')
                # Core 已提交，连接关闭丢失响应；不能把临时失败改造成成功回执。
                self.close_connection = True
                return
            self.send_response(response.status)
            self.send_header('Content-Type', response.getheader('Content-Type', 'application/json'))
            self.send_header('Content-Length', str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)
        except (OSError, http.client.HTTPException):
            self.close_connection = True
        finally:
            if connection:
                connection.close()


class Inference:
    def __init__(self, base, key, name, stream=False):
        self.started, self.done = threading.Event(), threading.Event()
        self.status, self.request_id, self.body, self.error = None, None, b'', None
        self.thread = threading.Thread(target=self.run, args=(base, key, name, stream), daemon=True)
        self.thread.start()

    def run(self, base, key, name, stream):
        url = urllib.parse.urlsplit(base)
        connection = http.client.HTTPConnection(url.hostname, url.port, timeout=15)
        try:
            payload = {'model': 'service', 'messages': [{'role': 'user', 'content': 'fixture-content-not-retained'}], 'user': name, 'stream': stream}
            connection.request('POST', '/v1/chat/completions', body=json.dumps(payload), headers={'Content-Type': 'application/json', 'Authorization': 'Bearer ' + key})
            response = connection.getresponse()
            self.status, self.request_id = response.status, response.getheader('X-Request-ID')
            if stream and response.status == 200:
                self.body = response.readline()
                self.started.set()
            self.body += response.read(16384)
        except (OSError, http.client.HTTPException) as err:
            self.error = type(err).__name__
        finally:
            connection.close()
            self.done.set()

    def finish(self, *, success):
        assert self.done.wait(8), 'business request did not finish after process action'
        self.thread.join(timeout=1)
        if success:
            assert self.status == 200 and self.error is None and b'usage' in self.body, 'graceful completion lost its final response'
        else:
            assert b'usage' not in self.body and b'[DONE]' not in self.body, 'interrupted request invented a final result'


class Fixture:
    def __init__(self, tmp):
        self.tmp = Path(tmp)
        self.processes = []
        self.clients = []
        self.provider = ProviderState()
        self.mock = ThreadingHTTPServer(('127.0.0.1', 0), Provider)
        self.mock.fixture = self.provider
        self.core_port, self.admin_port, self.platform_port = helpers.free_port(), helpers.free_port(), helpers.free_port()
        self.core, self.admin, self.platform = (f'http://127.0.0.1:{p}' for p in (self.core_port, self.admin_port, self.platform_port))
        self.relay_state = RelayState(self.admin_port)
        self.relay = ThreadingHTTPServer(('127.0.0.1', 0), AdminRelay)
        self.relay.fixture = self.relay_state
        self.workers = []
        for server in (self.mock, self.relay):
            worker = threading.Thread(target=server.serve_forever, daemon=True)
            worker.start()
            self.workers.append(worker)
        self.env = os.environ.copy()
        for name in ('RECOVERY_DATA', 'RECOVERY_ADMIN', 'RECOVERY_WRITER', 'RECOVERY_SIGNING', 'RECOVERY_UPSTREAM', 'PLATFORM_ADMIN_PASSWORD'):
            self.env[name] = secrets.token_urlsafe(32)
        self.env['RECOVERY_MASTER'] = base64.b64encode(secrets.token_bytes(32)).decode()
        self.provider.key = self.env['RECOVERY_UPSTREAM']
        self.env.update(PLATFORM_LISTEN=f'127.0.0.1:{self.platform_port}', PLATFORM_PUBLIC_URL=self.platform,
                        PLATFORM_DB=str(self.tmp / 'platform.db'), PLATFORM_TIMEZONE='UTC', PLATFORM_ADMIN_USER='admin',
                        XROUTER_URL=self.core, XROUTER_ADMIN_URL=f'http://127.0.0.1:{self.relay.server_port}',
                        XROUTER_PLATFORM_ADMIN_KEY=self.env['RECOVERY_WRITER'], XROUTER_PLATFORM_API_KEY=self.env['RECOVERY_DATA'],
                        XROUTER_PLATFORM_SIGNING_KEY=self.env['RECOVERY_SIGNING'])
        config = {
            'schema_version': 'xrouter/v1', 'mode': 'managed',
            'server': {'listen': f'127.0.0.1:{self.core_port}', 'state_dir': str(self.tmp / 'core'), 'secret_key_env': 'RECOVERY_MASTER'},
            'admin': {'enabled': True, 'listen': f'127.0.0.1:{self.admin_port}', 'api_keys_env': 'RECOVERY_ADMIN', 'platform_keys_env': 'RECOVERY_WRITER'},
            'auth': {'api_keys_env': 'RECOVERY_DATA'}, 'managed': {'signing_key_env': 'RECOVERY_SIGNING'},
            'journal': {'max_bytes': 32768},
            'providers': {'mock': {'kind': 'openai', 'adapter': 'openai_http_v1', 'protocols': ['chat']}},
            'accounts': {'mock': {'provider': 'mock', 'base_url': f'http://127.0.0.1:{self.mock.server_port}/v1', 'credential_ref': {'env': 'RECOVERY_UPSTREAM'}}},
            'models': {'mock': {'capabilities': {'chat': True}, 'quality': 0.5}},
            'targets': {'target': {'model': 'mock', 'account': 'mock', 'upstream_model': 'mock', 'protocol': 'chat'}},
            'routes': {'direct': {'type': 'direct', 'target': 'target'}},
            'services': {},
        }
        self.path = self.tmp / 'config.json'
        self.path.write_text(json.dumps(config))
        self.log = open(self.tmp / 'process.log', 'wb')
        self.opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

    def start(self, component):
        command, base = ([str(ROOT / 'dist/xrouter'), '-config', str(self.path)], self.core) if component == 'core' else ([str(ROOT / 'dist/xrouter-platform')], self.platform)
        process = subprocess.Popen(command, env=self.env, stdout=self.log, stderr=self.log)
        self.processes.append(process)
        helpers.ready(base, process)
        setattr(self, component + '_process', process)
        if component == 'platform' and hasattr(self, 'key'):
            until('restarted Platform reconciliation', lambda: self.api('/api/usage')['last_sync'])
        return process

    def api(self, path, method='GET', body=None, expected=200, *, core=False):
        status, result = helpers.call(self.opener, self.admin if core else self.platform, path, method, body, self.env['RECOVERY_WRITER'] if core else None)
        assert status == expected, (path, status, 'unexpected fixture API status')
        return result

    def setup(self):
        self.start('core')
        self.start('platform')
        self.api('/api/login', 'POST', {'username': 'admin', 'password': self.env['PLATFORM_ADMIN_PASSWORD']})
        team = self.api('/api/teams', 'POST', {'name': 'Recovery'}, 201)['id']
        project = self.api('/api/projects', 'POST', {'name': 'Recovery', 'team_id': team}, 201)['id']
        self.app = self.api('/api/apps', 'POST', {'name': 'Recovery', 'project_id': project}, 201)['id']
        self.api('/api/services', 'POST', {'id': 'service', 'name': 'Recovery', 'route_id': 'direct', 'targets': ['target'], 'max_calls': 1}, 201)
        self.api('/api/grants', 'POST', {'team_id': team, 'service_id': 'service'}, 204)
        self.api('/api/grants', 'POST', {'app_id': self.app, 'service_id': 'service'}, 204)
        self.key = self.api('/api/keys', 'POST', {'name': 'Recovery', 'app_id': self.app}, 201)['key']
        self.provider.key = secrets.token_urlsafe(32)
        secret_id = self.api('/api/secrets', 'POST', {'value': self.provider.key}, 201)['id']
        manifest = self.api('/api/runtime/export')
        manifest['accounts']['mock']['credential_ref'] = {'secret': secret_id}
        release = self.api('/api/publish', 'POST', {'manifest': manifest, 'expected_revision': self.journal_status()['revision_id']})
        assert release['status'] == 'active'
        self.revision = release['revision']
        self.producer = self.journal_status()['journal']['producer_id']
        until('initial reconciliation', lambda: self.api('/api/usage')['last_sync'])

    def journal_status(self):
        return self.api('/admin/v1/runtime/status', core=True)

    def call(self, name, *, hold=False, stream=False):
        if hold:
            self.provider.hold(name)
        client = Inference(self.platform, self.key, name, stream)
        self.clients.append(client)
        if hold:
            until(name + ' provider dispatch', lambda: self.provider.accepted(name))
            if stream:
                assert client.started.wait(5), 'first SSE event was not forwarded before completion'
        return client

    def usage(self, attempts, known, unknown, pending=0):
        def check():
            result = self.api('/api/usage')
            s = result['summary'][0]
            return result if (s['attempts'], s['known_tokens'], s['unknown_attempts'], s['pending_attempts']) == (attempts, known, unknown, pending) else None
        result = until('complete usage reconciliation', check)
        assert result['timezone'] == 'UTC'
        assert len(result['data']) == attempts
        return result

    def caught_up(self, sequence):
        def check():
            result = self.journal_status()
            return result if result['journal']['acknowledged'] == sequence else None
        result = until('ACK after durable ingestion', check)
        assert result['journal']['last_sequence'] == sequence and result['journal']['producer_id'] == self.producer

    def kill(self, component):
        process = getattr(self, component + '_process')
        assert process.poll() is None, 'fixture process already exited before fault injection'
        process.kill()
        assert process.wait(timeout=5) == -signal.SIGKILL, 'expected actual SIGKILL exit'

    def close(self):
        self.provider.release_all()
        if self.relay_state.gate:
            self.relay_state.gate['release'].set()
        for process in reversed(self.processes):
            if process.poll() is None:
                process.terminate()
            try:
                process.wait(timeout=12)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait(timeout=5)
        for client in self.clients:
            client.thread.join(timeout=2)
        for server in (self.mock, self.relay):
            server.shutdown()
            server.server_close()
        for worker in self.workers:
            worker.join(timeout=2)
        self.log.close()


def run(f):
    f.setup()
    # Core 在已持久/已归集 started 后被强杀；两种协议输出阶段都不能自动重放。
    for i, stream in enumerate((False, True), 1):
        name = 'core-stream-crash' if stream else 'core-buffered-crash'
        client = f.call(name, hold=True, stream=stream)
        started = f.usage(i, 0, i, 1)
        record = next(json.loads(row['record']) for row in started['data'] if row['phase'] == 'started')
        assert record['runtime_revision'] == f.revision
        f.caught_up(2 * i - 1)
        f.kill('core')
        client.finish(success=False)
        f.start('core')
        result = f.usage(i, 0, i)
        final = next(json.loads(row['record']) for row in result['data'] if row['attempt_id'] == record['attempt_id'])
        assert final['phase'] == 'interrupted' and final['usage_state'] == 'unknown' and 'total_tokens' not in final
        assert final['request_id'] == record['request_id'] and final['runtime_revision'] == record['runtime_revision']
        assert f.journal_status()['revision_id'] == f.revision and f.provider.count() == i
        f.caught_up(2 * i)
    print('recovery: Core SIGKILL before headers / during SSE -> interrupted unknown; no replay', flush=True)

    client = f.call('platform-stream-crash', hold=True, stream=True)
    f.usage(3, 0, 3, 1)
    f.caught_up(5)
    wal = Path(f.env['PLATFORM_DB'] + '-wal')
    assert wal.exists() and wal.stat().st_size > 32, 'fixture did not exercise a WAL-backed database'
    f.kill('platform')
    client.finish(success=False)
    until('Core sees Platform disconnect', lambda: f.journal_status()['journal']['pending'] == 0)
    f.start('platform')
    result = f.usage(3, 0, 3)
    final = next(json.loads(row['record']) for row in result['data'] if row['request_id'] == client.request_id)
    assert final['phase'] == 'failed' and final['usage_state'] == 'unknown' and 'total_tokens' not in final
    f.caught_up(6)
    assert f.provider.count() == 3
    print('recovery: Platform SIGKILL preserves WAL/key/cursor and cancels Core stream', flush=True)

    # 持久游标先于 ACK；分别在 Core ACK 之前、Core 已 ACK 但响应丢失时强杀 Platform。
    for i, forward in enumerate((False, True), 4):
        gate = f.relay_state.arm('/admin/v1/events', forward=forward, sequence=2 * i)
        f.call('ack-after-core' if forward else 'ack-before-core').finish(success=True)
        assert gate['entered'].wait(8), 'collector did not reach the requested ACK boundary'
        f.usage(i, (i - 3) * 7, 3)
        assert f.journal_status()['journal']['acknowledged'] == (2 * i if forward else 2 * i - 2)
        f.kill('platform')
        gate['release'].set()
        f.start('platform')
        f.usage(i, (i - 3) * 7, 3)
        f.caught_up(2 * i)
        assert f.provider.count() == i
    print('recovery: kill after SQLite commit before/after Core ACK -> no lost or duplicate usage', flush=True)

    manifest = f.api('/api/runtime/export')
    manifest['models']['mock']['quality'] = 0.61
    gate = f.relay_state.arm('/admin/v1/runtime/apply', forward=True)
    publish_done = threading.Event()
    publication = {}
    def publish():
        try:
            publication['result'] = f.api('/api/publish', 'POST', {'manifest': manifest, 'expected_revision': f.revision})
        except (OSError, http.client.HTTPException):
            publication['disconnected'] = True
        finally:
            publish_done.set()
    thread = threading.Thread(target=publish, daemon=True)
    thread.start()
    assert gate['entered'].wait(8), 'publication did not reach Core commit'
    updated = f.journal_status()['revision_id']
    assert updated != f.revision
    f.kill('platform')
    gate['release'].set()
    assert publish_done.wait(5)
    thread.join(timeout=1)
    f.start('platform')
    def committed_release():
        rows = f.api('/api/releases')['data']
        return rows if any(row['status'] == 'active' and row['revision'] == updated for row in rows) else None
    releases = until('publication receipt reconciliation', committed_release)
    latest = next(row for row in releases if row['revision'] == updated)
    assert latest['core_operation_id'] and json.loads(latest['core_receipt'])['status'] == 'committed'
    assert f.relay_state.forwarded_apply == 2 and f.provider.count() == 5, 'publication was retried or invoked inference'
    f.revision = updated
    print('recovery: Platform killed after Core apply commit -> operation receipt, not re-apply', flush=True)

    client = f.call('capacity-active', hold=True)
    f.usage(6, 14, 4, 1)
    before = f.journal_status()['journal']['last_sequence']
    rejected = f.call('capacity-denied')
    rejected.finish(success=False)
    assert rejected.status == 502 and b'journal capacity' in rejected.body, 'journal reservation rejection is not diagnosable'
    assert f.provider.count() == 6 and f.journal_status()['journal']['last_sequence'] == before, 'capacity denial dispatched or fabricated an attempt'
    f.provider.release('capacity-active')
    client.finish(success=True)
    f.usage(6, 21, 3)
    f.caught_up(12)
    f.call('after-capacity').finish(success=True)
    f.usage(7, 28, 3)
    f.caught_up(14)
    print('recovery: full terminal reservation rejects new dispatch, active call completes, ACK restores capacity', flush=True)

    # 验证当前代码声明的优雅排空，而不把 SIGTERM 当作强制退出验收。
    for i, component in enumerate(('platform', 'core'), 8):
        name = component + '-graceful'
        client = f.call(name, hold=True)
        process = getattr(f, component + '_process')
        process.terminate()
        try:
            process.wait(timeout=0.4)
        except subprocess.TimeoutExpired:
            pass
        else:
            raise AssertionError(component + ' exited before its active request drained')
        f.provider.release(name)
        client.finish(success=True)
        assert process.wait(timeout=8) == 0, 'graceful shutdown failed'
        f.start(component)
        f.usage(i, (i - 3) * 7, 3)
        f.caught_up(2 * i)
    client = f.call('platform-drain-timeout', hold=True, stream=True)
    f.platform_process.terminate()
    assert f.platform_process.wait(timeout=13) == 0, 'drain deadline did not stop Platform'
    client.finish(success=False)
    until('drain deadline canceled Core', lambda: f.journal_status()['journal']['pending'] == 0)
    f.start('platform')
    result = f.usage(10, 42, 4)
    timed_out = next(json.loads(row['record']) for row in result['data'] if row['request_id'] == client.request_id)
    assert timed_out['phase'] == 'failed' and timed_out['usage_state'] == 'unknown'
    f.caught_up(20)
    assert f.provider.count() == 10 and all(value == 1 for value in f.provider.calls.values()), 'unexpected model replay'
    assert result['ingestion']['cursors'][0]['committed_sequence'] == 20
    serialized = json.dumps(result)
    assert all(value not in serialized for value in (f.provider.key, f.key, 'fixture-content-not-retained'))
    print('recovery smoke passed: 10 attempts / 42 known tokens / 4 unknown; Core/Platform SIGKILL, ACK gaps, publication receipt, journal capacity, graceful drains and timeout cancellation; local mocks only', flush=True)


def main():
    if os.name != 'posix':
        raise SystemExit('recovery smoke requires POSIX signals (macOS or Linux)')
    with tempfile.TemporaryDirectory(prefix='xrouter-recovery-smoke-') as tmp:
        fixture = Fixture(tmp)
        try:
            run(fixture)
        finally:
            fixture.close()


if __name__ == '__main__':
    main()
