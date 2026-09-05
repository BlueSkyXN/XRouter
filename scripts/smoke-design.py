#!/usr/bin/env python3
"""Exercise the documented config with compiled XRouter and the local Python mock.
No external requests, real credentials, or deployment changes. Ports are temporary.
"""
import argparse
import contextlib
import json
import os
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import time
from urllib.error import HTTPError, URLError
from urllib.request import ProxyHandler, Request, build_opener

ROOT = Path(__file__).resolve().parents[1]
HTTP = build_opener(ProxyHandler({}))  # Never route the loopback exercise via proxy env.


def request(base, path, body=None, key=None):
    data = None if body is None else json.dumps(body).encode('utf-8')
    headers = {'Content-Type': 'application/json'}
    if key:
        headers['Authorization'] = 'Bearer ' + key
    try:
        with HTTP.open(Request(base + path, data=data, headers=headers), timeout=20) as response:
            status, payload = response.status, response.read()
    except HTTPError as exc:
        status, payload = exc.code, exc.read()
    if status != 200:
        raise RuntimeError(f'{path}: HTTP {status}: {payload[:1000]!r}')
    return json.loads(payload)


def wait_ready(base, process):
    end = time.monotonic() + 10
    while time.monotonic() < end:
        if process.poll() is not None:
            raise RuntimeError(f'child process exited {process.returncode}; inspect server logs')
        try:
            if request(base, '/healthz').get('ok') is True:
                return
        except (URLError, OSError, RuntimeError):
            pass
        time.sleep(.05)
    raise RuntimeError(f'not ready after 10s: {base}')


def ports(count):
    # Reserve distinct free ports together, then release immediately before startup.
    # A rare competing bind still fails visibly rather than reaching another service.
    with contextlib.ExitStack() as stack:
        sockets = [stack.enter_context(socket.socket()) for _ in range(count)]
        for sock in sockets:
            sock.bind(('127.0.0.1', 0))
        return [s.getsockname()[1] for s in sockets]


def run(binary, out):
    out.mkdir(parents=True, exist_ok=True)
    mock_port, public_port, admin_port = ports(3)
    base = f'http://127.0.0.1:{public_port}'
    admin = f'http://127.0.0.1:{admin_port}'
    cfg = json.loads((ROOT / 'examples/design/config.mock.json').read_text())
    cfg['server']['listen'] = f'127.0.0.1:{public_port}'
    cfg['admin']['listen'] = f'127.0.0.1:{admin_port}'
    cfg['accounts']['mock-local']['base_url'] = f'http://127.0.0.1:{mock_port}/v1'
    config_path = out / 'config.mock.runtime.json'
    config_path.write_text(json.dumps(cfg, ensure_ascii=False, indent=2) + '\n')
    env = dict(os.environ, XROUTER_DEMO_ADMIN_KEYS='demo-admin-key')
    processes = []
    records = []
    with contextlib.ExitStack() as stack:
        try:
            mock_log = stack.enter_context((out / 'mock.log').open('w'))
            mock = subprocess.Popen([sys.executable, str(ROOT / 'scripts/mock-provider.py'), '--port', str(mock_port)], stdout=mock_log, stderr=subprocess.STDOUT, cwd=ROOT)
            processes.append(mock)
            wait_ready(f'http://127.0.0.1:{mock_port}', mock)
            log = stack.enter_context((out / 'xrouter.log').open('w'))
            server = subprocess.Popen([str(binary), 'serve', '-config', str(config_path)], stdout=log, stderr=subprocess.STDOUT, env=env, cwd=ROOT)
            processes.append(server)
            wait_ready(base, server)
            for path in sorted((ROOT / 'examples/design').glob('chat.*.json')):
                body = json.loads(path.read_text())
                result = request(base, '/v1/chat/completions', body, 'demo-client-key')
                if not result.get('choices'):
                    raise RuntimeError(f'{path.name}: no chat choices')
                records.append({'example': path.name, 'route': body['model'], 'status': 200, 'response_model': result.get('model')})
            if len(records) != 16:
                raise RuntimeError(f'expected 16 documented Chat examples, got {len(records)}')
            result = request(base, '/v1/responses', json.loads((ROOT / 'examples/design/responses.auto.json').read_text()), 'demo-client-key')
            if result.get('object') != 'response' or not result.get('output'):
                raise RuntimeError('Responses example lost its output')
            records.append({'example': 'responses.auto.json', 'status': 200})
            body = json.loads((ROOT / 'examples/design/admin.plan.json').read_text())
            plan = request(admin, '/admin/v1/plan', body, 'demo-admin-key')
            if (plan.get('bound_scope') != 'core_strategy_only' or
                    plan.get('observations') != 'empty_static_snapshot' or
                    not plan.get('model_routing', {}).get('ScoreBreakdown')):
                raise RuntimeError(f'plan explanation missing: {plan}')
            (out / 'admin-plan.json').write_text(json.dumps(plan, ensure_ascii=False, indent=2) + '\n')
            records.append({'example': 'admin.plan.json', 'status': 200})
            report = {'mode': 'compiled XRouter + Python mock, loopback only', 'results': records, 'real_provider_calls': False}
            (out / 'results.json').write_text(json.dumps(report, ensure_ascii=False, indent=2) + '\n')
            print(f'PASS: {len(records)} HTTP examples (16 Chat, 1 Responses, 1 Admin plan); logs: {out}')
        finally:
            for process in reversed(processes):
                if process.poll() is None:
                    process.terminate()
            for process in reversed(processes):
                try:
                    process.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait(timeout=5)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--binary', type=Path, default=ROOT / 'dist/xrouter')
    parser.add_argument('--output', type=Path, help='Retain logs here; default is a temporary directory.')
    args = parser.parse_args()
    binary = args.binary.resolve()
    if not binary.is_file():
        parser.error(f'build XRouter first: make build; missing {binary}')
    if args.output:
        run(binary, args.output.resolve())
    else:
        with tempfile.TemporaryDirectory(prefix='xrouter-design-smoke-') as tmp:
            run(binary, Path(tmp))


if __name__ == '__main__':
    main()
