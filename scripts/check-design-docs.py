#!/usr/bin/env python3
"""Check the maintained design map, exact historical copies and runnable examples."""
import hashlib
import json
from pathlib import Path
import re
import sys

ROOT = Path(__file__).resolve().parents[1]
D = ROOT / 'docs/design'
errors = []

def fail(message):
    errors.append(message)


def main():
    sources = json.loads((D / 'reference/SOURCES.json').read_text())['files']
    for source in sources:
        copied = ROOT / source['copy']
        if not copied.is_file() or hashlib.sha256(copied.read_bytes()).hexdigest() != source['sha256']:
            fail(f"historical source copy changed/missing: {source['copy']}")
        original = ROOT / source['source']
        # Git-only checkouts do not include ignored local/. The copied bytes
        # are still checked against the recorded original digest.
        if original.is_file() and hashlib.sha256(original.read_bytes()).hexdigest() != source['sha256']:
            fail(f"retained original no longer matches recorded baseline: {source['source']}")
    rows = json.loads((D / 'CAPABILITY_MATRIX.json').read_text())['rows']
    if not isinstance(rows, list) or not rows:
        print('ERROR: capability rows must be a non-empty list', file=sys.stderr)
        return 1
    ids = [row['id'] for row in rows]
    if len(ids) != len(set(ids)):
        fail('duplicate capability ID')
    test_source = '\n'.join(p.read_text() for p in ROOT.glob('*_test.go'))
    plan = (D / '08_IMPLEMENTATION_PLAN.md').read_text()
    matrix = (D / '09_COMPATIBILITY_MATRIX.md').read_text()
    human_rows = re.findall(r'^\|\s*(CAP-\d+)\s*·[^|]+\|\s*\*\*([^*]+)\*\*', matrix, re.MULTILINE)
    human_statuses = dict(human_rows)
    if len(human_rows) != len(human_statuses):
        fail('duplicate human-readable capability ID')
    if set(ids) != set(human_statuses):
        fail('JSON and human-readable capability IDs differ')
    statuses = {'已实现', '部分实现', '目标待实现', '本次修正'}
    for row in rows:
        if row['status'] not in statuses or not row['current'] or not row['target']:
            fail(f"invalid/incomplete matrix row: {row['id']}")
        if row['task'] not in plan or row['id'] not in matrix:
            fail(f"missing task or human-readable row: {row['id']}")
        if row['status'] != human_statuses.get(row['id']):
            fail(f"human-readable status mismatch: {row['id']}")
        if not (D / row['source']).is_file():
            fail(f"missing reference: {row['source']}")
        for path in row['files']:
            if not (ROOT / path).is_file():
                fail(f"missing implementation reference in {row['id']}: {path}")
        for name in row['tests']:
            if not re.search(r'func\s+' + re.escape(name) + r'\(', test_source):
                fail(f"missing test reference in {row['id']}: {name}")
    cfg = json.loads((ROOT / 'examples/design/config.mock.json').read_text())
    expected = {
        'parallel_synthesize_v1', 'parallel_judge_select_v1', 'best_of_n_self_consistency_v1',
        'propose_critique_revise_v1', 'serial_chain_relay_v1', 'map_reduce_specialists_v1',
        'verify_then_escalate_v1', 'cascade_budget_v1', 'dual_path_tool_acting_v1', 'shadow_evaluation_v1',
        'parallel_race_max_output_v1', 'boundary_guard_race_v1', 'effort_ladder_race_v1', 'serial_boundary_escalate_v1',
    }
    observed = {v.get('flow') for v in cfg['routes'].values() if v.get('flow')}
    if observed != expected or len(cfg['routes']) != 16:
        fail('teaching examples must include direct + auto + ten MoV + four Race')
    for name in cfg['routes']:
        path = ROOT / 'examples/design' / ('chat.' + name.split('/', 1)[1] + '.json')
        if not path.is_file() or json.loads(path.read_text()).get('model') != name:
            fail(f'missing/mismatched request example: {name}')
    for path in D.glob('*.md'):
        fence = None
        for num, line in enumerate(path.read_text().splitlines(), 1):
            match = re.match(r'^\s*(`{3,}|~{3,})', line)
            if not match:
                continue
            token = match.group(1)
            if fence is None:
                fence = (token[0], len(token), num)
            elif token[0] == fence[0] and len(token) >= fence[1]:
                fence = None
        if fence:
            fail(f'unclosed code fence: {path.name}:{fence[2]}')
    if errors:
        print('\n'.join('ERROR: ' + e for e in errors), file=sys.stderr)
        return 1
    print(f'Design docs: {len(rows)} capability rows, {len(sources)} exact source copies, 16 routes checked')
    return 0


if __name__ == '__main__':
    try:
        raise SystemExit(main())
    except (OSError, ValueError, KeyError) as exc:
        print(f'Design check failed: {exc}', file=sys.stderr)
        raise SystemExit(1)
