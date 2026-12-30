// playwright-cli run-code --filename=...，仅截获本地合成 API。
async page => {
  const base = page.url().match(/^http:\/\/127\.0\.0\.1:\d+/)?.[0];
  if (!base) throw new Error('需要本地静态测试页');
  page.setDefaultTimeout(5000);
  const expect = (value, label) => { if (!value) throw new Error(label); };
  const goto = path => page.goto(base + path);
  const button = name => page.getByRole('button', { name, exact: typeof name === 'string' });
  const click = name => button(name).click();
  const pick = async (name, text) => {
    const combo = page.getByRole('combobox', { name, disabled: false });
    await combo.fill(text);
    const choice = page.locator('.ant-select-dropdown:visible .ant-select-item-option-content').filter({ hasText: text }).last();
    await choice.waitFor();
    await combo.press('Enter');
    if (name !== '允许的 Target') await choice.waitFor({ state: 'hidden' });
  };
  const noOverflow = () => page.waitForFunction(() => document.documentElement.scrollWidth <= innerWidth);
  const unexpected = [];
  const writes = [];
  const errors = [];
  const onError = error => errors.push(error.message);
  page.on('pageerror', onError);
  let role = 'admin', usageMode = 'ok', granted = false, added = false, currentQuery, keyBody;
  const team = { id: 'team-1', name: '开发团队', enabled: 1, quota: 55, max_inflight: 100 };
  const project = { id: 'proj-1', name: '服务项目', enabled: 1, team_id: team.id, quota: null, max_inflight: 50 };
  const app = { id: 'app-1', name: '示例应用', enabled: 1, project_id: project.id, owner_id: 'm', quota: 0, max_inflight: 10 };
  const svc = { id: 'model-1', name: '示例服务', route_id: 'auto', enabled: 1, targets: '["t"]', max_calls: 7, max_parallel: 3,
    max_probe_calls: 1, max_background_calls: 0, max_intermediate_bytes: 1024, deadline_ms: 4000, max_request_cost_milli: 12 };
  const services = [svc, { ...svc, name: '停用服务', id: 'paused', enabled: 0 }, { ...svc, name: '其他服务', id: 'other' }];
  const record = { request_id: 'req-1', event_id: 'producer-1:1', attempt_id: 'attempt-1', app_id: app.id, service_id: svc.id,
    runtime_revision: 'rev-ui', work_class: 'essential', target_id: 't', provider_id: 'mock', account_id: 'owner',
    phase: 'completed', status: 200, usage_state: 'unknown', plan_id: 'plan-ui', node_id: 'node-ui', timestamp: '2026-08-01T10:00:00Z' };
  const usage = { from_month: '2026-08', to_month: '2026-08', timezone: 'Asia/Shanghai', archived_periods: ['2026-08'],
    summary: [{ attempts: 3, known_tokens: 9, estimated_tokens: 1, unknown_attempts: 1, estimated_attempts: 1, pending_attempts: 0 }],
    data: [{ ...record, id: 1, period: '2026-08', record: JSON.stringify(record) }], collector_error: '归集延迟' };
  const manifest = { schema_version: 'xrouter/v1', mode: 'managed', providers: { mock: { kind: 'openai' } }, services: { 'model-1': { max_calls: 7 } } };
  await page.unrouteAll();
  await page.route('**/api/**', async route => {
    const req = route.request();
    const endpoint = req.url().split('/api/')[1];
    const path = endpoint.split('?')[0];
    const json = value => route.fulfill({ json: value });
    const data = list => json({ data: list });
    const fail = (status, error) => route.fulfill({ status, json: { error } });
    const ok = () => route.fulfill({ status: 204 });
    if (req.method() !== 'GET') {
      const input = req.postDataJSON();
      writes.push({ method: req.method(), path, input });
      if (path === 'teams/team-1') { Object.assign(team, input); return ok(); }
      if (path === 'services' && role === 'admin') return json({ id: input.id });
      if (path === 'apps' && role === 'team_admin') return json({ id: 'app-3' });
      if (path === 'projects' && role === 'team_admin') return json({ id: 'project-3' });
      if (path === 'services/model-1') { Object.assign(svc, input); return ok(); }
      if (path === 'memberships' && role === 'admin') { added = !input.remove; return ok(); }
      if (path === 'grants' && input.app_id === app.id) { granted = !input.remove; return ok(); }
      if (path === 'keys') { keyBody = input; return json({ id: 'test-id', key: 'synthetic-single-use' }); }
      if (path === 'keys/test-id') return ok();
      if (path === 'targets/t/test') return json({ ok: true, target_id: 't', duration_ms: 9, upstream_status: 200, request_id: 'req-1', upstream_attempted: true, usage: null });
      if (path === 'drafts') return json({ id: 'draft-one', version: 1, base_revision: 'rev-ui' });
      if (path === 'drafts/draft-one/validate' || path === 'validate') return json({ valid: true });
      if (path === 'publish') return fail(409, '草稿版本冲突');
    } else {
      if (path === 'me') return json({ role, username: role === 'member' ? '成员' : '管理员', id: role === 'member' ? 'm' : 'admin' });
      if (path === 'teams') return data([team]);
      if (path === 'projects') return data([project]);
      if (path === 'apps') return data([app, { ...app, name: '尚未授权的应用', id: 'app-2' }]);
      if (path === 'services') return data(role === 'admin' ? services : services.filter(s => s.enabled));
      if (path === 'users' && role === 'admin') return data([{ id: 'm', username: '成员', enabled: 1 }]);
      if (path === 'memberships' && role !== 'member') return data(added ? [{ user_id: 'm', username: '成员', enabled: 1 }] : []);
      if (path === 'grants' && endpoint.includes('team_id=team-1')) return data([{ service_id: svc.id, effective: true }, { service_id: 'paused', effective: false }]);
      if (path === 'grants' && endpoint.includes('app_id=')) return data(granted && endpoint.includes('app_id=app-1') ? [{ service_id: svc.id, effective: true }] : []);
      if (path === 'keys') return data(keyBody && endpoint.includes('app_id=app-1') ? [{ id: 'test-id', name: '示例 Key', enabled: 1, services: '[]', prefix: 'fixture', max_inflight: 10 }] : []);
      if (path === 'usage') {
        currentQuery = endpoint;
        if (usageMode === 'fail') return fail(503, '用量暂时不可用');
        if (usageMode === 'empty') return json({ ...usage, summary: [], data: [], archived_periods: [] });
        return json(usage);
      }
      if (role === 'admin') {
        if (path === 'upstreams/accounts') return json({ accounts: [{ id: 'owner', provider: 'mock', enabled: true }, { id: 'new-account', enabled: false }] });
        if (path === 'upstreams/targets') return json({ targets: [{ id: 't', account: 'owner', model: 'm', protocol: 'chat' }] });
        if (path === 'upstreams/health') return json({ accounts: { owner: { total_requests: 2, breaker_open: true, total_failures: 2, total_success: 0 }, 'new-account': { total_requests: 0 } } });
        if (path === 'runtime') return json({ revision_id: 'rev-ui', mode: 'managed' });
        if (path === 'runtime/export') return json(manifest);
        if (path === 'capabilities') return json({ routes: [{ route_id: 'auto', algorithm: 'auto_v1', publishable: true }] });
        if (path === 'releases') return data([{ id: 'rel-ui', operation: 'apply', status: 'active', revision: 'rev-ui', expected_revision: 'rev-old',
          created_at: '2026-08-01T10:00:00Z', draft_version: 1, core_receipt: '{}', manifest: JSON.stringify(manifest) }]);
        if (path === 'drafts') return data([]);
        if (path === 'drafts/draft-one') return json({ id: 'draft-one', version: 1, base_revision: 'rev-ui', manifest });
      }
    }
    unexpected.push([role, req.method(), path]); return fail(403, '不允许的接口');
  });
  await page.setViewportSize({ width: 1400, height: 950 });
  await goto('/teams');
  await click(/编.*辑/);
  const quota = page.getByLabel('月度软 Token 配额', { exact: true });
  await quota.fill('9007199254740993'); await click(/保.*存/);
  await page.getByText(/请输入 0 至 .* 之间的整数/).waitFor();
  expect(writes.length === 0, '超出整数精度仍提交');
  await quota.fill('0'); await click(/保.*存/);
  await page.getByText('禁止消耗（0）', { exact: true }).waitFor();
  expect(JSON.stringify(writes.at(-1).input) === '{"quota":0}', '配额提交带入未更改字段');
  await click(/编.*辑/); await quota.fill(''); await click(/保.*存/);
  await page.getByText('本层不限制', { exact: true }).waitFor();
  expect(team.quota === null, '清空配额没有提交 null');
  await goto('/services');
  await page.getByRole('row').filter({ hasText: '示例服务' }).getByRole('button', { name: /编.*辑/ }).click();
  await page.getByLabel('并行上限', { exact: true }).fill('8'); await click(/保.*存/);
  await page.getByText('请输入 0 至 7 之间的整数').waitFor();
  await page.getByLabel('并行上限', { exact: true }).fill('4'); await click(/保.*存/);
  await page.getByRole('dialog').waitFor({ state: 'hidden' });
  expect(JSON.stringify(writes.at(-1).input) === '{"max_parallel":4}', '预算提交错误');
  await click('新增模型服务');
  await page.getByLabel('名称', { exact: true }).fill('新服务');
  await page.getByLabel('公开服务 ID', { exact: true }).fill('public/model');
  await pick('绑定 Core Route ID', 'auto');
  await pick('允许的 Target', 't'); await page.getByLabel('调用上限', { exact: true }).focus(); await click(/保.*存/);
  await page.getByRole('dialog').waitFor({ state: 'hidden' });
  expect(writes.at(-1).input.targets.join() === 't' && writes.at(-1).input.route_id === 'auto', '创建服务缺少绑定');
  await goto('/grants'); await pick('选择团队', '开发团队');
  await pick('团队成员选择', '成员'); await click('添加成员');
  await page.getByText('成员', { exact: true }).waitFor();
  expect(added && writes.at(-1).input.user_id === 'm', '团队成员未正确提交');
  await goto('/upstreams');
  await page.getByText('熔断中', { exact: true }).waitFor(); await page.getByText('尚无样本', { exact: true }).waitFor();
  await click('测试连接'); expect(writes.at(-1).path !== 'targets/t/test', '未确认已调用上游');
  await page.getByRole('dialog').getByRole('button', { name: /确.*定/ }).click();
  await page.getByText('连接测试通过', { exact: true }).waitFor();
  expect(writes.at(-1).input.confirm, '连接测试未明确确认');
  await goto('/runtime'); await click('读取当前配置'); await click('校验配置');
  await page.getByText('校验通过', { exact: true }).waitFor();
  expect(writes.at(-1).path === 'validate' && writes.at(-1).input.schema_version === 'xrouter/v1', '直接校验应发送当前配置');
  await click('保存草稿');
  await page.getByText('已保存草稿', { exact: true }).waitFor();
  await click('校验配置');
  await page.getByText('校验通过', { exact: true }).waitFor();
  const validation = writes.at(-1);
  expect(validation.path === 'drafts/draft-one/validate' && validation.input.draft_version === 1 &&
    validation.input.expected_revision === 'rev-ui' && !validation.input.manifest, '校验未使用固定草稿');
  await click('发布到 Core'); await page.getByRole('dialog').getByRole('button', { name: /确.*定/ }).click();
  await page.getByText(/草稿版本冲突/).waitFor();
  expect(writes.at(-1).input.draft_version === 1 && writes.at(-1).input.expected_revision === 'rev-ui' && !writes.at(-1).input.manifest, '发布未使用固定草稿');
  await goto('/plan'); await page.getByRole('combobox', { name: '试算 model ID' }).waitFor();
  expect(await button(/Preview/).count() === 0, 'Platform 不应展示未提供的 Preview');

  role = 'team_admin';
  await goto('/grants'); await pick('选择团队', '开发团队');
  await page.getByText('成员', { exact: true }).waitFor();
  expect(!await button('添加成员').count() && !await button('授予服务').count(), '团队管理员越权');
  await pick('选择应用', '示例应用'); await pick('应用服务授权选择', '示例服务'); await click('授予服务');
  await button('撤销授权').waitFor();
  expect(granted && writes.at(-1).input.service_id === svc.id && writes.at(-1).input.app_id === app.id && !writes.at(-1).input.team_id, '应用授权范围错误');
  await goto('/users'); await page.getByText('无权访问用户', { exact: true }).waitFor();
  await goto('/projects'); await click('新增项目');
  await page.getByLabel('名称', { exact: true }).fill('新项目');
  await pick('所属团队', '开发团队'); await click(/保.*存/);
  await page.getByRole('dialog').waitFor({ state: 'hidden' });
  expect(writes.at(-1).input.team_id === team.id && writes.at(-1).input.quota === null, '团队管理员项目归属或默认配额错误');
  await goto('/apps'); await click('新增应用');
  await page.getByLabel('名称', { exact: true }).fill('新应用');
  await pick('所属项目', '服务项目'); await pick('应用负责人', '成员'); await click(/保.*存/);
  await page.getByRole('dialog').waitFor({ state: 'hidden' });
  expect(writes.at(-1).input.project_id === project.id && writes.at(-1).input.owner_id === 'm', '应用归属或成员分配错误');

  role = 'member';
  await goto('/grants'); await page.getByText('无权访问成员与授权', { exact: true }).waitFor();
  await goto('/runtime'); await page.getByText('无权访问配置与发布', { exact: true }).waitFor();
  await goto('/apps'); await page.getByRole('row').filter({ hasText: '示例应用' }).getByText('管理 Key').click();
  await page.getByText('示例服务 · model-1', { exact: true }).waitFor();
  expect(await page.getByText(/其他服务|停用服务/).count() === 0, 'Key 页面显示非应用服务');
  await page.getByLabel('Key 名称').fill('示例 Key'); await click('创建 Key');
  await page.getByText('请立即复制完整 Key，关闭后无法找回', { exact: true }).waitFor();
  expect(keyBody.app_id === app.id && keyBody.max_inflight === 10, 'Key 没有绑定应用');
  await click('修改并发');
  await page.getByRole('dialog').getByLabel('Key 并发上限').fill('3'); await click('保存并发');
  await page.getByRole('dialog').waitFor({ state: 'hidden' });
  expect(writes.at(-1).input.max_inflight === 3 && writes.at(-1).method === 'PATCH', '并发修改未落到所选 Key');
  await pick('选择应用', '尚未授权的应用');
  await page.getByText(/应用当前没有可用服务/).waitFor();
  expect(await page.getByRole('combobox', { name: '进一步缩小服务范围' }).isDisabled() &&
    await page.getByText('synthetic-single-use').count() === 0 && !await page.getByText('示例服务 · model-1').count(), '切换应用后残留上一个应用的数据');
  await goto('/?app_id=app-1'); await page.getByText(/用量不完整/).waitFor();
  expect(currentQuery.includes('app_id=app-1'), '用量未带入应用筛选');
  await page.getByText(/汇总包含已归档月份/).waitFor();
  await page.locator('button.ant-table-row-expand-icon').click();
  await page.getByText('plan-ui', { exact: true }).waitFor(); await page.getByText('node-ui', { exact: true }).waitFor();
  await click('同请求尝试'); await page.getByText(/按请求 ID 只查询/).waitFor();
  expect(currentQuery.includes('request_id=req-1') && !currentQuery.includes('app_id='), '同请求未清除其他筛选');
  usageMode = 'fail'; await click('刷新首页');
  await page.getByText(/用量暂时不可用/).waitFor();
  expect(!await page.getByText('rev-ui', { exact: true }).count(), '失败后残留旧用量');
  usageMode = 'empty'; await click('刷新首页');
  await page.getByText('当前月份和权限范围内没有匹配的调用').waitFor();
  await page.setViewportSize({ width: 375, height: 800 }); await noOverflow();
  await button(/导.*航/).focus(); await page.keyboard.press('Enter');
  await page.getByRole('link', { name: '应用', exact: true }).click();
  await page.getByRole('heading', { name: '应用', exact: true }).waitFor(); await noOverflow();
  await goto('/keys?app_id=hidden'); await page.getByText('应用不存在或没有访问权限').waitFor(); await noOverflow();
  page.off('pageerror', onError);
  expect(!unexpected.length, '未授权或意外请求 ' + JSON.stringify(unexpected));
  expect(!errors.length, '浏览器异常 ' + errors.join('，'));
  return 'PASS · 三种角色、软配额、预算、成员与授权回读、健康、草稿冲突、Key、用量、权限、错误与 375px 键盘';
}
