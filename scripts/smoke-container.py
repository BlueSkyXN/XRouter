#!/usr/bin/env python3
"""运行本机刚构建的 linux/amd64 镜像。CI 与本地均只使用合成状态。"""
import argparse
import base64
from contextlib import contextmanager
import http.cookiejar
import importlib.util
import json
import os
from pathlib import Path
import re
import secrets
import subprocess
import sys
import tempfile
import time
import urllib.request

ROOT = Path(__file__).resolve().parents[1]
sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location('helpers', ROOT / 'scripts/smoke-platform.py')
helpers = importlib.util.module_from_spec(spec)
spec.loader.exec_module(helpers)


def docker(*args, env=None):
    # 不跟随开发机的远程 Docker context。临时凭据只传环境变量名给 CLI。
    return subprocess.check_output(
        ['docker', '--host=unix:///var/run/docker.sock', *args],
        text=True, timeout=45, env={**os.environ, **(env or {})},
    ).strip()


@contextmanager
def container(image, ports, env, config=None):
    options = ['--pull=never', '--cap-drop=ALL', '--security-opt=no-new-privileges']
    for port in ports:
        options.extend(['--publish', f'127.0.0.1::{port}'])
    for name in env:
        options.extend(['--env', name])
    command = [] if config is None else ['-config', '/tmp/smoke.json']
    cid = docker('create', *options, image, *command, env=env)
    assert re.fullmatch('[0-9a-f]{64}', cid), 'unexpected container ID'
    try:
        if config is not None:
            with tempfile.TemporaryDirectory() as tmp:
                path = Path(tmp, 'smoke.json')
                path.write_text(json.dumps(config), encoding='utf-8')
                path.chmod(0o644)  # 非 root 只读，文件里仅有凭据引用。
                docker('cp', str(path), cid + ':/tmp/smoke.json')
        yield cid
    finally:
        # -v 同时清掉该容器新建的匿名卷，不接受现有容器、命名卷或宿主目录。
        docker('rm', '--force', '--volumes', cid)


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None


def opener():
    return urllib.request.build_opener(
        urllib.request.ProxyHandler({}), NoRedirect(),
        urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()),
    )


def api(base):
    session = opener()

    def call(path, body=None, expected=200, key=None):
        method = 'GET' if body is None else 'POST'
        status, result = helpers.call(session, base, path, method, body, key)
        assert status == expected, (path, status, expected)
        return result

    return call


def origin(cid, port):
    address = docker('port', cid, f'{port}/tcp')
    assert re.fullmatch(r'127\.0\.0\.1:[0-9]+', address), 'expected a loopback port'
    return 'http://' + address


def start(cid, port):
    docker('start', cid)
    status = docker('exec', cid, 'cat', '/proc/1/status')
    uids = next(line.split()[1:] for line in status.splitlines() if line.startswith('Uid:'))
    assert len(uids) == 4 and all(int(uid) > 0 for uid in uids), 'PID 1 must run as non-root'
    base = origin(cid, port)  # 重新启动后 Docker 可能另分配宿主端口。
    for _ in range(100):
        try:
            with urllib.request.urlopen(base + '/healthz', timeout=0.5) as res:
                assert res.status == 200 and json.load(res)['ok'] is True
                return base
        except OSError:
            time.sleep(0.1)
    raise AssertionError(f'container not ready on {port}')


def stop(cid):
    docker('stop', cid)
    assert docker('inspect', '--format', '{{.State.ExitCode}}', cid) == '0', 'unclean shutdown'


def check_core(image, sha):
    env = {'XROUTER_API_KEYS': secrets.token_urlsafe(32)}
    # 原镜像的 CMD 使用内置配置，Console 默认关闭。
    with container(image, [8080], env) as cid:
        get = api(start(cid, 8080))
        version = docker('exec', cid, '/app/xrouter', '-version')
        assert version == f'xrouter ci-{sha} ({sha}, ci, linux/amd64)', 'wrong Core version'
        get('/v1/models', expected=401)
        models = get('/v1/models', key=env['XROUTER_API_KEYS'])
        assert 'xrouter/auto' in {item['id'] for item in models['data']}
        stop(cid)

    config = json.loads((ROOT / 'examples/design/config.mock.json').read_text())
    config['server'].update(listen=':8080', state_dir='/tmp/core-state', secret_key_env='SMOKE_MASTER')
    config['admin'].update(listen=':8081', api_keys_env='SMOKE_ADMIN')
    config['auth'] = {'api_keys_env': 'XROUTER_API_KEYS'}
    config['console'] = {'enabled': True, 'password_env': 'SMOKE_CONSOLE'}
    config['journal'] = {'enabled': True}
    config['accounts']['mock-local']['credential_ref'] = {'env': 'SMOKE_UPSTREAM'}
    for name in ('SMOKE_ADMIN', 'SMOKE_CONSOLE', 'SMOKE_UPSTREAM'):
        env[name] = secrets.token_urlsafe(32)
    env['SMOKE_MASTER'] = base64.b64encode(secrets.token_bytes(32)).decode()
    with container(image, [8080, 8081], env, config) as cid:
        for fresh in (True, False):
            start(cid, 8080)
            admin = origin(cid, 8081)
            helpers.check_embedded_ui(admin, '/console/')
            console = api(admin + '/console/api')
            console('/login', {'password': env['SMOKE_CONSOLE']})
            assert console('/runtime/status')['persistent_state'] is True
            events = console('/events')
            assert events['producer_id'] and events['records'] == []
            if fresh:
                producer = events['producer_id']
                secret = console('/secrets', {'value': secrets.token_urlsafe(32)}, 201)['id']
            else:
                assert events['producer_id'] == producer, 'journal was reinitialized'
                assert [s['id'] for s in console('/secrets')['data']] == [secret], 'secret metadata lost'
            stop(cid)


def check_platform(image, sha):
    env = {name: secrets.token_urlsafe(32) for name in (
        'PLATFORM_ADMIN_PASSWORD', 'XROUTER_PLATFORM_ADMIN_KEY',
        'XROUTER_PLATFORM_API_KEY', 'XROUTER_PLATFORM_SIGNING_KEY',
    )}
    # 保持镜像的默认入口、监听地址、SQLite 路径和 VOLUME。Core 地址仅指向容器自身。
    with container(image, [8090], env) as cid:
        for fresh in (True, False):
            base = start(cid, 8090)
            version = docker('exec', cid, '/app/xrouter-platform', '-version')
            assert version == f'xrouter-platform ci-{sha} ({sha}, ci)', 'wrong Platform version'
            mounts = json.loads(docker('inspect', '--format', '{{json .Mounts}}', cid))
            assert any(m['Type'] == 'volume' and m['Destination'] == '/app/platform-data' and m['RW']
                       for m in mounts), 'missing writable SQLite volume'
            docker('exec', cid, '/bin/sh', '-c', 'test -s /app/platform-data/platform.db')
            helpers.check_embedded_ui(base)
            platform = api(base + '/api')
            platform('/me', expected=401)
            platform('/login', {'username': 'admin', 'password': env['PLATFORM_ADMIN_PASSWORD']})
            assert platform('/me')['role'] == 'admin'
            if fresh:
                team = platform('/teams', {'name': 'Container smoke'}, 201)['id']
            else:
                assert [t['id'] for t in platform('/teams')['data']] == [team], 'team lost after restart'
            stop(cid)


def main():
    if not __debug__:
        raise SystemExit('Enable Python assertions for this smoke test.')
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('product', choices=('xrouter', 'xrouter-platform'))
    parser.add_argument('sha')
    args = parser.parse_args()
    if not re.fullmatch('[0-9a-f]{40}', args.sha):
        parser.error('expected the full Git commit SHA')
    urllib.request.install_opener(opener())
    tag = f'{args.product}:ci-{args.sha}'
    image, platform = docker('image', 'inspect', '--format', '{{.Id}} {{.Os}}/{{.Architecture}}', tag).split()
    assert platform == 'linux/amd64', 'expected a local linux/amd64 image'
    check = check_core if args.product == 'xrouter' else check_platform
    check(image, args.sha)
    print(f'{tag} passed: linux/amd64, non-root, version, health, bundled UI, API and restart')


if __name__ == '__main__':
    main()
