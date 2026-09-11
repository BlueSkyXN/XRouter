#!/usr/bin/env python3
"""能力清单检查的回归测试；只替换读取内容，不修改仓库文件。"""
import contextlib
import io
import json
from pathlib import Path
import runpy
import unittest
from unittest.mock import patch


ROOT = Path(__file__).resolve().parents[1]
MATRIX = ROOT / 'docs/design/CAPABILITY_MATRIX.json'
MARKDOWN = ROOT / 'docs/design/09_COMPATIBILITY_MATRIX.md'


class DesignDocsTests(unittest.TestCase):
    def check(self, replacements):
        checker = runpy.run_path(str(ROOT / 'scripts/check-design-docs.py'))
        read_text = Path.read_text

        def read(path, *args, **kwargs):
            if path in replacements:
                return replacements[path]
            return read_text(path, *args, **kwargs)

        output = io.StringIO()
        with patch.object(Path, 'read_text', read), contextlib.redirect_stdout(output), contextlib.redirect_stderr(output):
            status = checker['main']()
        return status, output.getvalue()

    def test_current_documents_pass(self):
        status, output = self.check({})
        self.assertEqual(status, 0, output)

    def test_empty_rows_fail(self):
        matrix = json.loads(MATRIX.read_text())
        matrix['rows'] = []
        status, output = self.check({MATRIX: json.dumps(matrix)})
        self.assertEqual(status, 1, output)
        self.assertIn('non-empty list', output)

    def test_missing_json_row_fails(self):
        matrix = json.loads(MATRIX.read_text())
        matrix['rows'].pop()
        status, output = self.check({MATRIX: json.dumps(matrix)})
        self.assertEqual(status, 1, output)
        self.assertIn('capability IDs differ', output)

    def test_status_drift_fails(self):
        matrix = json.loads(MATRIX.read_text())
        matrix['rows'][0]['status'] = '目标待实现'
        status, output = self.check({MATRIX: json.dumps(matrix)})
        self.assertEqual(status, 1, output)
        self.assertIn('status mismatch: CAP-001', output)

    def test_duplicate_markdown_row_fails(self):
        markdown = MARKDOWN.read_text()
        row = next(line for line in markdown.splitlines() if line.startswith('| CAP-001 '))
        status, output = self.check({MARKDOWN: markdown + '\n' + row + '\n'})
        self.assertEqual(status, 1, output)
        self.assertIn('duplicate human-readable capability ID', output)


if __name__ == '__main__':
    unittest.main()
