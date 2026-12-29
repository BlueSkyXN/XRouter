import { useState } from 'react';
import { Link, useSearchParams } from 'react-router-dom';
import { App, Alert, Button, Card, Empty, Form, Input, Modal, Select, Space, Switch, Table, Tag, Typography } from 'antd';
import { api } from './api';
import { effectiveServices, integer, options, stringList } from './resourceInput';
import { WholeNumber } from './Management';
import { ErrorBox, Page, Row, useData } from './shared';

function AppKeys({ app, onBusy }: { app: Row; onBusy: (busy: boolean) => void }) {
  const { modal } = App.useApp();
  const list = useData('/keys?app_id=' + encodeURIComponent(app.id));
  const grants = useData('/grants?app_id=' + encodeURIComponent(app.id));
  const services = useData('/services');
  const allowed = effectiveServices(services.data.data ?? [], grants.data.data ?? []);
  const [fresh, setFresh] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [editing, setEditing] = useState<Row>();
  const [form] = Form.useForm();
  const blocked = busy || list.loading || grants.loading || services.loading || !!(list.error || grants.error || services.error);
  async function perform(action: () => Promise<void>) {
    setError(''); setFresh(''); setBusy(true); onBusy(true);
    try { await action(); await list.reload(); }
    catch (e) { setError(String(e)); } finally { setBusy(false); onBusy(false); }
  }
  const patch = (id: string, body: Row) => perform(async () => { await api('/keys/' + encodeURIComponent(id), 'PATCH', body); setEditing(undefined); });
  return <>
    <ErrorBox error={(!editing && error) || list.error || grants.error || services.error}/>
    <Space wrap>
      <Button disabled={busy} onClick={() => { void list.reload(); void grants.reload(); void services.reload(); }}>刷新 Key 和授权</Button>
      <Link to={'/?app_id=' + encodeURIComponent(app.id)}>查看应用用量</Link>
    </Space>
    <Card className="section" title={app.name + ' · 可用服务'}>
      {!app.enabled && <Alert type="warning" message="应用已停用，新请求会被拒绝。"/>}
      {!blocked && (allowed.length ? <Space wrap>{allowed.map(s => <Tag key={s.id}>{s.name} · {s.id}</Tag>)}</Space> :
        <Alert type="info" message="应用当前没有可用服务。可先创建继承应用授权的 Key，管理员授权后才能调用。"/>)}
      <Form name="create-key" form={form} className="section" layout="vertical" disabled={blocked} initialValues={{ max_inflight: 10 }}
        onFinish={values => perform(async () => {
          if (values.services?.some((id: string) => !allowed.some(s => s.id === id))) throw new Error('授权已变化，请重新选择服务范围');
          const out = await api<Row>('/keys', 'POST', { ...values, max_inflight: integer(values.max_inflight, 1), app_id: app.id });
          setFresh(out.key); form.resetFields();
        })}>
        <div className="two-col">
          <Form.Item name="name" label="Key 名称" rules={[{ required: true, whitespace: true }]}><Input/></Form.Item>
          <WholeNumber name="max_inflight" label="Key 并发上限" min={1} required/>
        </div>
        <Form.Item name="services" label="进一步缩小服务范围">
          <Select mode="multiple" placeholder="留空继承应用授权" options={options(allowed)} disabled={blocked || !allowed.length}/>
        </Form.Item>
        <Button type="primary" htmlType="submit" loading={busy}>创建 Key</Button>
      </Form>
    </Card>
    {fresh && <Alert type="success" message="请立即复制完整 Key，关闭后无法找回" description={<Typography.Text code copyable>{fresh}</Typography.Text>}
      closable onClose={() => setFresh('')}/>}
    <Table<Row> rowKey="id" loading={list.loading} dataSource={list.data.data ?? []} scroll={{ x: 820 }} columns={[
      { title: '名称', dataIndex: 'name' }, { title: '前缀', dataIndex: 'prefix' }, { title: '并发上限', dataIndex: 'max_inflight' },
      { title: '指定范围', dataIndex: 'services', render: raw => {
        const ids = stringList(raw);
        return ids === undefined ? '范围未知' : ids.join('、') || '继承应用授权';
      } },
      { title: '操作', render: (_, row) => <Space wrap>
        <Switch checked={Boolean(row.enabled)} disabled={busy} aria-label={'启用 ' + row.name} onChange={enabled => patch(row.id, { enabled })}/>
        <Button disabled={busy} onClick={() => { setError(''); setEditing(row); }}>修改并发</Button>
        <Button danger disabled={busy} onClick={() => modal.confirm({ title: '永久回收 ' + row.name + '？',
          content: '新请求将无法认证，已开始的请求和历史用量不受影响。', okText: '回收', okButtonProps: { danger: true },
          onOk: () => perform(async () => { await api('/keys/' + encodeURIComponent(row.id), 'DELETE'); }),
        })}>回收</Button>
      </Space> },
    ]}/>
    {editing && <Modal title={'修改并发 · ' + editing.name} open footer={null} onCancel={() => setEditing(undefined)}>
      <ErrorBox error={error}/>
      <Form name="edit-key" layout="vertical" initialValues={{ max_inflight: editing.max_inflight }}
        onFinish={v => patch(editing.id, { max_inflight: integer(v.max_inflight, 1) })}>
        <WholeNumber name="max_inflight" label="Key 并发上限" min={1} required/>
        <Button htmlType="submit" type="primary" loading={busy}>保存并发</Button>
      </Form>
    </Modal>}
  </>;
}

export function Keys() {
  const apps = useData('/apps');
  const [params, setParams] = useSearchParams();
  const [busy, setBusy] = useState(false);
  const app = apps.data.data?.find((r: Row) => r.id === params.get('app_id'));
  return <Page title="应用 API Keys" description="Key 只能缩小应用权限。禁用可恢复，回收永久删除凭据并保留历史用量。">
    <ErrorBox error={apps.error}/>
    <Select className="app-select toolbar" aria-label="选择应用" showSearch optionFilterProp="label" placeholder="选择应用"
      value={app?.id} loading={apps.loading} disabled={busy} options={options(apps.data.data)} onChange={id => setParams({ app_id: id })}/>
    {app ? <AppKeys key={app.id} app={app} onBusy={setBusy}/> : <Empty description={params.has('app_id') && !apps.loading ? '应用不存在或没有访问权限' : '选择已分配的应用以管理 Key'}/>}
  </Page>;
}
