#!/usr/bin/env python3
"""本地二进制集成验收；只访问临时 mock provider，不访问真实服务。"""
import base64
import hashlib
import http.cookiejar
import json
import os
from pathlib import Path
import re
import secrets
import socket
import sqlite3
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

ROOT = Path(__file__).resolve().parents[1]


class Synthesis:
    """参考模型分别返回独立内容，汇总模型等客户端读到首帧后才继续。"""
    first = b'data: {"choices":[{"delta":{"content":"writer-only"}}]}\n\n'
    tail = b'data: {"choices":[],"usage":{"total_tokens":5}}\n\ndata: [DONE]\n\n'

    def __init__(self):
        self.calls = []
        self.references = threading.Barrier(2, timeout=3)
        self.release = threading.Event()
        self.disconnected = threading.Event()

    def respond(self, handler, body):
        model = body['model']
        if model in ('mock-left', 'mock-right'):
            # 两个参考都到达后才返回，串行派发无法通过。
            try:
                self.references.wait()
            except threading.BrokenBarrierError:
                return
        if not body.get('stream'):
            answer = {'choices': [{'message': {'role': 'assistant', 'content': 'answer-' + model}, 'finish_reason': 'stop'}]}
            if model != 'mock-right':
                answer['usage'] = {'total_tokens': 5 if model == 'mock-writer' else 3}
            handler.wfile.write(json.dumps(answer).encode())
            return
        handler.wfile.write(self.first)
        handler.wfile.flush()
        if body['user'] == 'cancel':
            # 上游不再发送任何字节，直接观察客户端关闭是否一路传到此连接。
            handler.connection.settimeout(10)
            try:
                if not handler.connection.recv(1):
                    self.disconnected.set()
            except ConnectionResetError:
                self.disconnected.set()
            except socket.timeout:
                pass
        elif self.release.wait(timeout=10):
            handler.wfile.write(self.tail)


class Provider(BaseHTTPRequestHandler):
    calls = 0
    lock = threading.Lock()
    expected_key = None

    def log_message(self, *_):
        pass

    def do_GET(self):
        if self.path != '/v1/models':
            self.send_error(404)
            return
        self.send_response(200)
        self.send_header('Content-Type', 'application/json')
        self.end_headers()
        self.wfile.write(b'{"data":[{"id":"mock"}]}')

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        synthesis = getattr(self.server, 'synthesis', None)
        with Provider.lock:
            Provider.calls += 1
            if synthesis:
                synthesis.calls.append(body)
        if self.headers.get('Authorization') != 'Bearer ' + Provider.expected_key:
            self.send_error(401, 'unexpected credential version')
            return
        self.send_response(200)
        stream = body.get('stream', False)
        self.send_header('Content-Type', 'text/event-stream' if stream else 'application/json')
        self.end_headers()
        if synthesis and self.path == '/v1/chat/completions':
            synthesis.respond(self, body)
        elif self.path == '/v1/responses':
            outcome = body.get('metadata', {}).get('fixture_outcome', 'completed')
            response = {'id': 'resp_mock', 'object': 'response', 'status': outcome, 'output': []}
            if outcome != 'failed':
                response['usage'] = {'input_tokens': 5, 'output_tokens': 2, 'input_tokens_details': {'cached_tokens': 4}}
            if stream:
                event = {'type': 'response.' + outcome, 'response': response}
                self.wfile.write(('event: response.' + outcome + '\ndata: ' + json.dumps(event) + '\n\n').encode())
            else:
                self.wfile.write(json.dumps(response).encode())
        elif stream:
            self.wfile.write(b'data: {"choices":[{"delta":{"content":"ok"}}]}\n\n')
            self.wfile.write(b'data: {"choices":[],"usage":{"total_tokens":7}}\n\ndata: [DONE]\n\n')
        else:
            self.wfile.write(json.dumps({'id': 'mock', 'object': 'chat.completion', 'choices': [{'message': {'role': 'assistant', 'content': 'ok'}, 'finish_reason': 'stop'}], 'usage': {'total_tokens': 7}}).encode())


def free_port():
    with socket.socket() as s:
        s.bind(('127.0.0.1', 0))
        return s.getsockname()[1]


def call(opener, base, path, method='GET', body=None, key=None):
    headers = {'Content-Type': 'application/json'}
    if key:
        headers['Authorization'] = 'Bearer ' + key
    req = urllib.request.Request(base + path, data=None if body is None else json.dumps(body).encode(), headers=headers, method=method)
    try:
        with opener.open(req, timeout=10) as res:
            raw = res.read()
            if 'text/event-stream' in res.headers.get('Content-Type', ''):
                return res.status, raw.decode()
            return res.status, json.loads(raw) if raw else {}
    except urllib.error.HTTPError as exc:
        return exc.code, json.loads(exc.read())


def ready(base, process):
    for _ in range(100):
        if process.poll() is not None:
            raise AssertionError('temporary service exited before readiness')
        try:
            with urllib.request.urlopen(base + '/healthz', timeout=0.5) as response:
                if response.status == 200:
                    return
        except OSError:
            time.sleep(0.05)
    raise AssertionError('temporary service did not become ready')


def check_embedded_ui(base, prefix='/', *, previous=None):
    """完整读回入口及其引用的 JS/CSS，可跨重启比对内容。浏览器交互另行验证。"""
    fingerprints = {}

    def read(path, expected):
        with urllib.request.urlopen(base + path, timeout=5) as res:
            mime = res.headers.get_content_type()
            assert res.status == 200 and mime in expected, (path, mime)
            raw = res.read()
            size = res.headers.get('Content-Length')
            assert size is None or len(raw) == int(size), (path, 'content length mismatch')
            text = raw.decode('utf-8')
            assert text.strip(), (path, 'empty response')
            fingerprints[path] = hashlib.sha256(raw).digest()
            return text

    page = read(prefix, {'text/html'})
    assets = re.findall(r'(?:src|href)="([^"]+\.(?:js|css))"', page)
    assert {Path(path).suffix for path in assets} == {'.js', '.css'}, 'missing UI assets'
    for path in assets:
        assert path.startswith(prefix + 'assets/'), 'wrong UI base path'
        read(path, {'text/css'} if path.endswith('.css') else {'text/javascript', 'application/javascript'})
    if previous is not None:
        assert fingerprints == previous, 'HTTP assets changed after restart'
    return fingerprints


def check_synthesis(mock, api, platform, key, team, app, revision):
    manifest = api('/api/runtime/export')
    targets = []
    for name in ('left', 'right', 'writer', 'backup'):
        manifest['models'][name] = {'capabilities': {'chat': True}, 'quality': 0.5}
        targets.append('t-' + name)
        manifest['targets']['t-' + name] = {'model': name, 'account': 'mock', 'upstream_model': 'mock-' + name, 'protocol': 'chat'}
    manifest['routes']['compose'] = {'type': 'mov', 'flow': 'parallel_synthesize_v2', 'references': ['t-left', 't-right'],
                                     'aggregator': 't-writer', 'fallbacks': ['t-backup'], 'parallelism': 2}
    api('/api/services', 'POST', {'id': 'synthesis', 'name': 'Synthesis', 'route_id': 'compose', 'targets': targets, 'max_calls': 4}, 201)
    api('/api/grants', 'POST', {'team_id': team, 'service_id': 'synthesis'}, 204)
    release = api('/api/publish', 'POST', {'manifest': manifest, 'expected_revision': revision})
    assert release['status'] == 'active' and release['revision'] != revision
    assert api('/api/runtime')['revision_id'] == release['revision']
    path = '/v1/chat/completions'
    payload = {'model': 'synthesis', 'messages': [{'role': 'user', 'content': 'synthesis-question'}]}
    opener = urllib.request.build_opener()
    calls_before = Provider.calls
    status, _ = call(opener, platform, path, 'POST', payload, key)
    assert status == 403 and Provider.calls == calls_before, 'team grant alone dispatched synthesis'
    api('/api/grants', 'POST', {'app_id': app, 'service_id': 'synthesis'}, 204)

    mock.synthesis = fixture = Synthesis()
    request_ids = {}
    for mode in ('plain', 'cancel', 'stream'):
        body = dict(payload, user=mode, stream=mode != 'plain')
        if body['stream']:
            body['stream_options'] = {'include_usage': True}
        req = urllib.request.Request(platform + path, data=json.dumps(body).encode(),
                                     headers={'Authorization': 'Bearer ' + key, 'Content-Type': 'application/json'})
        with opener.open(req, timeout=5) as res:
            assert res.status == 200 and res.headers['X-XRouter-Target'] == 't-writer'
            request_id = res.headers.get('X-Request-ID')
            assert request_id and request_id not in request_ids
            request_ids[request_id] = mode
            if mode == 'plain':
                assert json.load(res)['choices'][0]['message']['content'] == 'answer-mock-writer'
            else:
                assert res.headers.get_content_type() == 'text/event-stream'
                assert res.read(len(fixture.first)) == fixture.first, 'missing live reducer event'
                if mode == 'stream':
                    fixture.release.set()
                    assert res.read() == fixture.tail, 'unexpected writer or incomplete SSE'
                else:
                    assert not fixture.disconnected.is_set(), 'reducer closed before client cancellation'
        if mode == 'cancel':
            assert fixture.disconnected.wait(timeout=5), 'downstream cancellation did not reach reducer'

        calls = [b for b in fixture.calls if b['user'] == mode]
        assert sorted(b['model'] for b in calls) == ['mock-left', 'mock-right', 'mock-writer']
        for b in calls:
            writer = b['model'] == 'mock-writer'
            assert b.get('stream', False) == (writer and mode != 'plain')
            assert b.get('stream_options') == (body.get('stream_options') if writer else None)
            messages = json.dumps(b['messages'])
            assert 'synthesis-question' in messages
            for ref in ('answer-mock-left', 'answer-mock-right'):
                assert (ref in messages) == writer, 'wrong reference input to synthesis'
    check_synthesis_usage(api, app, release['revision'], request_ids)
    assert Provider.calls == calls_before + 9 and len(fixture.calls) == 9, 'synthesis was replayed or skipped'
    del mock.synthesis
    print('platform synthesis passed: 3 requests, 9 attempts / 19 known tokens / 4 unknown, live reducer SSE and downstream cancellation')
    return release['revision']


def check_synthesis_usage(api, app, revision, request_ids):
    for _ in range(100):
        usage = api('/api/usage?service_id=synthesis&app_id=' + app)
        summary = usage['summary'][0]
        if summary['attempts'] >= 9 and not summary['pending_attempts']:
            break
        time.sleep(0.05)
    assert summary['attempts'] == 9 and summary['pending_attempts'] == 0, summary
    assert summary['known_tokens'] == 19 and summary['unknown_attempts'] == 4, summary
    assert len({row['attempt_id'] for row in usage['data']}) == 9
    plans = set()
    for request_id, mode in request_ids.items():
        rows = [row for row in usage['data'] if row['request_id'] == request_id]
        assert len(rows) == 3, (mode, 'missing or extra attempts')
        records = [json.loads(row['record']) for row in rows]
        plan_id = records[0]['plan_id']
        assert plan_id and plan_id not in plans
        plans.add(plan_id)
        expected = {'t-left': ('ref_0', 3), 't-right': ('ref_1', None), 't-writer': ('aggregate', None if mode == 'cancel' else 5)}
        assert {record['target_id'] for record in records} == set(expected)
        for row, record in zip(rows, records):
            node, tokens = expected[record['target_id']]
            phase = 'failed' if mode == 'cancel' and node == 'aggregate' else 'completed'
            assert record['request_id'] == request_id and record['attempt_id'] == row['attempt_id']
            assert record['app_id'] == row['app_id'] == app and record['service_id'] == row['service_id'] == 'synthesis'
            assert record['plan_id'] == plan_id and record['node_id'] == node and record['runtime_revision'] == revision
            assert record['account_id'] == record['provider_id'] == 'mock'
            assert record['status'] == 200 and record['phase'] == row['phase'] == phase
            assert record.get('total_tokens') == row['total_tokens'] == tokens
            assert record['usage_state'] == row['usage_state'] == ('unknown' if tokens is None else 'known')


def main():
    if not __debug__:
        raise SystemExit('smoke-platform.py requires Python assertions. Remove -O or -OO and unset PYTHONOPTIMIZE.')
    mock = ThreadingHTTPServer(('127.0.0.1', 0), Provider)
    worker = threading.Thread(target=mock.serve_forever, daemon=True)
    worker.start()
    processes = []
    try:
        with tempfile.TemporaryDirectory(prefix='xrouter-platform-smoke-') as tmp:
            core_port, admin_port, platform_port = free_port(), free_port(), free_port()
            core = f'http://127.0.0.1:{core_port}'
            admin = f'http://127.0.0.1:{admin_port}'
            platform = f'http://127.0.0.1:{platform_port}'
            env = os.environ.copy()
            for name in ('SMOKE_DATA', 'SMOKE_ADMIN', 'SMOKE_PLATFORM_ADMIN', 'SMOKE_SIGNING', 'SMOKE_UPSTREAM', 'SMOKE_CONSOLE', 'PLATFORM_ADMIN_PASSWORD'):
                env[name] = secrets.token_urlsafe(32)
            env['SMOKE_MASTER'] = base64.b64encode(secrets.token_bytes(32)).decode()
            if '--serve' in sys.argv:
                env['PLATFORM_ADMIN_PASSWORD'] = 'browser-smoke-only-123456'
                env['SMOKE_CONSOLE'] = 'browser-smoke-only-123456'
            cfg = {
                'schema_version': 'xrouter/v1', 'mode': 'managed',
                'server': {'listen': f'127.0.0.1:{core_port}', 'state_dir': tmp + '/core', 'secret_key_env': 'SMOKE_MASTER'},
                'admin': {'enabled': True, 'listen': f'127.0.0.1:{admin_port}', 'api_keys_env': 'SMOKE_ADMIN', 'platform_keys_env': 'SMOKE_PLATFORM_ADMIN'},
                'console': {'enabled': True, 'password_env': 'SMOKE_CONSOLE'},
                'auth': {'api_keys_env': 'SMOKE_DATA'}, 'managed': {'signing_key_env': 'SMOKE_SIGNING'},
                'providers': {'mock': {'kind': 'openai', 'adapter': 'openai_http_v1', 'protocols': ['chat']}},
                'accounts': {'mock': {'provider': 'mock', 'base_url': f'http://127.0.0.1:{mock.server_port}/v1', 'credential_ref': {'env': 'SMOKE_UPSTREAM'}}},
                'models': {'mock': {'capabilities': {'chat': True}, 'quality': 0.5}},
                'targets': {'target': {'model': 'mock', 'account': 'mock', 'upstream_model': 'mock', 'protocol': 'chat'}},
                'routes': {'direct': {'type': 'direct', 'target': 'target'}},
                'services': {'chat': {'route': 'direct', 'targets': ['target'], 'max_calls': 1}},
            }
            path = Path(tmp, 'config.json')
            path.write_text(json.dumps(cfg))
            log = open(Path(tmp, 'process.log'), 'wb')
            try:
                core_proc = subprocess.Popen([str(ROOT / 'dist/xrouter'), '-config', str(path)], env=env, stdout=log, stderr=log)
                processes.append(core_proc)
                ready(core, core_proc)
                env.update(PLATFORM_LISTEN=f'127.0.0.1:{platform_port}', PLATFORM_DB=tmp + '/platform.db', PLATFORM_PUBLIC_URL=platform,
                           XROUTER_URL=core, XROUTER_ADMIN_URL=admin, XROUTER_PLATFORM_ADMIN_KEY=env['SMOKE_PLATFORM_ADMIN'],
                           XROUTER_PLATFORM_API_KEY=env['SMOKE_DATA'], XROUTER_PLATFORM_SIGNING_KEY=env['SMOKE_SIGNING'], PLATFORM_ADMIN_USER='admin')
                env['PLATFORM_TIMEZONE'] = 'UTC'
                p = subprocess.Popen([str(ROOT / 'dist/xrouter-platform')], env=env, stdout=log, stderr=log)
                processes.append(p)
                ready(platform, p)
                if '--expect-web' in sys.argv:
                    check_embedded_ui(platform)
                    check_embedded_ui(admin, '/console/')
                opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
                def api(path, method='GET', data=None, expected=200):
                    status, value = call(opener, platform, path, method, data)
                    assert status == expected, (path, status, 'unexpected API result')
                    return value
                api('/api/login', 'POST', {'username': 'admin', 'password': env['PLATFORM_ADMIN_PASSWORD']})
                team = api('/api/teams', 'POST', {'name': 'Smoke team'}, 201)['id']
                project = api('/api/projects', 'POST', {'name': 'Smoke project', 'team_id': team}, 201)['id']
                app = api('/api/apps', 'POST', {'name': 'Smoke app', 'project_id': project}, 201)['id']
                api('/api/services', 'POST', {'id': 'chat', 'name': 'Chat', 'route_id': 'direct', 'targets': ['target'], 'max_calls': 1}, 201)
                api('/api/grants', 'POST', {'team_id': team, 'service_id': 'chat'}, 204)
                api('/api/grants', 'POST', {'app_id': app, 'service_id': 'chat'}, 204)
                key = api('/api/keys', 'POST', {'name': 'smoke', 'app_id': app}, 201)['key']
                first_secret = secrets.token_urlsafe(32)
                secret = api('/api/secrets', 'POST', {'value': first_secret}, 201)['id']
                Provider.expected_key = first_secret
                manifest = api('/api/runtime/export')
                manifest['accounts']['mock']['credential_ref'] = {'secret': secret}
                revision = api('/api/runtime')['revision_id']
                draft = api('/api/drafts', 'POST', {'manifest': manifest, 'base_revision': revision, 'expected_version': 0})
                release = api('/api/publish', 'POST', {'draft_id': draft['id'], 'draft_version': draft['version'], 'expected_revision': revision})
                assert release['status'] == 'active', 'publish was not confirmed active'
                discovered = api('/api/accounts/mock/discover-models', 'POST', {})
                assert discovered['models'] == ['mock'] and discovered['saved'] is False
                test_result = api('/api/targets/target/test', 'POST', {'confirm': True})
                assert test_result['ok'] is True
                # 等待归集器确认活动版本，不向真实供应商探测。
                time.sleep(1.2)
                payload = {'model': 'chat', 'messages': [{'role': 'user', 'content': 'hello'}]}
                status, response = call(opener, platform, '/v1/chat/completions', 'POST', payload, key)
                assert status == 200 and response['choices'][0]['message']['content'] == 'ok'
                status, response = call(opener, platform, '/v1/chat/completions', 'POST', dict(payload, stream=True), key)
                assert status == 200 and '[DONE]' in response
                status, response = call(opener, platform, '/v1/responses', 'POST', {'model': 'chat', 'input': 'hello'}, key)
                assert status == 200 and response['object'] == 'response', 'Responses shim did not execute'
                status, _ = call(opener, platform, '/v1/chat/completions', 'POST', dict(payload, xrouter={'target': 'target'}), key)
                assert status == 403, 'managed override escaped'
                for _ in range(50):
                    usage = api('/api/usage')
                    if usage['summary'][0]['known_tokens'] == 28:
                        break
                    time.sleep(0.1)
                assert usage['summary'][0]['known_tokens'] == 28, 'usage was not reconciled'
                assert Provider.calls == 4, 'unexpected duplicate upstream calls'
                # 同一 Core 进程热换凭据，再回滚；mock 实际校验命中的版本。
                first_revision = release['revision']
                second_secret = secrets.token_urlsafe(32)
                secret2 = api('/api/secrets', 'POST', {'value': second_secret}, 201)['id']
                manifest = api('/api/runtime/export')
                manifest['accounts']['mock']['credential_ref'] = {'secret': secret2}
                rotated = api('/api/publish', 'POST', {'manifest': manifest, 'expected_revision': first_revision})
                assert rotated['status'] == 'active' and rotated['revision'] != first_revision
                Provider.expected_key = second_secret
                status, _ = call(opener, platform, '/v1/chat/completions', 'POST', payload, key)
                assert status == 200, 'hot credential rotation did not reach provider'
                restored = api('/api/rollback', 'POST', {'expected_revision': rotated['revision']})
                assert restored['status'] == 'active' and restored['revision'] == first_revision
                Provider.expected_key = first_secret
                status, _ = call(opener, platform, '/v1/chat/completions', 'POST', payload, key)
                assert status == 200, 'rollback did not restore credential'
                # 保留状态目录和 SQLite，重启两个进程；不再次初始化账号或重放推理。
                p.terminate()
                p.wait(timeout=15)
                core_proc.terminate()
                core_proc.wait(timeout=15)
                core_proc = subprocess.Popen([str(ROOT / 'dist/xrouter'), '-config', str(path)], env=env, stdout=log, stderr=log)
                processes.append(core_proc)
                ready(core, core_proc)
                env.pop('PLATFORM_TIMEZONE')  # 重启必须读取已保存 UTC，而不是退回默认上海时区。
                p = subprocess.Popen([str(ROOT / 'dist/xrouter-platform')], env=env, stdout=log, stderr=log)
                processes.append(p)
                ready(platform, p)
                for _ in range(100):
                    if api('/api/usage')['last_sync']:
                        break
                    time.sleep(0.05)
                assert api('/api/runtime')['revision_id'] == first_revision, 'restart lost rollback revision'
                status, _ = call(opener, platform, '/v1/chat/completions', 'POST', payload, key)
                assert status == 200, 'restart lost credential or application Key'
                for _ in range(100):
                    usage = api('/api/usage')
                    if usage['summary'][0]['known_tokens'] == 49:
                        break
                    time.sleep(0.05)
                assert usage['summary'][0]['known_tokens'] == 49, 'restart lost or duplicated usage'
                assert usage['summary'][0]['attempts'] == 7 and Provider.calls == 7, 'restart replayed inference'
                # 稳定游标遍历全部尝试；汇总不随页面缩小，未知/估算不能混入已知。
                first_page = api('/api/usage?limit=3')
                usage_ids = [row['id'] for row in first_page['data']]
                cursor = first_page['next_cursor']
                while cursor is not None:
                    page = api(f'/api/usage?limit=3&before={cursor}')
                    assert page['summary'][0]['known_tokens'] == 49
                    usage_ids.extend(row['id'] for row in page['data'])
                    cursor = page['next_cursor']
                assert len(usage_ids) == len(set(usage_ids)) == 7, 'usage pagination skipped or duplicated attempts'
                assert first_page['period_basis'] == 'attempt_started'
                assert first_page['timezone'] == 'UTC', 'restart changed the saved organization timezone'
                assert first_page['summary'][0]['estimated_tokens'] == 0
                assert first_page['summary'][0]['unknown_attempts'] == 0
                assert first_page['ingestion']['cursors'][0]['committed_sequence'] == 14
                assert first_page['ingestion']['cursors'][0]['last_event_at'], 'ingestion progress missing'
                request_id = first_page['data'][0]['request_id']
                filtered = api('/api/usage?request_id=' + request_id)
                assert all(row['request_id'] == request_id for row in filtered['data'])
                assert api('/api/usage?request_id=no-such-request')['data'] == []
                api('/api/usage?from_month=2026-10&to_month=2026-09', expected=400)
                # 故障夹具：Platform 持久了发布意图，却在发送 Core 前退出。
                # 仅写临时测试数据库；真实恢复必须通过公开管理接口，不直接改发布状态。
                missed_id = 'op_' + secrets.token_urlsafe(32)
                with sqlite3.connect(env['PLATFORM_DB']) as fixture:
                    fixture.execute("INSERT INTO releases(id,status,expected_revision,revision,created_at,core_operation_id) VALUES('missed','unconfirmed',?,?,?,?)", (first_revision, first_revision, time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()), missed_id))
                recovered = api('/api/releases/missed/resolve', 'POST', {'confirm': True, 'expected_revision': first_revision})
                assert recovered['status'] == 'canceled', 'unobserved operation was not fenced'
                late_manifest = api('/api/runtime/export')
                late_manifest.pop('server')
                late_manifest.pop('admin')
                status, receipt = call(opener, admin, '/admin/v1/runtime/apply', 'POST', {'manifest': late_manifest, 'expected_active_revision': first_revision, 'operation_id': missed_id}, env['SMOKE_PLATFORM_ADMIN'])
                assert status == 409 and receipt['status'] == 'canceled', 'late publication bypassed tombstone'
                assert api('/api/runtime')['revision_id'] == first_revision
                with sqlite3.connect(env['PLATFORM_DB']) as fixture:
                    fixture.execute("INSERT INTO releases(id,status,expected_revision,revision,created_at) VALUES('legacy','unconfirmed',?,'rev_unknown',?)", (first_revision, time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())))
                legacy = api('/api/releases/legacy/resolve', 'POST', {'confirm': True, 'expected_revision': first_revision})
                assert legacy['status'] == 'resolved_unknown' and legacy['historical_outcome'] == 'unknown'
                assert Provider.calls == 7, 'publication recovery dispatched inference'
                # 原生 Responses 从应用 Key 经 Platform/Core 到 mock；终态元数据补拉到 SQLite。
                manifest = api('/api/runtime/export')
                manifest['providers']['mock']['protocols'] = ['chat', 'responses']
                manifest['models']['mock']['capabilities']['responses'] = True
                manifest['targets']['native'] = dict(manifest['targets']['target'], protocol='responses')
                manifest['routes']['native'] = {'type': 'direct', 'target': 'native'}
                api('/api/services', 'POST', {'id': 'responses', 'name': 'Responses', 'route_id': 'native', 'targets': ['native'], 'max_calls': 1}, 201)
                api('/api/grants', 'POST', {'team_id': team, 'service_id': 'responses'}, 204)
                api('/api/grants', 'POST', {'app_id': app, 'service_id': 'responses'}, 204)
                native = api('/api/publish', 'POST', {'manifest': manifest, 'expected_revision': first_revision})
                assert native['status'] == 'active'
                first_revision = native['revision']
                for stream, outcome in ((False, 'completed'), (True, 'completed'), (True, 'failed'), (True, 'incomplete')):
                    status, response = call(opener, platform, '/v1/responses', 'POST', {'model': 'responses', 'input': 'hello', 'stream': stream, 'metadata': {'fixture_outcome': outcome}}, key)
                    assert status == 200
                    assert 'response.' + outcome in response if stream else response['status'] == outcome
                for _ in range(100):
                    usage = api('/api/usage')
                    if usage['summary'][0]['attempts'] == 11 and usage['summary'][0]['pending_attempts'] == 0:
                        break
                    time.sleep(0.05)
                summary = usage['summary'][0]
                assert summary['attempts'] == 11 and summary['known_tokens'] == 70 and summary['unknown_attempts'] == 1, 'native response usage was lost, doubled, or unknown became zero'
                records = [json.loads(row['record']) for row in usage['data'] if row['service_id'] == 'responses']
                assert sorted(r['response_status'] for r in records) == ['completed', 'completed', 'failed', 'incomplete']
                assert all(r['status'] == 200 and r['phase'] == 'completed' and r['runtime_revision'] == first_revision for r in records), 'HTTP and generation outcomes or revisions were conflated'
                assert all('fixture_outcome' not in row['record'] for row in usage['data']), 'ordinary call content entered journal'
                assert Provider.calls == 11, 'response outcome replayed inference'
                first_revision = check_synthesis(mock, api, platform, key, team, app, first_revision)
                usage = api('/api/usage')
                summary = usage['summary'][0]
                assert summary['attempts'] == 20 and summary['known_tokens'] == 89 and summary['unknown_attempts'] == 5, summary
                assert usage['ingestion']['cursors'][0]['committed_sequence'] == 40
                temporary_key = api('/api/keys', 'POST', {'name': 'revoke-smoke', 'app_id': app}, 201)
                api('/api/keys/' + temporary_key['id'], 'DELETE', expected=204)
                status, _ = call(opener, platform, '/v1/models', key=temporary_key['key'])
                assert status == 401, 'reclaimed key retained access'
                api('/api/teams/' + team, 'PATCH', {'enabled': False}, 204)
                status, _ = call(opener, platform, '/v1/models', key=key)
                assert status == 401, 'disabled team retained access'
                audit = api('/api/audit?action=create_secret')['data']
                assert len(audit) == 4 and {row['outcome'] for row in audit} == {'intent', 'completed'}, 'secret audit lifecycle missing'
                serialized_audit = json.dumps(api('/api/audit')['data'])
                assert all(secret_value not in serialized_audit for secret_value in (first_secret, second_secret, key)), 'audit leaked credential'
                assert Provider.calls == 20, 'management query replayed inference'
                print('platform non-live integration smoke passed: drafts, publish, discovery, explicit test, grants, chat, SSE, Responses shim/native, rotation, rollback, restart, receipt recovery / late-submit fence / legacy unknown, 20 attempts / 89 known tokens / 5 unknown, native completed/failed/incomplete, saved UTC timezone, stable usage pagination / filtering / cursors, revoke, disable, audited management')
                if '--serve' in sys.argv:
                    api('/api/teams/' + team, 'PATCH', {'enabled': True}, 204)
                    with sqlite3.connect(env['PLATFORM_DB']) as fixture:
                        fixture.execute("INSERT INTO releases(id,status,expected_revision,revision,created_at,core_operation_id) VALUES('browser-pending','unconfirmed',?,?,?,?)", (first_revision, first_revision, time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()), 'op_' + secrets.token_urlsafe(32)))
                    print(f'BROWSER_SMOKE platform={platform} console={admin}/console/', flush=True)
                    while True:
                        time.sleep(1)
            finally:
                for p in reversed(processes):
                    if p.poll() is None:
                        p.terminate()
                    try:
                        p.wait(timeout=15)
                    except subprocess.TimeoutExpired:
                        p.kill()
                        p.wait()
                log.close()
    finally:
        mock.shutdown()
        mock.server_close()
        worker.join(timeout=2)


if __name__ == '__main__':
    main()
