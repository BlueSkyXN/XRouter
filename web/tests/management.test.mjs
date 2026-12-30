import test from 'node:test';
import assert from 'node:assert/strict';
import { effectiveServices, integer, resourceInput, stringList } from '../src/resourceInput.ts';

test('月度配额区分清空、显式禁止与无变更', () => {
  const original = { name: '项目', quota: 20, max_inflight: 5, metadata: 'untouched' };
  assert.deepEqual(resourceInput({ quota: '', max_inflight: '5' }, original), { quota: null });
  assert.deepEqual(resourceInput({ quota: '0', name: '项目' }, original), { quota: 0 });
  assert.deepEqual(resourceInput({ quota: undefined }, { quota: null }), {});
  assert.deepEqual(resourceInput({ quota: '20' }, original), {});
  assert.deepEqual(resourceInput({ owner_id: '' }), {});
});

test('预算仅提交更改，显式归零可撤销原限制', () => {
  const original = { name: '目录', max_calls: 8, max_parallel: 4, max_request_cost_milli: 33 };
  assert.deepEqual(resourceInput({ max_calls: '8', max_parallel: '2', max_request_cost_milli: '' }, original),
    { max_parallel: 2, max_request_cost_milli: 0 });
  assert.throws(() => resourceInput({ max_calls: '0' }));
  assert.throws(() => resourceInput({ max_calls: '1025' }));
  assert.throws(() => resourceInput({ max_inflight: 0 }));
});

test('录入整数时拒绝无效值及超出安全范围的数字', () => {
  for (const value of ['9007199254740993', '1e10', '12.5', '-1', '', ' 1 ', null]) assert.throws(() => integer(value));
  assert.equal(integer('9007199254740991'), Number.MAX_SAFE_INTEGER);
});

test('有效服务只来自后端授权交集，停用、缺失和未知状态均不进入选项', () => {
  const services = ['ok', 'disabled', 'inactive', 'other', 'unknown'].map(id => ({ id, enabled: id !== 'disabled' }));
  const grants = [{ service_id: 'ok', effective: true }, { service_id: 'disabled', effective: true },
    { service_id: 'inactive', effective: false }, { service_id: 'unknown' }];
  assert.deepEqual(effectiveServices(services, grants).map(r => r.id), ['ok']);
  assert.deepEqual(effectiveServices(services, []), []);
});

test('无效的 Key 范围不能显示为继承全部授权', () => {
  assert.deepEqual(stringList('[]'), []);
  assert.deepEqual(stringList('["a","b"]'), ['a', 'b']);
  for (const value of ['{', null, 'null', '[{}]']) assert.equal(stringList(value), undefined);
});
