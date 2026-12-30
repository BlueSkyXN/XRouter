#!/usr/bin/env python3
"""在临时目录成套备份并回迁两个本地进程。无外部数据、路径或服务参数。"""
from contextlib import closing
import copy
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import secrets
import shutil
import sqlite3
import sys
import tempfile
import urllib.request

sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location('recovery', Path(__file__).with_name('smoke-recovery.py').resolve())
recovery = importlib.util.module_from_spec(spec)
spec.loader.exec_module(recovery)


def snapshot_db(source, target):
    # 只打开夹具创建的库。SQLite backup 合并已提交的 WAL，不能只拷贝主文件。
    target.touch(mode=0o600, exist_ok=False)
    with closing(sqlite3.connect(source.as_uri() + '?mode=ro', uri=True)) as src, \
            closing(sqlite3.connect(target)) as dst:
        src.backup(dst)
        assert dst.execute('PRAGMA integrity_check').fetchall() == [('ok',)]
        assert not dst.execute('PRAGMA foreign_key_check').fetchall()


def check_cursor(snapshot, journal):
    # 只读已生成的单文件快照，在启动归集之前比对，避免向错误的 Core 发送 ACK。
    with closing(sqlite3.connect(snapshot.as_uri() + '?mode=ro&immutable=1', uri=True)) as db:
        cursors = db.execute('SELECT producer_id, sequence FROM cursors').fetchall()
    if len(cursors) != 1 or cursors[0][0] != journal['producer_id']:
        raise ValueError('producer mismatch')
    cursor = cursors[0][1]
    if not journal['acknowledged'] <= cursor <= journal['last_sequence']:
        raise ValueError('cursor outside retained journal')
    return cursor


def checksums(root):
    return {p.relative_to(root): hashlib.sha256(p.read_bytes()).digest()
            for p in root.rglob('*') if p.is_file()}


def check_usage(f, attempts, known, unknown, pending=0):
    result = f.usage(attempts, known, unknown, pending)
    cursor, = result['ingestion']['cursors']
    assert cursor['producer_id'] == f.producer and cursor['committed_sequence'] == attempts * 2 - pending
    assert not result['collector_error']
    rows = {}
    for row in result['data']:
        record = json.loads(row['record'])
        assert row['app_id'] == f.app and row['service_id'] == 'service'
        assert row['producer_id'] == f.producer and row['request_id'] == record['request_id']
        if row['usage_state'] == 'unknown':
            assert row['total_tokens'] is None and 'total_tokens' not in record
        rows[row['attempt_id']] = record
    assert len(rows) == attempts
    return rows


def run(f, root):
    f.setup()
    source, backup, restored = f.tmp, root / 'backup', root / 'restored'
    db = source / 'platform.db'
    first_value = f.provider.key
    manifest = f.api('/api/runtime/export')
    first_ref = manifest['accounts']['mock']['credential_ref']
    # 在版本 A 留下一个真实变更，迁移并回滚至 A 后仍应能发布原稿。
    pending_manifest = copy.deepcopy(manifest)
    pending_manifest['models']['mock']['quality'] = 0.65
    draft = f.api('/api/drafts', 'POST', {'manifest': pending_manifest, 'base_revision': f.revision})
    draft_path = '/api/drafts/' + draft['id']
    original = f.api(draft_path)
    ref = {'draft_version': draft['version'], 'expected_revision': f.revision}
    checked = f.api(draft_path + '/validate', 'POST', ref)
    assert checked['valid'] and 'rev_' + checked['revision_digest'][:12] != f.revision
    f.call('first').finish(success=True)
    f.caught_up(2)
    # 留一个真实的早期快照，验证它不能配合稍后生成的 Core 状态使用。
    stale = root / 'earlier.db'
    snapshot_db(db, stale)

    f.provider.key = secrets.token_urlsafe(32)
    second_id = f.api('/api/secrets', 'POST', {'value': f.provider.key}, 201)['id']
    manifest['accounts']['mock']['credential_ref'] = {'secret': second_id}
    release = f.api('/api/publish', 'POST', {'manifest': manifest, 'expected_revision': f.revision})
    assert release['status'] == 'active' and release['revision'] != f.revision
    current = release['revision']

    # 留一条已经归集的未知终态，再制造一条只有 started 入库、终态仍在 Core 的记录。
    interrupted = f.call('interrupted', hold=True)
    f.caught_up(3)
    f.kill('core')
    interrupted.finish(success=False)
    f.start('core')
    f.caught_up(4)
    settled = check_usage(f, 2, 7, 1)
    assert {r['phase'] for r in settled.values()} == {'completed', 'interrupted'}
    pending = f.call('uncollected', hold=True, stream=True)
    f.caught_up(5)
    before = check_usage(f, 3, 7, 2, pending=1)
    started, = [r for r in before.values() if r['phase'] == 'started']
    assert started['request_id'] == pending.request_id and started['runtime_revision'] == current
    f.kill('platform')
    pending.finish(success=False)
    recovery.until('durable terminal after disconnect', lambda: f.journal_status()['journal']['pending'] == 0)
    tail = f.api('/admin/v1/events?after=5', core=True)
    terminal, = tail['records']
    assert terminal['sequence'] == 6 and terminal['attempt_id'] == started['attempt_id']
    assert terminal['phase'] == 'failed' and terminal['usage_state'] == 'unknown'
    f.core_process.terminate()
    assert f.core_process.wait(timeout=10) == 0
    assert (source / 'platform.db-wal').stat().st_size > 32

    backup.mkdir(mode=0o700)
    shutil.copytree(source / 'core', backup / 'core')
    assert checksums(source / 'core') == checksums(backup / 'core')
    shutil.copy2(f.path, backup / 'config.json')
    snapshot_db(db, backup / 'platform.db')
    digest = checksums(backup)
    f.log.close()
    source.rename(root / 'offline')  # 原路径不再可读，不能靠原件启动成功。
    shutil.copytree(backup, restored)  # 目标已存在时直接失败。
    assert checksums(restored) == digest
    f.log = (restored / 'process.log').open('xb')
    f.path = restored / 'config.json'
    config = json.loads(f.path.read_text())
    config['server']['state_dir'] = str(restored / 'core')
    f.path.write_text(json.dumps(config))
    f.env['PLATFORM_DB'] = str(restored / 'platform.db')
    f.env.pop('PLATFORM_TIMEZONE')
    f.env.pop('PLATFORM_ADMIN_PASSWORD')
    f.start('core')
    status = f.journal_status()
    assert status['revision_id'] == current and status['previous_revision'] == f.revision
    journal = status['journal']
    assert journal['producer_id'] == f.producer and journal['acknowledged'] == 5 and journal['last_sequence'] == 6
    assert f.api('/admin/v1/events?after=5', core=True) == tail
    try:
        check_cursor(stale, journal)
    except ValueError as exc:
        assert str(exc) == 'cursor outside retained journal'
    else:
        raise AssertionError('accepted stale Platform snapshot')
    assert check_cursor(restored / 'platform.db', journal) == 5
    print('restore: rejected stale cursor; matched restored Core ACK 5 / SQLite cursor 5 / journal end 6', flush=True)

    f.start('platform')
    f.caught_up(6)
    after = check_usage(f, 3, 7, 2)
    assert after == {**settled, terminal['attempt_id']: terminal}
    assert f.api('/api/runtime/export')['accounts']['mock']['credential_ref']['secret'] == second_id
    releases = f.api('/api/releases')['data']
    assert len(releases) == 2 and f.relay_state.forwarded_apply == 2
    for row in releases:
        receipt = f.api('/admin/v1/runtime/operations/' + row['core_operation_id'], core=True)
        assert receipt == json.loads(row['core_receipt'])
        assert receipt['status'] == 'committed' and receipt['revision_id'] == row['revision']
    sync = f.api('/api/usage')['last_sync']
    recovery.until('another collector poll', lambda: f.api('/api/usage')['last_sync'] != sync)
    assert check_usage(f, 3, 7, 2) == after and f.provider.count() == 3

    # 同一应用 Key 调用，mock 逐次核对实际使用的凭据。回滚不回退用量或游标。
    f.call('restored').finish(success=True)
    f.caught_up(8)
    assert {r['runtime_revision'] for r in check_usage(f, 4, 14, 2).values() if r['sequence'] == 8} == {current}
    rolled = f.api('/api/rollback', 'POST', {'expected_revision': current})
    assert rolled['status'] == 'active' and rolled['revision'] == f.revision
    assert f.api('/api/runtime/export')['accounts']['mock']['credential_ref'] == first_ref
    f.provider.key = first_value
    f.call('rolled-back').finish(success=True)
    f.caught_up(10)
    final = check_usage(f, 5, 21, 2)
    assert {r['runtime_revision'] for r in final.values() if r['sequence'] == 10} == {f.revision}
    assert all(final[key] == record for key, record in after.items())
    with closing(sqlite3.connect((restored / 'platform.db').as_uri() + '?mode=ro', uri=True)) as db:
        assert db.execute('SELECT count(*) FROM call_events').fetchone() == (10,)
        assert db.execute("SELECT total_tokens FROM attempts WHERE usage_state='unknown'").fetchall() == [(None,), (None,)]
    assert f.provider.count() == 5 and all(n == 1 for n in f.provider.calls.values())
    # 旧目录已经离线。编辑态和草稿校验均应从新目录解析同一个凭据版本。
    assert f.api(draft_path) == original
    rechecked = f.api(draft_path + '/validate', 'POST', ref)
    assert rechecked['valid'], 'relocated draft rejected'
    assert rechecked['revision_digest'] == checked['revision_digest']
    edited = f.api('/api/validate', 'POST', original['manifest'])
    assert edited['valid'] and edited['revision_digest'] == checked['revision_digest']
    # 普通管理员仍可按完整文件检查拟在其他目录启动的配置。
    status, standalone = recovery.helpers.call(
        f.opener, f.admin, '/admin/v1/validate', 'POST', original['manifest'], f.env['RECOVERY_ADMIN']
    )
    assert status == 200 and not standalone['valid']
    f.api(draft_path + '/validate', 'POST', dict(ref, draft_version=draft['version'] + 1), 409)
    invalid = copy.deepcopy(original['manifest'])
    invalid['accounts']['mock']['credential_ref'] = {'secret': 'unavailable'}
    assert not f.api('/api/validate', 'POST', invalid)['valid']
    published = f.api('/api/publish', 'POST', dict(ref, draft_id=draft['id']))
    assert published['status'] == 'active' and published['revision'] == 'rev_' + checked['revision_digest'][:12]
    exported = f.api('/api/runtime/export')
    assert exported['server']['state_dir'] == str(restored / 'core')
    assert exported['models']['mock']['quality'] == 0.65 and exported['accounts']['mock']['credential_ref'] == first_ref
    assert f.api(draft_path) == original and f.provider.count() == 5
    assert not source.exists() and checksums(backup) == digest
    print('restore smoke passed: 5 attempts / 21 known tokens / 2 unknown / 10 events; WAL, receipts, credential rollback, relocated draft, no replay')


def main():
    if not __debug__ or os.name != 'posix' or len(sys.argv) != 1:
        raise SystemExit('run python3 scripts/smoke-restore.py without arguments or optimization on macOS/Linux')
    with tempfile.TemporaryDirectory(prefix='xrouter-restore-') as tmp:
        root = Path(tmp).resolve()
        source = root / 'source'
        source.mkdir(mode=0o700)
        # 此脚本进程及其子进程只用夹具生成的配置，不继承已有服务变量和代理。
        os.environ.clear()
        os.environ['NO_PROXY'] = '*'
        urllib.request.install_opener(urllib.request.build_opener(urllib.request.ProxyHandler({})))
        f = recovery.Fixture(source)
        try:
            run(f, root)
        finally:
            f.close()


if __name__ == '__main__':
    main()
