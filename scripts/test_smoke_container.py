"""只在 CLI 回执和 HTTP 响应边界注入故障，不接触 Docker 或外部服务。"""
import contextlib
from email.message import Message
import importlib.util
import io
from pathlib import Path
import subprocess
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location('smoke', Path(__file__).with_name('smoke-container.py'))
smoke = importlib.util.module_from_spec(spec)
spec.loader.exec_module(smoke)


class ContainerTests(unittest.TestCase):
    cid = 'a' * 64
    image = 'sha256:' + 'b' * 64

    def setUp(self):
        self.receipt = self.cid
        self.identity = lambda line: line
        self.removals = []
        self.remove_error = None
        self.stderr = io.StringIO()
        stack = contextlib.ExitStack()
        self.addCleanup(stack.close)
        stack.enter_context(patch.object(subprocess, 'check_output', self.cli))
        stack.enter_context(contextlib.redirect_stderr(self.stderr))

    def cli(self, argv, **kwargs):
        self.assertEqual(argv[:2], ['docker', '--host=unix:///var/run/docker.sock'])
        args = argv[2:]
        if args[0] == 'create':
            self.name = args[args.index('--name') + 1]
            label = args[args.index('--label') + 1]
            self.assertRegex(self.name, r'^xrouter-smoke-[0-9a-f]{32}$')
            self.assertRegex(label, r'^io\.xrouter\.smoke-owner=[0-9a-f]{32}$')
            self.owner = label.split('=')[1]
            self.assertNotIn(self.owner, self.name)
            if isinstance(self.receipt, Exception):
                raise self.receipt
            return self.receipt
        if args[:2] == ['container', 'inspect']:
            self.assertEqual(args[2], '--format')
            self.assertEqual(args[4:], [self.name])
            self.assertIn('io.xrouter.smoke-owner', args[3])
            return self.identity(f'{self.cid} /{self.name} {self.image} {self.owner}')
        if args[0] == 'rm':
            self.removals.append(args)
            if self.remove_error:
                raise self.remove_error
            return self.cid
        self.fail(f'Unexpected CLI operation {args[0]}')

    def create(self):
        return smoke.container(self.image, [8090], {})

    def test_lost_receipt_removes_only_the_owned_container_and_keeps_the_error(self):
        for receipt in (subprocess.TimeoutExpired('create', 45), subprocess.CalledProcessError(1, 'create'),
                        UnicodeDecodeError('utf-8', b'\xff', 0, 1, 'bad receipt'), '', 'malformed', self.cid[:12]):
            with self.subTest(receipt=receipt):
                self.receipt = receipt
                self.removals.clear()
                with self.assertRaises(type(receipt) if isinstance(receipt, Exception) else AssertionError) as ctx:
                    with self.create():
                        self.fail('missing receipt must fail the smoke test')
                if isinstance(receipt, Exception):
                    self.assertIs(ctx.exception, receipt)
                self.assertEqual(self.removals, [['rm', '--force', '--volumes', self.cid]])

    def test_unconfirmed_identity_never_removes_anything(self):
        for description, response in {
            'empty': lambda _: '',
            'ambiguous': lambda line: line + '\n' + line,
            'short ID': lambda line: line.replace(self.cid, self.cid[:12]),
            'another image': lambda line: line.replace(self.image, 'sha256:' + '0' * 64),
            'similar name': lambda line: line.replace(self.name, self.name + '-old'),
            'another owner': lambda line: line.replace(self.owner, '0' * 32),
        }.items():
            with self.subTest(description=description):
                self.receipt = subprocess.TimeoutExpired('create', 45)
                self.identity = response
                with self.assertRaises(subprocess.TimeoutExpired):
                    with self.create():
                        self.fail('unconfirmed container was used')
                self.assertEqual(self.removals, [])
                self.assertIn('Cleanup unconfirmed', self.stderr.getvalue())

    def test_foreign_valid_receipt_is_neither_used_nor_removed(self):
        self.receipt = 'c' * 64
        with self.assertRaisesRegex(RuntimeError, 'ownership'):
            with self.create():
                self.fail('wrong container ID was used')
        self.assertEqual(self.removals, [])

    def test_name_reused_before_cleanup_does_not_target_replacement(self):
        with self.assertRaisesRegex(RuntimeError, 'ownership'):
            with self.create():
                self.identity = lambda line: line.replace(self.cid, 'c' * 64)
        self.assertEqual(self.removals, [])

    def test_failure_before_creation_preserves_original_error(self):
        self.receipt = FileNotFoundError('no CLI')
        self.identity = lambda _: ''
        with self.assertRaises(FileNotFoundError) as ctx:
            with self.create():
                self.fail('container creation failed')
        self.assertIs(ctx.exception, self.receipt)
        self.assertEqual(self.removals, [])

    def test_confirmed_id_and_cleanup_failures(self):
        with self.create() as cid:
            self.assertEqual(cid, self.cid)
        self.assertEqual(self.removals, [['rm', '--force', '--volumes', self.cid]])
        self.remove_error = subprocess.CalledProcessError(1, 'rm')
        with self.assertRaises(subprocess.CalledProcessError):
            with self.create():
                pass
        with self.assertRaisesRegex(RuntimeError, 'smoke failure'):
            with self.create():
                raise RuntimeError('smoke failure')
        self.assertIn('Cleanup unconfirmed', self.stderr.getvalue())


class AssetTests(unittest.TestCase):
    def check(self, data, size=None, previous=None):
        def read(path, timeout):
            mime, body = {
                '/': ('text/html', b'<script src="/assets/a.js"></script><link href="/assets/a.css">'),
                '/assets/a.js': ('text/javascript', data),
                '/assets/a.css': ('text/css', b'body{}'),
            }[path]
            response = io.BytesIO(body)
            response.status = 200
            response.headers = Message()
            response.headers['Content-Type'] = mime
            response.headers['Content-Length'] = str(size if size and path.endswith('.js') else len(body))
            return response

        with patch.object(smoke.urllib.request, 'urlopen', read):
            return smoke.helpers.check_embedded_ui('', previous=previous)

    def test_complete_http_bodies_and_restart_consistency(self):
        initial = self.check(b'let x=1')
        self.check(b'let x=1', previous=initial)
        with self.assertRaisesRegex(AssertionError, 'content length'):
            self.check(b'x', size=500)
        with self.assertRaises(UnicodeDecodeError):
            self.check(b'x\xff')
        with self.assertRaisesRegex(AssertionError, 'changed after restart'):
            self.check(b'let x=2', previous=initial)


if __name__ == '__main__':
    unittest.main()
