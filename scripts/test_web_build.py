"""用空目录核对 Make 的真实前置条件，不调用编译器或包管理器。"""
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


class WebBuildTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        shutil.copyfile(Path(__file__).resolve().parents[1] / 'Makefile', self.root / 'Makefile')
        for path in ('web/index.html', 'web/package.json', 'web/package-lock.json',
                     'web/vite.config.ts', 'web/tsconfig.json', 'web/src/main.tsx'):
            self.write(path)

    def write(self, path):
        target = self.root / path
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text('fixture', encoding='utf-8')

    def commands(self, *targets):
        return subprocess.check_output(
            ['make', '-nr', 'GOOS=linux', 'GOARCH=amd64', 'COMMIT=mock', 'VERSION=test',
             'DATE=test', *targets], cwd=self.root, text=True,
        )

    def test_clean_build_prepares_both_pages_once_before_go(self):
        plan = self.commands('build-console', 'build-platform-web')
        self.assertEqual(plan.count('npm ci'), 1)
        self.assertLess(plan.index('mkdir -p dist'), plan.index('touch "dist/.webui-built"'))
        self.assertLess(plan.index('npm run build'), plan.index('go build'))
        self.assertEqual(plan.count('-tags webui'), 2)
        self.assertNotIn('npm ', self.commands('build', 'build-platform'))

    def test_product_runs_web_tests_and_ships_only_the_ui_guide(self):
        self.assertIn('--test web/tests/*.test.mjs', self.commands('check-product'))
        plan = self.commands('package-current')
        self.assertIn('cp web/USAGE.md ', plan)
        self.assertNotIn('cp -R web ', plan)

    def test_removed_assets_invalidate_a_warm_build(self):
        for root in ('web/console/dist', 'platform/ui'):
            for name in ('index.html', 'assets/main.js', 'assets/main.css'):
                self.write(f'{root}/{name}')
        self.write('dist/.webui-built')
        self.assertNotIn('npm ci', self.commands('package-current'))
        (self.root / 'platform/ui/assets/main.js').unlink()
        self.assertIn('npm ci', self.commands('build-platform-web'))


if __name__ == '__main__':
    unittest.main()
