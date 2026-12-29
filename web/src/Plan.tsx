import { useState } from 'react';
import { Alert, App, AutoComplete, Button, Card, Descriptions, Form, Input, Radio, Space, Table, Tabs, Tag, Typography } from 'antd';
import { api, consoleMode } from './api';
import { isObject, parseObject } from './manifest';
import { ErrorBox, JSONView, Page, Row, useData } from './shared';

const join = (values?: string[]) => values?.join('、') || '—';

function Explanation({ result, preview }: { result: Row; preview: boolean }) {
  const features = result.features ?? {};
  const ranking = result.model_routing;
  const rows = (ranking?.SelectedModels ?? []).map((id: string) => ({
    id, score: ranking.Scores?.[id], breakdown: ranking.ScoreBreakdown?.[id], deployment: result.models?.find((m: Row) => m.ModelID === id),
  }));
  return <Card className="section" title={preview ? 'Preview 实时解释' : 'Plan 静态计划'}>
    <Descriptions size="small" bordered column={{ xs: 1, sm: 2, lg: 3 }}>
      <Descriptions.Item label="路由">{result.route}</Descriptions.Item>
      <Descriptions.Item label="策略">{result.plan_type}</Descriptions.Item>
      <Descriptions.Item label="Flow">{result.flow_id || '—'}</Descriptions.Item>
      {!preview && <>
        <Descriptions.Item label="计划 ID">{result.plan_id}</Descriptions.Item>
        <Descriptions.Item label="图内调用上界">{result.max_calls ?? '未知'}</Descriptions.Item>
        <Descriptions.Item label="图内最大并行">{result.max_parallel ?? '未知'}</Descriptions.Item>
        <Descriptions.Item label="估算口径" span={3}>{result.bound_scope} · {result.estimate_basis} · {result.observations}</Descriptions.Item>
      </>}
      <Descriptions.Item label="输入 Token 估算">{features.EstimatedInputTokens ?? '未知'}</Descriptions.Item>
      <Descriptions.Item label="输出 Token">{features.MaxOutputTokens ?? '未知'}</Descriptions.Item>
      <Descriptions.Item label="复杂度">{features.Complexity ?? '未知'}</Descriptions.Item>
      <Descriptions.Item label="通过筛选" span={3}>{join(result.eligibility?.Eligible)}</Descriptions.Item>
      {preview && <Descriptions.Item label="计划部署" span={3}>{join(result.planned_targets)}</Descriptions.Item>}
    </Descriptions>
    {!preview && <Typography.Paragraph type="secondary" className="section">静态计划只覆盖核心策略图。路由 Judge、旁路和协议重试可能增加实际尝试。原始结果中的 est_cost 是价率指标，est_latency 是延迟先验。</Typography.Paragraph>}
    {preview && <Alert type="info" className="section" message={result.judge ? (result.judge.fired ? 'Judge 已触发' : 'Judge 未触发') : '未返回 Judge 轨迹'}
      description={result.judge && <>{result.judge.reason} {Object.entries(result.judge.adjusted ?? {}).map(([id, n]) => <Tag key={id}>{id} · {String(n)}</Tag>)}</>}/>}
    {!!result.eligibility?.Filtered?.length && <Table<Row> size="small" rowKey={r => r.target + ':' + r.reason} dataSource={result.eligibility.Filtered}
      columns={[{ title: '排除的部署', dataIndex: 'target' }, { title: '原因', dataIndex: 'reason' }]}/>}
    {!!rows.length && <Table<Row> size="small" rowKey="id" dataSource={rows} scroll={{ x: preview ? 770 : 500 }}
      columns={[
        { title: '逻辑模型（按 Core 顺序）', dataIndex: 'id' }, { title: '评分', dataIndex: 'score' },
        ...(preview ? [
          { title: '预测部署', render: (_: unknown, row: Row) => row.deployment?.PlannedTarget || '—' },
          { title: '预期成本', render: (_: unknown, row: Row) => row.deployment?.ExpectedCost ?? '未知' },
          { title: '延迟先验（ms）', render: (_: unknown, row: Row) => row.deployment?.LatencyMS ?? '未知' },
        ] : []),
      ]}
      expandable={{ expandedRowRender: row => <Space wrap>{Object.entries(row.breakdown ?? {}).map(([key, value]) =>
        typeof value === 'number' ? <Tag key={key}>{key} · {value}</Tag> : null)}</Space> }}/>}
    {!!result.nodes?.length && <Table<Row> size="small" rowKey="NodeID" dataSource={result.nodes} scroll={{ x: 940 }} columns={[
      { title: '执行节点', dataIndex: 'NodeID' }, { title: '操作', dataIndex: 'NodeType' }, { title: '工作类别', dataIndex: 'WorkClass' },
      { title: '依赖', dataIndex: 'DependsOn', render: join }, { title: '模型 / 池', render: (_, row) => [row.ModelID, row.PoolID].filter(Boolean).join(' / ') || '—' },
      { title: '预测部署', dataIndex: 'TargetID' }, { title: '候选范围', dataIndex: 'CandidateTargets', render: join },
    ]}/>}
    <details className="section"><summary>完整解释 JSON</summary><JSONView value={result}/></details>
  </Card>;
}

export function Plan() {
  const { modal } = App.useApp();
  const capabilities = useData('/capabilities');
  const runtime = useData(consoleMode ? '/runtime/status' : '/runtime');
  const [text, setText] = useState(JSON.stringify({ model: '', kind: 'chat', body: { messages: [{ role: 'user', content: '' }] } }, null, 2));
  const [result, setResult] = useState<{ data: Row; preview: boolean }>();
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  let request: Row = {};
  let syntax = '';
  try { request = parseObject(text); } catch (e) { syntax = String(e); }
  const kind = request.kind ?? 'chat';
  const body = request.body;
  const message = body?.messages?.[0];
  const simple = isObject(body) && (kind === 'responses'
    ? typeof body.input === 'string' && body.messages === undefined
    : kind === 'chat' && body.input === undefined && Array.isArray(body.messages) && body.messages.length === 1 &&
      message?.role === 'user' && typeof message?.content === 'string' && Object.keys(message).length === 2);
  const model = typeof request.model === 'string' ? request.model : '';
  const prompt = simple ? (kind === 'chat' ? message.content : body.input) : '';
  const candidates = capabilities.data.routes ?? [];
  const selected = candidates.find((r: Row) => r.route_id === model);
  const allowPreview = consoleMode && !runtime.error && runtime.data.mode === 'standalone' &&
    !['direct_v1', 'mov_v2'].includes(selected?.algorithm);
  const valid = model.trim() && isObject(body) && ['chat', 'responses'].includes(kind);
  function edit(next: string) { setText(next); setError(''); setResult(undefined); }
  function change(input: Row) { edit(JSON.stringify({ ...request, ...input }, null, 2)); }
  function changePrompt(nextKind: string, input: string) {
    const nextBody = { ...body };
    if (nextKind === 'chat') { delete nextBody.input; nextBody.messages = [{ role: 'user', content: input }]; }
    else { delete nextBody.messages; nextBody.input = input; }
    change({ kind: nextKind, body: nextBody });
  }
  async function run(preview: boolean) {
    if (!valid || (preview && !allowPreview)) return;
    setBusy(true); setError(''); setResult(undefined);
    try { setResult({ data: await api<Row>(preview ? '/preview' : '/plan', 'POST', request), preview }); }
    catch (e) { setError(String(e)); } finally { setBusy(false); }
  }
  return <Page title="路由试算" description="按已生效的配置试算。选择 Route 或输入公开模型 ID，可在高级 JSON 中传入多轮消息、工具和生成参数。">
    <ErrorBox error={error || syntax || capabilities.error || runtime.error}/>
    <Card>
      <Tabs items={[
        { key: 'form', label: '试算请求', children: !syntax && <Form layout="vertical" disabled={busy}>
          <div className="two-col">
            <Form.Item label="公开模型或 Route ID"><AutoComplete aria-label="试算 model ID" value={model} onChange={v => change({ model: v })}
              options={candidates.map((row: Row) => ({ value: row.route_id }))} filterOption={(input, option) => String(option?.value).includes(input)}/></Form.Item>
            <Form.Item label="协议"><Radio.Group value={kind} disabled={!simple || busy} onChange={event => changePrompt(event.target.value, prompt)}
              options={[{ value: 'chat', label: 'Chat Completions' }, { value: 'responses', label: 'Responses' }]}/></Form.Item>
          </div>
          {simple ? <Form.Item label="用户输入"><Input.TextArea aria-label="用户输入" value={prompt} onChange={event => changePrompt(kind, event.target.value)} rows={4}/></Form.Item>
            : <Alert type="info" message="请在高级 JSON 中编辑当前协议和请求正文。多轮、工具或多模态输入会完整保留。"/>}
        </Form> },
        { key: 'json', label: '高级 JSON', children: <Input.TextArea aria-label="计划请求 JSON" className="config-editor" rows={12} value={text} readOnly={busy} onChange={e => edit(e.target.value)}/> },
      ]}/>
      <Space wrap>
        <Button type="primary" disabled={!valid || busy} onClick={() => run(false)}>生成 Plan（零调用）</Button>
        {consoleMode && <Button disabled={!valid || busy || !allowPreview} onClick={() => modal.confirm({
          title: '执行 Preview 探测？', content: '实时试算可能向上游发送 Judge 探测并产生用量或费用，不调用最终答题模型。', okText: '执行探测', onOk: () => run(true),
        })}>Preview（可能产生 Judge 用量）</Button>}
      </Space>
      {consoleMode && <Typography.Paragraph className="section" type="secondary">Preview 仅适用于独立模式的两阶段 Auto 路由。</Typography.Paragraph>}
    </Card>
    {result && <Explanation result={result.data} preview={result.preview}/>}
  </Page>;
}
