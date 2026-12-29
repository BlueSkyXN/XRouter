// playwright-cli run-code --filename=...，起始页由 serve-ui.mjs 提供。
async page => {
  const base = page.url().match(/^http:\/\/127\.0\.0\.1:\d+/)?.[0];
  if (!base) throw new Error('需要本地静态测试页');
  const expect = (value, label) => { if (!value) throw new Error(label); };
  const button = name => page.getByRole('button', { name, exact: true });
  const click = name => button(name).click();
  const tab = name => page.getByRole('tab', { name, exact: true }).click();
  const pick = async (name, value) => {
    const input = page.getByRole('combobox', { name, exact: true });
    if (name === '资源 ID') {
      await input.fill(value);
      await page.locator('.ant-select-dropdown:visible .ant-select-item-option-content').filter({ hasText: value }).first().waitFor();
      await input.press('Enter');
    } else {
      await input.press('ArrowDown');
      await page.locator('.ant-select-dropdown:visible').getByText(value, { exact: true }).last().click();
    }
  };
  const noOverflow = () => page.waitForFunction(() => document.documentElement.scrollWidth <= innerWidth);
  const config = {
    mode: 'standalone', schema_version: 'xrouter/v1', server: { listen: ':8000' }, admin: { enabled: true },
    providers: { mock: { kind: 'openai', adapter: 'openai_http_v1', protocols: ['chat'] } },
    accounts: { a: { provider: 'mock', base_url: 'http://127.0.0.1/v1', credential_ref: { env: 'TEST_ONLY' } } },
    models: { m: { capabilities: { chat: true } } }, targets: { t: { account: 'a', model: 'm', protocol: 'chat' } },
    routes: { auto: { kind: 'auto', algorithm: 'two_stage_v1', candidates: ['t'] }, 'flow/test': {
      type: 'mov', kind: 'mov', flow: 'parallel_synthesize_v2', references: ['t'], aggregator: 't',
      reference_prompt: 'old', opaque: { keep: true }, judge: { enabled: false, other: 17 },
    } },
    services: { example: { route: 'auto', targets: ['t'], max_calls: 7, max_probe_calls: 2 } },
  };
  let managed = false, validated, submitted, previews = 0, calls = 0, writes = 0, previous = 'r1';
  const unknown = [];
  page.setDefaultTimeout(4000);
  await page.unrouteAll();
  await page.route('**/console/api/**', async route => {
    const req = route.request();
    const path = req.url().split('/console/api/')[1].split('?')[0];
    const json = value => route.fulfill({ json: value });
    if (req.method() === 'POST' && !['plan', 'validate'].includes(path)) writes++;
    if (path === 'runtime/status') return json({ mode: managed ? 'managed' : 'standalone', revision_id: 'r2', previous_revision: 'r1', persistent_state: false });
    if (path === 'runtime/export') return json(config);
    if (path === 'runtime/previous') return json({ revision_id: previous, manifest: { ...config, services: {} } });
    if (path === 'calls') return json({ summary: { attempts: 1, known_tokens: 0, unknown_attempts: 1 }, data: [{
      start_retained: false, record: { request_id: 'req-ui', attempt_id: 'attempt-ui', producer_id: 'p', target_id: 't', account_id: 'a',
        work_class: 'background', phase: 'interrupted', usage_state: 'unknown', runtime_revision: 'r2' },
    }] });
    if (path === 'capabilities') return json({ service_algorithms: ['direct_v1', 'auto_v1'], routes: [{ route_id: 'auto', algorithm: 'auto_v1' }] });
    if (path === 'validate') { validated = req.postDataJSON(); return json(validated.routes['flow/test'].reference_prompt === 'fixed' ? { valid: true } : { valid: false, problems: ['示例引用失效'] }); }
    if (path === 'runtime/apply') { submitted = req.postDataJSON(); return route.fulfill({ status: 409, json: { error: { message: '版本冲突' } } }); }
    if (path === 'preview') { previews++; return json({ route: 'auto', judge: { fired: false, reason: '未触发阈值' }, planned_targets: ['t'] }); }
    if (path === 'plan') {
      const data = req.postDataJSON(); calls++;
      if (data.kind !== 'responses' || data.body.input !== 'test') return route.fulfill({ status: 400, json: { error: '试算协议错误' } });
      return json({ route: 'auto', plan_id: 'plan-ui-test', plan_type: 'auto', max_calls: 1, max_parallel: 1,
        eligibility: { Eligible: ['t'], Filtered: [{ target: 't2', reason: '协议不匹配' }] },
        nodes: [{ NodeID: 'node-1', NodeType: 'invoke', ModelID: 'm', TargetID: 't', CandidateTargets: ['t'] }] });
    }
    unknown.push(path); return route.fulfill({ status: 404, json: { error: '未模拟接口' } });
  });
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.goto(base + '/console/runtime');
  await click('读取当前配置');
  await pick('资源类型', '服务与请求预算');
  await page.getByText('单请求预算', { exact: true }).click();
  await page.getByLabel('调用上限', { exact: true }).fill('9007199254740993');
  await page.getByText('超出非负安全整数范围，已保留原值').waitFor();
  expect(await page.getByLabel('调用上限', { exact: true }).inputValue() === '7', '超出精度的整数被默默替换');
  await pick('资源类型', 'Route 策略与 Flow');
  await pick('资源 ID', 'flow/test');
  await page.getByText('合成 Prompt', { exact: true }).click();
  await page.getByLabel('参考回答提示词', { exact: true }).fill('changed');
  await tab('高级 JSON');
  const raw = page.getByLabel('运行配置 JSON');
  const edited = JSON.parse(await raw.inputValue());
  expect(edited.routes['flow/test'].reference_prompt === 'changed' && edited.routes['flow/test'].opaque.keep, '表单必须保留未知内容');
  await raw.fill('{');
  expect(await button('校验配置').isDisabled(), 'JSON 错误仍可提交');
  await raw.fill(JSON.stringify(edited));
  await tab('版本差异');
  await page.getByText('/routes/flow~1test/reference_prompt', { exact: true }).waitFor();
  await click('比较前驱与生效版本');
  await page.getByText('/services/example/max_calls', { exact: true }).waitFor();
  await click('返回编辑差异');
  previous = 'changed';
  await click('比较前驱与生效版本');
  await page.getByText(/前驱版本发生变化/).waitFor();
  await click('校验配置');
  await page.getByText('示例引用失效', { exact: true }).waitFor();
  expect(validated.routes['flow/test'].judge.other === 17 && !previews && !writes, '校验请求变更了未编辑配置或调用了上游');
  expect(await button('发布到 Core').isDisabled(), '校验失败后仍可发布');
  await tab('高级 JSON');
  edited.routes['flow/test'].reference_prompt = 'fixed';
  await raw.fill(JSON.stringify(edited));
  await click('校验配置');
  await page.getByText('校验通过', { exact: true }).waitFor();
  await click('发布到 Core');
  await page.getByRole('dialog').getByRole('button', { name: /确.*定/ }).click();
  await page.getByText(/版本冲突/).waitFor();
  expect(submitted.expected_active_revision === 'r2' && !submitted.manifest.server && submitted.manifest.routes['flow/test'].opaque.keep, '发布未绑定原版本');
  await page.goto(base + '/console/plan');
  await page.getByRole('combobox', { name: '试算 model ID' }).fill('auto');
  await page.getByLabel('用户输入').fill('test');
  await page.getByText('Responses', { exact: true }).click();
  await button('生成 Plan（零调用）').focus(); await page.keyboard.press('Enter');
  await page.getByText('node-1', { exact: true }).waitFor();
  await page.getByText('协议不匹配', { exact: true }).waitFor();
  expect(calls === 1 && previews === 0, 'Plan 不应触发 Preview');
  await click('Preview（可能产生 Judge 用量）');
  expect(previews === 0, '尚未确认即触发探测');
  await click('执行探测');
  await page.getByText('未触发阈值', { exact: true }).waitFor();
  expect(previews === 1, '探测派发次数不符');
  await page.goto(base + '/console/calls?request_id=req-ui');
  await page.locator('button.ant-table-row-expand-icon').click();
  await page.getByText('后台调用', { exact: true }).waitFor();
  await page.getByText('attempt-ui', { exact: true }).waitFor();
  expect(await page.getByText('未记录', { exact: true }).count() >= 2, '历史记录缺失标识没有明示');
  managed = true;
  await page.setViewportSize({ width: 375, height: 800 });
  await page.goto(base + '/console/runtime'); await click('读取当前配置');
  await page.getByLabel('供应商类型').waitFor();
  expect(await button('发布到 Core').isDisabled() && await button('新增资源').isDisabled() && await page.getByLabel('供应商类型').isDisabled(), '托管模式允许编辑');
  await noOverflow();
  await tab('高级 JSON');
  expect(!(await page.getByLabel('运行配置 JSON').isEditable()), '托管模式允许修改 JSON');
  await noOverflow();
  await page.goto(base + '/console/plan');
  await page.getByRole('combobox', { name: '试算 model ID' }).fill('auto');
  await page.keyboard.press('Escape');
  expect(await button('Preview（可能产生 Judge 用量）').isDisabled(), '托管 Console 允许探测');
  await noOverflow();
  expect(writes === 2 && unknown.length === 0, '意外接口调用 ' + unknown.join(','));
  return 'PASS · Console 配置、差异、校验、发布冲突、试算、探测确认、托管只读、键盘与窄屏';
}
