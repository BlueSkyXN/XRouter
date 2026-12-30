import { useState } from 'react';
import { App, Alert, Button, Card, Descriptions, Select, Space, Table, Tag, Typography } from 'antd';
import { Link } from 'react-router-dom';
import { api, APIError, consoleMode } from './api';
import { ErrorBox, JSONView, Page, Row, useData } from './shared';
import { ConfigEditor, DiffTable, Revision } from './ConfigEditor';
import { canSubmit, isObject, parseObject } from './manifest';

const stateLabels: Record<string, string> = {
  active: '已生效', superseded: '已被后续版本替代', publishing: '发布中', unconfirmed: '结果待核实', conflict: '版本冲突', failed: '失败', canceled: '已取消该次操作',
  resolved_unknown: '当前状态已核对，历史结果未知',
  unchanged: '配置未变化', committed: '操作已提交', applied: '已应用', rolled_back: '已回滚', rejected: 'Core 已拒绝', interrupted: '操作中断',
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
function ReleaseDetail({ row, active }: { row: Row; active?: Revision }) {
  let manifest: Row | undefined;
  try { if (row.operation === 'apply' && row.manifest) manifest = parseObject(row.manifest); }
  catch { /* 旧发布可能没有可解析的 manifest，保留操作回执和标识。 */ }
  return <>
    <Descriptions size="small" bordered column={{ xs: 1, md: 2 }}>
      <Descriptions.Item label="发布记录">{row.id}</Descriptions.Item>
      <Descriptions.Item label="操作 ID">{row.core_operation_id || '未记录'}</Descriptions.Item>
      <Descriptions.Item label="预期版本">{row.expected_revision || '未知'}</Descriptions.Item>
      <Descriptions.Item label="目标版本">{row.revision || '未知'}</Descriptions.Item>
      <Descriptions.Item label="草稿 ID">{row.draft_id || '未使用草稿'}</Descriptions.Item>
      <Descriptions.Item label="说明">{row.message || '—'}</Descriptions.Item>
    </Descriptions>
    {row.core_receipt && <details><summary>查看 Core 回执</summary><pre className="json">{row.core_receipt}</pre></details>}
    {active && manifest?.schema_version && <details><summary>比较本次发布内容与已读取的运行配置</summary>
      <DiffTable before={manifest} after={active.manifest} label={row.id + ' → ' + active.revision_id}/>
    </details>}
  </>;
}
function ReleaseHistory({ active }: { active?: Revision }) {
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
    ]} expandable={{ expandedRowRender: row => <ReleaseDetail row={row} active={active}/> }} />
    <Typography.Paragraph type="secondary">后台只查询操作回执，不自动重发。查不到回执不代表没有执行；可显式核实并结束本次操作后重新编辑发布。</Typography.Paragraph>
  </Card>;
}
function DraftPicker({ onLoad, refresh, busy }: { onLoad: (id: string) => void; refresh: number; busy: boolean }) {
  const drafts = useData('/drafts?refresh=' + refresh);
  return <><ErrorBox error={drafts.error}/><Select style={{ minWidth: 240 }} disabled={busy} aria-label="读取已保存草稿" placeholder="读取已保存草稿" allowClear value={undefined}
    loading={drafts.loading} onChange={id => { if (id) onLoad(id); }}
    options={(drafts.data.data ?? []).map((d: Row) => ({ value: d.id, label: `${d.id.slice(0, 16)} · v${d.version}` }))} /></>;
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
  const [active, setActive] = useState<Revision>();
  const [baseline, setBaseline] = useState<Row>();
  const [dirty, setDirty] = useState(false);
  const [refresh, setRefresh] = useState(0);
  const [pending, setPending] = useState<ConsoleOperation | undefined>(loadConsoleOperation);
  const readOnly = consoleMode && (runtime.data.mode !== 'standalone' || !!runtime.error);
  let config: Row | undefined;
  let parseError = '';
  if (text || baseline) {
    try { config = parseObject(text); } catch (e) { parseError = String(e); }
  }
  const issue = config ? canSubmit(config, baseline, !consoleMode) : '';
  const locked = readOnly || busy || !!pending;
  const conflict = !!base && !!runtime.data.revision_id && base !== runtime.data.revision_id;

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
    try { await action(); } catch (e) {
      setError(String(e));
      if (e instanceof APIError && e.status === 409) { await runtime.reload(); setRefresh(v => v + 1); }
    } finally { setBusy(false); }
  }
  function replaceEditor(action: () => Promise<void>) {
    if (dirty) modal.confirm({ title: '放弃未保存的编辑？', onOk: () => perform(action) });
    else void perform(action);
  }
  async function readActive() {
    const path = consoleMode ? '/runtime/status' : '/runtime';
    const status = await api<Row>(path);
    const manifest = await api<Row>('/runtime/export');
    const after = await api<Row>(path);
    if (!status.revision_id || status.revision_id !== after.revision_id) throw new Error('读取时运行版本发生变化，请重新读取');
    const snapshot = { revision_id: status.revision_id, manifest };
    setActive(snapshot);
    return snapshot;
  }
  async function loadCurrent() {
    const current = await readActive();
    setText(JSON.stringify(current.manifest, null, 2)); setBaseline(current.manifest);
    setBase(current.revision_id); setDraft(undefined); setDirty(false);
    await runtime.reload();
  }
  async function loadDraft(id: string, savedVersion?: number) {
    const value = await api<Row>('/drafts/' + encodeURIComponent(id));
    if (savedVersion !== undefined && value.version !== savedVersion) throw new Error('保存后草稿已被其他操作修改。请重新读取并核对版本。');
    if (!isObject(value.manifest)) throw new Error('草稿配置格式错误');
    setBaseline(value.manifest); setActive(undefined);
    setText(JSON.stringify(value.manifest, null, 2)); setBase(value.base_revision);
    setDraft({ id: value.id, version: value.version }); setDirty(false);
    try { await readActive(); } catch (e) { setError('已读取草稿，暂时无法比较运行版本。' + String(e)); }
    await runtime.reload();
  }
  async function saveDraft() {
    const saved = await api<Row>('/drafts', 'POST', { id: draft?.id, expected_version: draft?.version ?? 0, base_revision: base, manifest: config });
    // 重新读取已固定的服务定义，确保编辑器与将要发布的草稿一致。
    setDraft({ id: saved.id, version: saved.version }); setDirty(true);
    setRefresh(v => v + 1); setResult(saved);
    await loadDraft(saved.id, saved.version);
  }
  async function validate() {
    const saved = !consoleMode && !dirty && draft;
    setResult(saved
      ? await api<Row>('/drafts/' + encodeURIComponent(saved.id) + '/validate', 'POST', { draft_version: saved.version, expected_revision: base })
      : await api<Row>('/validate', 'POST', config));
  }
  async function publish() {
    let input: Row;
    if (consoleMode) {
      const { server, admin, ...manifest } = config!;
      input = { manifest, expected_active_revision: base };
    } else if (draft) {
      input = { draft_id: draft.id, draft_version: draft.version, expected_revision: base };
    } else {
      input = { manifest: config, expected_revision: base };
    }
    const publication = await (consoleMode ? consoleMutation('apply', input) : platformMutation('/publish', input));
    setResult(publication);
    if (consoleMode && publication.revision_id) { setBase(publication.revision_id); setDirty(false); }
    await runtime.reload(); setRefresh(v => v + 1);
    try { await readActive(); } catch (e) { setActive(undefined); setError('已收到发布结果，请重新读取生效配置。' + String(e)); }
  }

  async function platformMutation(path: '/publish' | '/rollback', input: Row) {
    try { return await api<Row>(path, 'POST', input); }
    catch (e) {
      if (e instanceof APIError && e.data.status && e.data.id) setResult(e.data);
      if (!(e instanceof APIError) || e.status >= 500 || e.status === 408) {
        await runtime.reload(); setRefresh(v => v + 1);
        throw new Error('未核实操作结果，请先检查发布记录与运行版本。' + String(e));
      }
      throw e;
    }
  }

  return <Page title="配置、草稿与发布" description="草稿不等于生效配置；发布固定版本，冲突不会静默覆盖。">
    <Typography.Paragraph><Link to="/plan">试算已生效的路由</Link> · <Link to="/secrets">查看凭据版本</Link></Typography.Paragraph>
    <ErrorBox error={error || runtime.error || capabilities.error} />
    <Alert type="info" message={`当前模型服务可发布算法：${(capabilities.data.service_algorithms ?? []).join('、') || '尚未读取'}`}
      description={consoleMode ? '编辑表单和高级 JSON 会更新同一份配置。请先校验，再检查版本差异。' : '草稿按保存时的服务和预算校验、发布。未保存的编辑按当前服务目录校验。要纳入目录变更，请重新保存草稿。'} />
    {consoleMode && runtime.data.mode === 'managed' && <Alert type="info" message="Platform 托管模式：Console 只读，修改由 Platform 发布。" />}
    {consoleMode && runtime.data.persistent_state === false && <Alert type="warning" message="未启用持久状态：运行修改在重启后不恢复，也没有持久操作回执。"/>}
    {consoleMode && pending && <Card title="上次操作结果待核实" className="section"><Typography.Paragraph>操作 {pending.kind} · {pending.id}</Typography.Paragraph>
      <Typography.Paragraph type="secondary">查询不到回执不代表没有执行。不会自动重新发布；查询终态，或显式取消尚未开始的操作以阻止迟到提交。该操作 ID 保存在当前浏览器标签页会话中。</Typography.Paragraph>
      <Space wrap><Button disabled={busy} onClick={() => perform(() => resolveConsoleOperation(false))}>查询操作回执</Button>
        <Button disabled={busy || readOnly} onClick={() => modal.confirm({ title: '核实并阻止尚未开始的操作？', content: '已结束则读取回执；未开始则在当前运行版本下写取消墓碑。不会回滚已生效配置。', onOk: () => perform(() => resolveConsoleOperation(true)) })}>核实并结束待定操作</Button></Space>
    </Card>}
    <Space wrap className="toolbar section">
      <Tag>运行版本：{runtime.data.revision_id ?? '尚未读取'}</Tag>
      <Button disabled={busy || !!pending} onClick={() => replaceEditor(loadCurrent)}>读取当前配置</Button>
      <Button onClick={runtime.reload}>刷新状态</Button>
      {!consoleMode && <DraftPicker busy={busy} refresh={refresh} onLoad={id => replaceEditor(() => loadDraft(id))} />}
      <Button danger disabled={readOnly || busy || Boolean(pending) || !runtime.data.previous_revision}
        onClick={() => modal.confirm({ title: '回滚到前一运行版本？', content: '不回滚账号、Key 或已发生用量。', onOk: () => perform(async () => {
          setResult(await (consoleMode ? consoleMutation('rollback', { expected_active_revision: runtime.data.revision_id }) : platformMutation('/rollback', { expected_revision: runtime.data.revision_id })));
          await runtime.reload(); setRefresh(v => v + 1);
          if (active) {
            try { await readActive(); }
            catch (e) { setActive(undefined); setError('已收到回滚结果，请重新读取配置。' + String(e)); }
          }
        }) })}>回滚</Button>
    </Space>
    {base && <Typography.Paragraph type="secondary">编辑基线：{base}{draft ? ` · 草稿版本 ${draft.version}` : ''}{dirty ? ' · 有未保存修改' : ''}</Typography.Paragraph>}
    {base && runtime.data.revision_id && base !== runtime.data.revision_id && <Alert type="warning" message="编辑基线与当前运行版本不同；请重新读取当前配置并合并修改，不要覆盖新版本。" />}
    <ConfigEditor text={text} config={config} active={active} error={parseError} locked={locked}
      previousID={active?.revision_id === runtime.data.revision_id ? runtime.data.previous_revision : undefined}
      onChange={value => { setText(value); setDirty(true); setResult(undefined); setError(''); }}/>
    {issue && <Alert type="warning" message={issue}/>}
    <Space wrap className="toolbar">
      <Button disabled={!config || busy || !!pending} onClick={() => perform(validate)}>校验配置</Button>
      {!consoleMode && <Button disabled={!config || !!issue || !base || busy} onClick={() => perform(saveDraft)}>保存草稿</Button>}
      <Button type="primary" disabled={locked || !config || !!issue || !base || conflict || result?.valid === false || Boolean(draft && dirty)}
        onClick={() => modal.confirm({ title: '发布到 Core？', content: '新请求使用新版本；旧请求继续使用已固定视图。', onOk: () => perform(publish) })}>发布到 Core</Button>
    </Space>
    {result && <Card className="section">
      <Alert type={result.valid === false ? 'error' : 'info'} showIcon
        message={result.valid === false ? '校验未通过' : result.valid === true ? '校验通过' : result.status ? (stateLabels[result.status] ?? result.status) : '已保存草稿'}
        description={result.error || result.error_code || result.message || result.revision_id || result.revision || result.revision_digest || result.id}/>
      {result.problems?.map((problem: string) => <Typography.Paragraph key={problem}>{problem}</Typography.Paragraph>)}
      <details><summary>查看完整回执</summary><JSONView value={result}/></details>
    </Card>}
    {!consoleMode && <ReleaseHistory key={refresh} active={active} />}
  </Page>;
}
