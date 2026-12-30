import { useState } from 'react';
import { Link } from 'react-router-dom';
import { Alert, AutoComplete, Button, Descriptions, Form, Input, Modal, Select, Space, Switch, Table, Tag, Typography } from 'antd';
import { api } from './api';
import { budgets, integer, options, resourceInput, stringList } from './resourceInput';
import { ErrorBox, Identity, Page, Row, useData } from './shared';

const labels: Record<string, string> = { teams: '团队', projects: '项目', apps: '应用', users: '用户', services: '模型服务' };
const roles: Record<string, string> = { admin: '平台管理员', team_admin: '团队管理员', member: '普通成员' };
const limits: Record<string, number> = { teams: 100, projects: 50, apps: 10 };

export function WholeNumber({ name, label, min = 0, max, required = false }: {
  name: string; label: string; min?: number; max?: number; required?: boolean;
}) {
  return <Form.Item name={name} label={label} rules={[{ required }, { validator: async (_, value) => {
    if (value !== '' && value != null) integer(value, min, max);
  } }]}><Input inputMode="numeric" allowClear/></Form.Item>;
}

function ResourceDialog({ kind, user, existing, close, reload }: {
  kind: string; user: Identity; existing?: Row; close: () => void; reload: () => Promise<void>;
}) {
  const [form] = Form.useForm();
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const teams = useData(kind === 'projects' && !existing ? '/teams' : null);
  const projects = useData(kind === 'apps' ? '/projects' : null);
  const project = Form.useWatch('project_id', form) || existing?.project_id;
  const team = projects.data.data?.find((p: Row) => p.id === project)?.team_id;
  const members = useData(team ? '/memberships?team_id=' + encodeURIComponent(team) : null);
  const service = kind === 'services';
  const routes = useData(service && !existing ? '/capabilities' : null);
  const targets = useData(service && !existing ? '/upstreams/targets' : null);
  const currentRoute = Form.useWatch('route_id', form);
  const currentMax = Form.useWatch('max_calls', form);
  const maxCalls = Number(currentMax ?? existing?.max_calls ?? 32);
  const route = routes.data.routes?.find((r: Row) => r.route_id === currentRoute);
  const owners = (members.data.data ?? []).filter((r: Row) => r.enabled && r.user_id !== user.id).map((r: Row) => ({ id: r.user_id, username: r.username }));

  async function submit(values: Row) {
    setBusy(true); setError('');
    try {
      const body = resourceInput(values, existing);
      if (Object.keys(body).length === 0) { close(); return; }
      await api('/' + kind + (existing ? '/' + encodeURIComponent(existing.id) : ''), existing ? 'PATCH' : 'POST', body);
      close(); await reload();
    } catch (e) { setError(String(e)); } finally { setBusy(false); }
  }
  return <Modal open width={660} title={(existing ? '编辑' : '新增') + labels[kind]} okText="保存" onOk={() => form.submit()}
    confirmLoading={busy} onCancel={close} closable={!busy} maskClosable={!busy} keyboard={!busy} cancelButtonProps={{ disabled: busy }}>
    <ErrorBox error={error || teams.error || projects.error || members.error || routes.error || targets.error}/>
    {existing && <Typography.Paragraph type="secondary">ID · {existing.id}</Typography.Paragraph>}
    <Form form={form} layout="vertical" disabled={busy} initialValues={existing ?? { role: 'member', max_inflight: limits[kind], max_calls: 32 }} onFinish={submit}>
      {kind === 'users' ? <>
        {!existing && <>
          <Form.Item name="username" label="用户名" rules={[{ required: true, whitespace: true }]}><Input autoComplete="off"/></Form.Item>
          <Form.Item name="password" label="初始密码（至少 12 字符）" rules={[{ required: true, min: 12 }]}><Input.Password autoComplete="new-password"/></Form.Item>
        </>}
        <Form.Item name="role" label="角色" rules={[{ required: true }]}><Select options={Object.entries(roles).map(([value, label]) => ({ value, label }))}/></Form.Item>
      </> : <Form.Item name="name" label="名称" rules={[{ required: true, whitespace: true }]}><Input/></Form.Item>}
      {kind === 'projects' && !existing && <Form.Item name="team_id" label="所属团队" rules={[{ required: true }]}>
        <Select showSearch optionFilterProp="label" loading={teams.loading} options={options(teams.data.data)}/>
      </Form.Item>}
      {kind === 'apps' && <>
        {!existing && <Form.Item name="project_id" label="所属项目" rules={[{ required: true }]}>
          <Select showSearch optionFilterProp="label" loading={projects.loading} options={options(projects.data.data)}
            onChange={() => form.setFieldValue('owner_id', undefined)}/>
        </Form.Item>}
        <Form.Item name="owner_id" label="应用负责人" rules={[{ required: !!existing }]}>
          <Select showSearch optionFilterProp="label" disabled={!team || busy} loading={members.loading} placeholder="留空由自己负责"
            options={options([user, ...owners])}/>
        </Form.Item>
      </>}
      {Object.hasOwn(limits, kind) && <>
        <div className="two-col">
          <WholeNumber name="quota" label="月度软 Token 配额"/>
          <WholeNumber name="max_inflight" label="并发上限" required min={1}/>
        </div>
        <Typography.Paragraph type="secondary">配额留空时本层不附加限制，填 0 时禁止消耗。团队、项目与应用的限制同时生效。</Typography.Paragraph>
      </>}
      {service && <>
        {!existing && <>
          <Form.Item name="id" label="公开服务 ID" rules={[{ required: true }, { pattern: /^[a-zA-Z0-9][a-zA-Z0-9_./:-]{0,127}$/, message: '请输入有效的公开服务 ID' }]}>
            <Input/>
          </Form.Item>
          <Form.Item name="route_id" label="绑定 Core Route ID" rules={[{ required: true, whitespace: true }]}>
            <AutoComplete options={(routes.data.routes ?? []).filter((r: Row) => r.publishable).map((r: Row) => ({ value: r.route_id }))} placeholder="选择可发布路由，或输入新配置中的路由 ID"/>
          </Form.Item>
          {route && !route.publishable && <Alert type="warning" message="当前运行路由不可发布，请先在配置中处理" description={route.reason}/>}
          <Form.Item name="targets" label="允许的 Target" rules={[{ required: true, type: 'array', min: 1 }]}>
            <Select mode="tags" options={(targets.data.targets ?? []).map((r: Row) => ({ value: r.id }))} placeholder="选择部署或输入新 ID，按回车添加"/>
          </Form.Item>
        </>}
        <Typography.Paragraph>单请求预算随服务配置发布。调用上限必填，其他项留空或填 0 沿用 Core 默认值，成本上限为 0 时不设金额限制。</Typography.Paragraph>
        <div className="editor-grid">{Object.entries(budgets).map(([name, label]) =>
          <WholeNumber key={name} name={name} label={label} required={name === 'max_calls'} min={name === 'max_calls' ? 1 : 0}
            max={name === 'max_calls' ? 1024 : name === 'deadline_ms' ? 600000 : name === 'max_intermediate_bytes' ? 1073741824 :
              ['max_parallel', 'max_probe_calls', 'max_background_calls'].includes(name) && Number.isSafeInteger(maxCalls) ? maxCalls : undefined}/>
        )}</div>
      </>}
    </Form>
  </Modal>;
}

export function Resources({ kind, user }: { kind: string; user: Identity }) {
  const state = useData('/' + kind);
  const [editing, setEditing] = useState<Row | null>();
  const [busy, setBusy] = useState('');
  const [error, setError] = useState('');
  const admin = user.role === 'admin';
  const manage = admin || (user.role === 'team_admin' && (kind === 'projects' || kind === 'apps'));
  const canEdit = (row: Row) => manage && (kind !== 'users' || row.id !== user.id);
  const service = kind === 'services';
  const subject = kind === 'users' ? '用户名' : '名称';
  const usageField: Record<string, string> = { teams: 'team_id', projects: 'project_id', apps: 'app_id', services: 'service_id' };
  async function toggle(id: string, enabled: boolean) {
    setBusy(id); setError('');
    try { await api('/' + kind + '/' + encodeURIComponent(id), 'PATCH', { enabled }); await state.reload(); }
    catch (e) { setError(String(e)); } finally { setBusy(''); }
  }
  const description = service ? (admin ? '创建服务后，先授权团队和应用，再到配置与发布核对服务和预算。停用会阻止新请求。' : '此处列出团队获准的服务。创建 Key 时只能选择该应用当前可用的服务。')
    : '停用后拒绝新请求，已经开始的调用仍可继续。';
  return <Page title={labels[kind]} description={description}>
    <Space wrap className="toolbar"><Button onClick={state.reload}>刷新</Button>
      {manage && <Button type="primary" onClick={() => setEditing(null)}>新增{labels[kind]}</Button>}
      {service && admin && <><Link to="/grants">成员与授权</Link><Link to="/runtime">配置与发布</Link></>}
    </Space>
    <ErrorBox error={error || state.error}/>
    <Table<Row> loading={state.loading} rowKey="id" dataSource={state.data.data ?? []} scroll={{ x: 880 }} columns={[
      { title: subject + ' / ID', render: (_, row) => <>{row.username ?? row.name}<br/><Typography.Text type="secondary" copyable>{row.id}</Typography.Text></> },
      ...(kind === 'users' ? [{ title: '角色', dataIndex: 'role', render: (v: string) => roles[v] ?? v }] : []),
      ...(kind === 'projects' ? [{ title: '团队', dataIndex: 'team_id' }] : []),
      ...(kind === 'apps' ? [{ title: '项目', dataIndex: 'project_id' }, { title: '负责人', dataIndex: 'owner_id' }] : []),
      ...(service && admin ? [{ title: '绑定 Route', dataIndex: 'route_id' }, { title: '调用上限', dataIndex: 'max_calls' }] : []),
      ...(Object.hasOwn(limits, kind) ? [
        { title: '月度软 Token 配额', dataIndex: 'quota', render: (v: number | null) => v === null ? '本层不限制' : v === 0 ? '禁止消耗（0）' : v ?? '未知' },
        { title: '并发上限', dataIndex: 'max_inflight' },
      ] : []),
      { title: '状态', render: (_, row) => canEdit(row)
        ? <Switch aria-label={'启用 ' + (row.username || row.name)} checked={!!row.enabled} disabled={!!busy} loading={busy === row.id} onChange={enabled => toggle(row.id, enabled)}/>
        : <Tag>{row.enabled ? '启用' : '停用'}</Tag> },
      { title: '操作', render: (_, row) => <Space wrap>
        {canEdit(row) && <Button size="small" onClick={() => setEditing(row)}>编辑</Button>}
        {kind === 'apps' && <Link to={'/keys?app_id=' + encodeURIComponent(row.id)}>管理 Key</Link>}
        {usageField[kind] && <Link to={'/?' + usageField[kind] + '=' + encodeURIComponent(row.id)}>查看用量</Link>}
      </Space> },
    ]} expandable={service && admin ? { expandedRowRender: row => <Descriptions column={{ xs: 1, md: 2 }} size="small" bordered>
      <Descriptions.Item label="授权部署" span={2}>{stringList(row.targets)?.join('、') ?? '范围未知'}</Descriptions.Item>
      {Object.entries(budgets).map(([key, title]) => <Descriptions.Item key={key} label={title}>
        {row[key] === 0 ? key === 'max_request_cost_milli' ? '未设置' : '沿用默认值' : row[key] ?? '未知'}
      </Descriptions.Item>)}
    </Descriptions> } : undefined}/>
    {editing !== undefined && <ResourceDialog kind={kind} user={user} existing={editing ?? undefined} close={() => setEditing(undefined)} reload={state.reload}/>}
  </Page>;
}
