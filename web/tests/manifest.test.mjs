import test from 'node:test';
import assert from 'node:assert/strict';
import { changes, canSubmit, parseObject, setField } from '../src/manifest.ts';
import { fieldGroups } from '../src/resourceFields.ts';

test('字段编辑保留未识别的嵌套内容、显式零值和独立资源', () => {
  const base = { routes: { 'a.b/c': { judge: { enabled: false, margin_threshold: 0, extra: [1, 2] } } }, other: { keep: true } };
  const edited = setField(base, ['routes', 'a.b/c', 'judge', 'enabled'], true);
  assert.equal(base.routes['a.b/c'].judge.enabled, false);
  assert.deepEqual(edited.routes['a.b/c'].judge, { enabled: true, margin_threshold: 0, extra: [1, 2] });
  assert.deepEqual(changes(base, edited), [{ action: '修改', path: '/routes/a.b~1c/judge/enabled', before: 'false', after: 'true' }]);
  assert.equal(edited.other, base.other);
  assert.equal(setField(edited, ['routes', 'a.b/c'], undefined).routes['a.b/c'], undefined);
  assert.throws(() => setField({ bad: [] }, ['bad', 'x'], 1));
});

test('ID 按字面处理，表单不能改变原型或覆盖同名键', () => {
  const edited = setField({}, ['routes', '__proto__', 'type'], 'direct');
  assert.equal(edited.routes.__proto__.type, 'direct');
  assert.equal({}.type, undefined);
  assert.equal(changes({}, edited)[0].path, '/routes/__proto__/type');
  assert.equal(changes({}, { constructor: false })[0].action, '新增');
});

test('无效格式和超出浏览器精度的整数均拒绝写回', () => {
  for (const source of ['null', '[]', '{', '{"n":9007199254740993}', '{"n":1e500}']) assert.throws(() => parseObject(source));
  assert.deepEqual(parseObject('{"n":0,"x":null}'), { n: 0, x: null });
  assert.throws(() => parseObject('{"private-sample":}'), e => !String(e).includes('private-sample'));
});

test('差异忽略对象键顺序，保留数组次序并遮盖凭据字段', () => {
  assert.deepEqual(changes({ a: 1, b: 0 }, { b: 0, a: 1 }), []);
  assert.equal(changes({ order: ['b', 'a'] }, { order: ['a', 'b'] }).length, 2);
  assert.equal(changes({ x: null }, { x: 0 })[0].before, 'null');
  const added = changes({}, { accounts: { sample: { headers: { Authorization: 'private-sample' }, credential_ref: { value: 'private-sample' } } } });
  assert.ok(!JSON.stringify(added).includes('private-sample'));
});

test('重读草稿的空对象不产生差异，仍能识别新增、移除和空值替换', () => {
  const baseline = { schema_version: 'xrouter/v1', services: {}, pools: {}, accounts: { mock: { headers: {} } } };
  const config = parseObject(JSON.stringify(baseline));
  assert.deepEqual(changes(baseline, config), []);
  assert.equal(canSubmit(config, baseline, true), '');
  assert.equal(changes({}, { services: {} })[0].action, '新增');
  assert.equal(changes({ services: {} }, {})[0].action, '移除');
  assert.equal(changes({ services: null }, { services: {} })[0].action, '修改');
  assert.match(canSubmit({ ...config, services: { added: {} } }, baseline, true), /模型服务目录/);
});

test('保护启动字段、占位符和 Platform 服务归属', () => {
  const base = { schema_version: 'xrouter/v1', server: { mode: 1 }, services: {}, accounts: {} };
  assert.equal(canSubmit(base, base, true), '');
  assert.match(canSubmit({ ...base, server: {} }, base, false), /server/);
  assert.match(canSubmit({ ...base, accounts: { a: { credential_ref: { value: '**REDACTED**' } } } }, base, false), /凭据/);
  const update = { ...base, services: { s: { max_calls: 10 } } };
  assert.match(canSubmit(update, base, true), /模型服务目录/);
  assert.equal(canSubmit(update, base, false), '');
});

test('表单区分路由参数、实际 Flow 和服务预算，不提供保留阶段', () => {
  const fields = (kind, item, standalone = true) => fieldGroups(kind, item, {}, standalone).flatMap(g => g.fields);
  const race = fields('routes', { kind: 'mov', flow: 'hedged_race_v1' });
  assert.ok(race.some(f => f.key === 'hedge_threshold_ms'));
  assert.ok(race.some(f => f.key === 'race.min_visible_tokens'));
  assert.ok(!race.some(f => ['stages', 'race.replicas', 'judge.prompt'].includes(f.key)));
  assert.ok(!fields('routes', { kind: 'mov' }, false).find(f => f.key === 'flow').options.includes('boundary_guard_race_v1'));
  assert.ok(fields('routes', { kind: 'auto' }).some(f => f.key === 'judge.prompt'));
  assert.ok(fields('services', {}).some(f => f.key === 'max_request_cost_milli'));
});
