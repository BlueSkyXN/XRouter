#!/usr/bin/env python3
"""Console 独立制品本地验收：没有 Platform 进程/数据库，只访问临时 mock。"""
import base64
import http.cookiejar
import importlib.util
import json
import os
from pathlib import Path
import secrets
import subprocess
import sys
import tempfile
import threading
import time
import urllib.parse
import urllib.request
from http.server import ThreadingHTTPServer

ROOT = Path(__file__).resolve().parents[1]
sys.dont_write_bytecode = True
# 复用本仓库 mock 和 HTTP 辅助逻辑；导入不会运行其 main 或启动 Platform。
spec = importlib.util.spec_from_file_location('platform_smoke_helpers', ROOT / 'scripts/smoke-platform.py')
helpers = importlib.util.module_from_spec(spec)
spec.loader.exec_module(helpers)


def main():
    provider = helpers.Provider
    provider.calls = 0
    mock = ThreadingHTTPServer(('127.0.0.1', 0), provider)
    worker = threading.Thread(target=mock.serve_forever, daemon=True)
    worker.start()
    processes = []
    try:
        with tempfile.TemporaryDirectory(prefix='xrouter-console-smoke-') as tmp:
            core_port, admin_port = helpers.free_port(), helpers.free_port()
            core, admin = f'http://127.0.0.1:{core_port}', f'http://127.0.0.1:{admin_port}'
            env = os.environ.copy()
            for key in ('CONSOLE_SMOKE_DATA', 'CONSOLE_SMOKE_ADMIN', 'CONSOLE_SMOKE_UPSTREAM', 'CONSOLE_SMOKE_PASSWORD'):
                env[key] = secrets.token_urlsafe(32)
            env['CONSOLE_SMOKE_MASTER'] = base64.b64encode(secrets.token_bytes(32)).decode()
            if '--serve' in sys.argv:
                env['CONSOLE_SMOKE_PASSWORD'] = 'browser-smoke-only-123456'
            provider.expected_key = env['CONSOLE_SMOKE_UPSTREAM']
            config = {
                'schema_version': 'xrouter/v1', 'mode': 'standalone',
                'server': {'listen': f'127.0.0.1:{core_port}', 'state_dir': tmp + '/core', 'secret_key_env': 'CONSOLE_SMOKE_MASTER'},
                'admin': {'enabled': True, 'listen': f'127.0.0.1:{admin_port}', 'api_keys_env': 'CONSOLE_SMOKE_ADMIN'},
                'console': {'enabled': True, 'password_env': 'CONSOLE_SMOKE_PASSWORD'},
                'auth': {'api_keys_env': 'CONSOLE_SMOKE_DATA'}, 'journal': {'enabled': True},
                'providers': {'mock': {'kind': 'openai', 'adapter': 'openai_http_v1', 'protocols': ['chat']}},
                'accounts': {'mock': {'provider': 'mock', 'base_url': f'http://127.0.0.1:{mock.server_port}/v1', 'credential_ref': {'env': 'CONSOLE_SMOKE_UPSTREAM'}}},
                'models': {'mock': {'capabilities': {'chat': True}, 'quality': 0.5}},
                'targets': {'target': {'model': 'mock', 'account': 'mock', 'upstream_model': 'mock', 'protocol': 'chat'}},
                'routes': {'direct': {'type': 'direct', 'target': 'target'}},
            }
            path = Path(tmp, 'config.json')
            path.write_text(json.dumps(config))
            with open(Path(tmp, 'process.log'), 'wb') as log:
                try:
                    def start():
                        p = subprocess.Popen([str(ROOT / 'dist/xrouter'), '-config', str(path)], env=env, stdout=log, stderr=log)
                        processes.append(p)
                        helpers.ready(core, p)
                        return p
                    process = start()
                    with urllib.request.urlopen(admin + '/console/', timeout=5) as res:
                        assert res.status == 200 and b'<script' in res.read(), 'Console assets must be bundled; build with make build-console'
                    opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
                    def api(path, method='GET', body=None, expected=200):
                        status, result = helpers.call(opener, admin, '/console/api' + path, method, body)
                        assert status == expected, (path, status, 'unexpected Console API result')
                        return result
                    api('/calls', expected=401)
                    api('/login', 'POST', {'password': 'wrong'}, expected=401)
                    api('/login', 'POST', {'password': env['CONSOLE_SMOKE_PASSWORD']})
                    status = api('/runtime/status')
                    assert status['mode'] == 'standalone' and status['persistent_state'] is True
                    for resource in ('providers', 'accounts', 'models', 'targets', 'pools', 'routes'):
                        assert resource in api('/' + resource)
                    assert api('/calls')['data'] == []
                    manifest = api('/runtime/export')
                    assert api('/validate', 'POST', manifest)['valid'] is True
                    assert api('/plan', 'POST', {'model': 'direct', 'body': {'messages': []}})['max_calls'] == 1
                    assert provider.calls == 0, 'read/validate/Plan invoked provider'

                    first_secret, second_secret = secrets.token_urlsafe(32), secrets.token_urlsafe(32)
                    first_ref = api('/secrets', 'POST', {'value': first_secret}, expected=201)['id']
                    manifest['accounts']['mock']['credential_ref'] = {'secret': first_ref}
                    def publish(manifest, expected):
                        candidate = {key: value for key, value in manifest.items() if key not in ('server', 'admin')}
                        operation = 'op_' + secrets.token_urlsafe(32)
                        result = api('/runtime/apply', 'POST', {'manifest': candidate, 'expected_active_revision': expected, 'operation_id': operation})
                        assert result['status'] == 'committed'
                        assert api('/runtime/operations/' + operation)['status'] == 'committed'
                        return result['revision_id']
                    first_revision = publish(manifest, status['revision_id'])
                    provider.expected_key = first_secret
                    request_ids = []
                    def inference(path='/v1/chat/completions', stream=False):
                        payload = {'model': 'direct', 'messages': [{'role': 'user', 'content': 'console-smoke-content-not-retained'}], 'stream': stream}
                        if path == '/v1/responses':
                            payload = {'model': 'direct', 'input': 'console-smoke-content-not-retained'}
                        request = urllib.request.Request(core + path, data=json.dumps(payload).encode(), headers={'Content-Type': 'application/json', 'Authorization': 'Bearer ' + env['CONSOLE_SMOKE_DATA']})
                        with urllib.request.urlopen(request, timeout=10) as response:
                            raw = response.read()
                            assert response.status == 200
                            assert b'[DONE]' in raw if stream else bool(json.loads(raw))
                            request_id = response.headers.get('X-Request-ID')
                            assert request_id, 'business response omitted trace request ID'
                            request_ids.append(request_id)
                    inference()
                    inference(stream=True)
                    inference('/v1/responses')
                    second_ref = api('/secrets', 'POST', {'value': second_secret}, expected=201)['id']
                    manifest['accounts']['mock']['credential_ref'] = {'secret': second_ref}
                    second_revision = publish(manifest, first_revision)
                    provider.expected_key = second_secret
                    inference()
                    rollback = api('/runtime/rollback', 'POST', {'expected_active_revision': second_revision, 'operation_id': 'op_' + secrets.token_urlsafe(32)})
                    assert rollback['status'] == 'committed' and rollback['revision_id'] == first_revision
                    provider.expected_key = first_secret
                    inference()

                    first = api('/calls?limit=2')
                    summary = first['summary']
                    assert summary['attempts'] == 5 and summary['known_tokens'] == 35 and summary['unknown_attempts'] == 0
                    attempts = [row['record']['attempt_id'] for row in first['data']]
                    cursor = first['next_cursor']
                    while cursor:
                        page = api('/calls?' + urllib.parse.urlencode({'limit': 2, 'cursor': cursor}))
                        attempts.extend(row['record']['attempt_id'] for row in page['data'])
                        cursor = page['next_cursor']
                    assert len(attempts) == len(set(attempts)) == 5
                    for i, request_id in enumerate(request_ids):
                        detail = api('/calls?' + urllib.parse.urlencode({'request_id': request_id}))
                        assert len(detail['data']) == 1
                        record = detail['data'][0]['record']
                        assert record['runtime_revision'] == (second_revision if i == 3 else first_revision)
                        assert record['phase'] == 'completed' and detail['data'][0]['start_retained']
                    serialized = json.dumps(api('/calls'))
                    assert all(value not in serialized for value in (first_secret, second_secret, env['CONSOLE_SMOKE_ADMIN'], 'console-smoke-content-not-retained'))

                    process.terminate(); process.wait(timeout=15)
                    process = start()
                    api('/calls', expected=401)
                    api('/login', 'POST', {'password': env['CONSOLE_SMOKE_PASSWORD']})
                    assert api('/runtime/status')['revision_id'] == first_revision
                    rebuilt = api('/calls')
                    assert rebuilt['summary'] == summary and provider.calls == 5, 'restart lost records or replayed inference'
                    assert {row['record']['attempt_id'] for row in rebuilt['data']} == set(attempts)
                    if '--serve' in sys.argv:
                        print(f'BROWSER_CONSOLE console={admin}/console/ (standalone, 5 attempts / 35 known tokens)', flush=True)
                        while True:
                            if '--control-stdin' in sys.argv:
                                command = sys.stdin.readline().strip()
                                if command == 'stop-core':
                                    process.terminate(); process.wait(timeout=15)
                                    print('FIXTURE core stopped', flush=True)
                                elif command == 'start-core':
                                    if process.poll() is not None:
                                        process = start()
                                    print(f'FIXTURE core ready; mock attempts={provider.calls}', flush=True)
                                elif command in ('quit', ''):
                                    return
                                else:
                                    print('FIXTURE commands: stop-core, start-core, quit', flush=True)
                                continue
                            time.sleep(1)
                    # 测试消费者先保存完整事件，再确认；Console 查询自身绝不确认。
                    events = api('/events?after=0&limit=200')
                    assert len(events['records']) == 10 and events['acknowledged'] == 0
                    with open(Path(tmp, 'consumed-events.json'), 'w') as consumed:
                        json.dump(events, consumed); consumed.flush(); os.fsync(consumed.fileno())
                    api('/events', 'POST', {'producer_id': events['producer_id'], 'sequence': events['next_cursor']}, expected=204)
                    pruned = api('/calls')
                    assert pruned['data'] == [] and pruned['retention']['history_pruned'] is True
                    api('/calls?' + urllib.parse.urlencode({'limit': 2, 'cursor': first['next_cursor']}), expected=409)
                    assert provider.calls == 5
                    print('Console standalone smoke passed: bundled UI, session, resources, validate/Plan zero calls, secret rotation, CAS apply/rollback, chat/SSE/Responses, actual revision lookup, pagination, restart, pruned cursor; 5 attempts / 35 known tokens; no Platform')
                finally:
                    for process in reversed(processes):
                        if process.poll() is None:
                            process.terminate()
                        try:
                            process.wait(timeout=15)
                        except subprocess.TimeoutExpired:
                            process.kill(); process.wait()
    finally:
        mock.shutdown(); mock.server_close(); worker.join(timeout=2)


if __name__ == '__main__':
    main()
