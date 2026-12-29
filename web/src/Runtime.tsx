import { useState } from 'react';
import { App, Alert, Button, Card, Input, Select, Space, Table, Tag, Typography } from 'antd';
import { api, APIError, consoleMode } from './api';
import { ErrorBox, JSONView, Page, Row, useData } from './shared';

const stateLabels: Record<string, string> = {
  active: '已生效', superseded: '已被后续版本替代', publishing: '发布中', unconfirmed: '结果待核实', conflict: '版本冲突', failed: '失败', canceled: '已取消该次操作',
  resolved_unknown: '当前状态已核对，历史结果未知',
};
type ConsoleOperation = { id: string; kind: 'apply' | 'rollback'; expected: string };
const consoleOperationStorage = 'xrouter.console.pending-operation.v1';
function loadConsoleOperation(): ConsoleOperation | undefined {
  if (!consoleMode) return undefined;
  try {
    const value = JSON.parse(sessionStorage.getItem(consoleOperationStorage) || 'null');
    if (value && /^op_[A-Za-z0-9_-]{20,100}$/.test(value.id) && ['apply', 'rollback'].includes(value.kind) && typeof value.expected === 'string') return value;
  } catch { /* 存储不可用时，发布前的持久意图写入会明确失败。 */ }
  return undefined;
}
function ReleaseHistory() {
  const { modal } = App.useApp();
  const history = useData('/releases');
  const [error, setError] = useState('');
  const [resolving, setResolving] = useState('');
  return <Card title="发布记录" extra={<Button onClick={history.reload}>刷新记录</Button>}>
    <ErrorBox error={error || history.error} />
    <Table<Row> rowKey="id" loading={history.loading} dataSource={history.data.data ?? []} scroll={{ x: 780 }} columns={[
      { title: '操作', dataIndex: 'operation' },
      { title: '状态', dataIndex: 'status', render: value => <Tag color={value === 'active' ? 'green' : value === 'unconfirmed' ? 'orange' : undefined}>{stateLabels[value] ?? value}</Tag> },
      { title: '运行版本', dataIndex: 'revision', ellipsis: true },
      { title: '草稿版本', dataIndex: 'draft_version' },
      { title: '时间', dataIndex: 'created_at', render: value => new Date(value).toLocaleString('zh-CN', { hour12: false }) },
      { title: '恢复', render: (_, row) => row.status === 'unconfirmed' ? <Button loading={resolving === row.id} disabled={Boolean(resolving)} onClick={() => modal.confirm({
        title: '核实并结束这次待定发布？', content: row.core_operation_id ? '已提交则读取回执；尚未提交则在 Core 持久取消该操作，阻止迟到请求。不会重新发布或回滚运行配置。' : '这条旧记录没有操作 ID。仅在 Core 已拒绝旧无 ID 写入时，核对当前版本并保留历史结果未知，不把它标记为成功或失败。',
        onOk: async () => {
          setResolving(row.id); setError('');
          try { const status = await api<Row>('/runtime'); await api(`/releases/${encodeURIComponent(row.id)}/resolve`, 'POST', { confirm: true, expected_revision: status.revision_id }); await history.reload(); }
          catch (e) { setError(String(e)); } finally { setResolving(''); }
        },
      })}>核实并结束</Button> : null },
    ]} expandable={{ expandedRowRender: row => <JSONView value={{ operation_id: row.core_operation_id, message: row.message, receipt: JSON.parse(row.core_receipt || '{}') }} /> }} />
    <Typography.Paragraph type="secondary">后台只查询操作回执，不自动重发。查不到回执不代表没有执行；可显式核实并结束本次操作后重新编辑发布。</Typography.Paragraph>
  </Card>;
}
function DraftPicker({ onLoad, refresh }: { onLoad: (id: string) => void; refresh: number }) {
  const drafts = useData('/drafts?refresh=' + refresh);
  return <Select style={{ minWidth: 240 }} placeholder="读取已保存草稿" allowClear value={undefined}
    loading={drafts.loading} onChange={id => { if (id) onLoad(id); }}
    options={(drafts.data.data ?? []).map((d: Row) => ({ value: d.id, label: `${d.id.slice(0, 16)} · v${d.version}` }))} />;
}

export function Runtime() {
  const { modal } = App.useApp();
  const capabilities = useData('/capabilities');
  const runtime = useData(consoleMode ? '/runtime/status' : '/runtime');
  const [text, setText] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<Row>();
  const [draft, setDraft] = useState<{ id: string; version: number }>();
  const [base, setBase] = useState('');
  const [dirty, setDirty] = useState(false);
  const [refresh, setRefresh] = useState(0);
  const [pending, setPending] = useState<ConsoleOperation | undefined>(loadConsoleOperation);
  const readOnly = consoleMode && runtime.data.mode !== 'standalone';

  function finishConsoleOperation(receipt: Row, operation: ConsoleOperation) {
    if (receipt.schema !== 'xrouter.operation.v1' || receipt.operation_id !== operation.id || !['committed', 'rejected', 'conflict', 'canceled', 'interrupted'].includes(receipt.status)) throw new Error('Core 操作回执未核实；保留待定状态');
    sessionStorage.removeItem(consoleOperationStorage); setPending(undefined); setResult(receipt);
  }
  async function consoleMutation(kind: 'apply' | 'rollback', input: Row) {
    if (!runtime.data.persistent_state) return api<Row>('/runtime/' + kind, 'POST', input);
    const operation: ConsoleOperation = { id: 'op_' + crypto.randomUUID().replaceAll('-', ''), kind, expected: input.expected_active_revision };
    // 只存操作元数据，不存配置、prompt 或凭据；刷新页面后继续查回执，不重新提交。
    sessionStorage.setItem(consoleOperationStorage, JSON.stringify(operation)); setPending(operation);
    try {
      const receipt = await api<Row>('/runtime/' + kind, 'POST', { ...input, operation_id: operation.id });
      finishConsoleOperation(receipt, operation); return receipt;
    } catch (error) {
      if (error instanceof APIError && error.data.schema === 'xrouter.operation.v1' && error.data.operation_id === operation.id) finishConsoleOperation(error.data, operation);
      throw error;
    }
  }
  async function resolveConsoleOperation(cancel: boolean) {
    if (!pending) return;
    const status = await api<Row>('/runtime/status');
    const receipt = await api<Row>('/runtime/operations/' + pending.id + (cancel ? '/cancel' : ''), cancel ? 'POST' : 'GET', cancel ? { expected_active_revision: status.revision_id } : undefined);
    finishConsoleOperation(receipt, pending); await runtime.reload();
  }

  async function perform(action: () => Promise<void>) {
    setBusy(true); setError(''); setResult(undefined);
    try { await action(); } catch (e) { setError(String(e)); } finally { setBusy(false); }
  }
  function replaceEditor(action: () => Promise<void>) {
    if (dirty) modal.confirm({ title: '放弃未保存的编辑？', onOk: () => perform(action) });
    else void perform(action);
  }
  async function loadCurrent() {
    const status = await api<Row>(consoleMode ? '/runtime/status' : '/runtime');
    const config = await api<Row>('/runtime/export');
    setText(JSON.stringify(config, null, 2)); setBase(status.revision_id); setDraft(undefined); setDirty(false);
    await runtime.reload();
  }
  async function loadDraft(id: string) {
    const value = await api<Row>('/drafts/' + encodeURIComponent(id));
    setText(JSON.stringify(value.manifest, null, 2)); setBase(value.base_revision);
    setDraft({ id: value.id, version: value.version }); setDirty(false);
  }
  async function saveDraft() {
    const saved = await api<Row>('/drafts', 'POST', { id: draft?.id, expected_version: draft?.version ?? 0, base_revision: base, manifest: JSON.parse(text) });
    // 重新读取已固定的服务定义，确保编辑器与将要发布的草稿一致。
    await loadDraft(saved.id); setRefresh(v => v + 1); setResult(saved);
  }
  async function publish() {
    let input: Row;
    if (consoleMode) {
      const manifest = JSON.parse(text); delete manifest.server; delete manifest.admin;
      input = { manifest, expected_active_revision: base };
    } else if (draft) {
      input = { draft_id: draft.id, draft_version: draft.version, expected_revision: base };
    } else {
      input = { manifest: JSON.parse(text), expected_revision: base };
    }
    const publication = await (consoleMode ? consoleMutation('apply', input) : api<Row>('/publish', 'POST', input));
    setResult(publication);
    if (consoleMode && publication.revision_id) { setBase(publication.revision_id); setDirty(false); }
    await runtime.reload(); setRefresh(v => v + 1);
  }

  return <Page title="配置、草稿与发布" description="草稿不等于生效配置；发布固定版本，冲突不会静默覆盖。">
    <PlanPreviewCard readOnly={readOnly} />
    <ErrorBox error={error || runtime.error || capabilities.error} />
    <Alert type="info" message={`当前模型服务可发布算法：${(capabilities.data.service_algorithms ?? []).join('、') || '尚未读取'}`} description="未实现的新版算法由 Core 拒绝发布为服务；旧独立路由不代表新版算法已完成。" />
    {readOnly && <Alert type="info" message="Platform 托管模式：Console 只读，修改由 Platform 发布。" />}
    {consoleMode && runtime.data.persistent_state === false && <Alert type="warning" message="未启用持久状态：运行修改在重启后不恢复，也没有持久操作回执。"/>}
    {consoleMode && pending && <Card title="上次操作结果待核实" className="section"><Typography.Paragraph>操作 {pending.kind} · {pending.id}</Typography.Paragraph>
      <Typography.Paragraph type="secondary">查询不到回执不代表没有执行。不会自动重新发布；查询终态，或显式取消尚未开始的操作以阻止迟到提交。该操作 ID 保存在当前浏览器标签页会话中。</Typography.Paragraph>
      <Space wrap><Button disabled={busy} onClick={() => perform(() => resolveConsoleOperation(false))}>查询操作回执</Button>
        <Button disabled={busy || readOnly} onClick={() => modal.confirm({ title: '核实并阻止尚未开始的操作？', content: '已结束则读取回执；未开始则在当前运行版本下写取消墓碑。不会回滚已生效配置。', onOk: () => perform(() => resolveConsoleOperation(true)) })}>核实并结束待定操作</Button></Space>
    </Card>}
    <Space wrap className="toolbar">
      <Tag>运行版本：{runtime.data.revision_id ?? '尚未读取'}</Tag>
      <Button disabled={busy} onClick={() => replaceEditor(loadCurrent)}>读取当前配置</Button>
      <Button onClick={runtime.reload}>刷新状态</Button>
      {!consoleMode && <DraftPicker refresh={refresh} onLoad={id => replaceEditor(() => loadDraft(id))} />}
      <Button danger disabled={readOnly || busy || Boolean(pending) || !runtime.data.previous_revision}
        onClick={() => modal.confirm({ title: '回滚到前一运行版本？', content: '不回滚账号、Key 或已发生用量。', onOk: () => perform(async () => {
          setResult(await (consoleMode ? consoleMutation('rollback', { expected_active_revision: runtime.data.revision_id }) : api<Row>('/rollback', 'POST', { expected_revision: runtime.data.revision_id })));
          await runtime.reload(); setRefresh(v => v + 1);
        }) })}>回滚</Button>
    </Space>
    {base && <Typography.Paragraph type="secondary">编辑基线：{base}{draft ? ` · 草稿版本 ${draft.version}` : ''}{dirty ? ' · 有未保存修改' : ''}</Typography.Paragraph>}
    {base && runtime.data.revision_id && base !== runtime.data.revision_id && <Alert type="warning" message="编辑基线与当前运行版本不同；请重新读取当前配置并合并修改，不要覆盖新版本。" />}
    <Input.TextArea aria-label="运行配置 JSON" value={text} onChange={e => { setText(e.target.value); setDirty(true); }} rows={22} className="config-editor" readOnly={readOnly || busy || Boolean(pending)} />
    <Space className="toolbar">
      <Button disabled={!text || busy} onClick={() => perform(async () => setResult(await api<Row>('/validate', 'POST', JSON.parse(text))))}>校验配置</Button>
      {!consoleMode && <Button disabled={!text || !base || busy} onClick={() => perform(saveDraft)}>保存草稿</Button>}
      <Button type="primary" disabled={readOnly || !text || !base || busy || Boolean(pending) || Boolean(draft && dirty)}
        onClick={() => modal.confirm({ title: '发布到 Core？', content: '新请求使用新版本；旧请求继续使用已固定视图。', onOk: () => perform(publish) })}>发布到 Core</Button>
    </Space>
    {result && <Card className="section"><JSONView value={result} /></Card>}
    {!consoleMode && <ReleaseHistory key={refresh} />}
  </Page>;
}

function PlanPreviewCard({ readOnly }: { readOnly: boolean }) {
  const [model, setModel] = useState('');
  const [body, setBody] = useState('{"messages":[{"role":"user","content":"hello"}]}');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [plan, setPlan] = useState<Row>();
  const [preview, setPreview] = useState<Row>();
  async function run(endpoint: 'plan' | 'preview') {
    setBusy(true); setError('');
    try {
      const payload = { model, body: JSON.parse(body) };
      const data = await api<Row>('/' + endpoint, 'POST', payload);
      if (endpoint === 'plan') { setPlan(data); } else { setPreview(data); }
    } catch (e) { setError(String(e)); } finally { setBusy(false); }
  }
  return <Card title="路由试算" className="section" extra={<Space wrap>
    <Input aria-label="试算 model ID" style={{ width: 220 }} placeholder="xrouter/auto" value={model} onChange={e => setModel(e.target.value)} />
    <Button disabled={!model || busy} onClick={() => run('plan')}>Plan（零调用）</Button>
    <Button disabled={!model || busy || readOnly} onClick={() => run('preview')}>Preview（可能产生 Judge 用量）</Button>
  </Space>}>
    <ErrorBox error={error} />
    <Typography.Paragraph type="secondary">plan 零上游调用；preview 只执行获准的 Judge probe，不调用最终答题模型。托管 Console 不允许 preview。</Typography.Paragraph>
    <Input.TextArea aria-label="试算请求 JSON" value={body} onChange={e => setBody(e.target.value)} rows={4} />
    {plan && <Card type="inner" title="Plan 结果" className="section"><JSONView value={plan} /></Card>}
    {preview && <Card type="inner" title="Preview 结果（含 Judge 轨迹）" className="section"><JSONView value={preview} /></Card>}
  </Card>;
}
