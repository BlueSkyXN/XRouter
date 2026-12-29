import { useRef, useState } from 'react';
import { App, Alert, Button, Card, Empty, Form, Input, InputNumber, Select, Space, Switch, Table, Typography } from 'antd';
import { api } from './api';
import { ErrorBox, Page, Row, useData } from './shared';

export function Keys() {
  const { modal } = App.useApp();
  const apps = useData('/apps'); const services = useData('/services');
  const [app, setApp] = useState(''); const [rows, setRows] = useState<Row[]>([]);
  const selected = useRef('');
  const [fresh, setFresh] = useState(''); const [error, setError] = useState(''); const [busy, setBusy] = useState(false);
  async function reload(id = app) {
    if (!id) return;
    try { const data = await api<Row>('/keys?app_id=' + encodeURIComponent(id)); if (selected.current === id) { setRows(data.data); setError(''); } }
    catch (e) { if (selected.current === id) setError(String(e)); }
  }
  async function mutate(id: string, method: string, body?: Row) {
    try { await api('/keys/' + encodeURIComponent(id), method, body); await reload(); }
    catch (e) { setError(String(e)); }
  }
  return <Page title="应用 API Keys" description="Key 只能缩小应用权限。禁用可恢复；回收永久删除凭据，不删除历史用量。">
    <ErrorBox error={error || apps.error || services.error} />
    <Select className="app-select" placeholder="选择应用" value={app || undefined} disabled={busy}
      options={(apps.data.data ?? []).map((a: Row) => ({ value: a.id, label: a.name }))}
      onChange={id => { selected.current = id; setApp(id); setFresh(''); setRows([]); void reload(id); }} />
    {app ? <>
      <Card className="section">
        <Form layout="vertical" initialValues={{ max_inflight: 10 }} onFinish={async values => {
          setBusy(true); try { const out = await api<Row>('/keys', 'POST', { ...values, app_id: app }); setFresh(out.key); await reload(); }
          catch (e) { setError(String(e)); } finally { setBusy(false); }
        }}>
          <div className="two-col">
            <Form.Item name="name" label="Key 名称" rules={[{ required: true }]}><Input /></Form.Item>
            <Form.Item name="max_inflight" label="Key 并发上限" rules={[{ required: true }]}><InputNumber min={1} /></Form.Item>
          </div>
          <Form.Item name="services" label="进一步缩小服务范围"><Select mode="multiple" placeholder="留空继承应用授权" options={(services.data.data ?? []).map((s: Row) => ({ value: s.id, label: s.name }))} /></Form.Item>
          <Button type="primary" htmlType="submit" loading={busy}>创建 Key</Button>
        </Form>
      </Card>
      {fresh && <Alert type="success" message="完整 Key 仅在这里显示" description={<Typography.Text code copyable>{fresh}</Typography.Text>} closable onClose={() => setFresh('')} />}
      <Table<Row> rowKey="id" dataSource={rows} scroll={{ x: 600 }} columns={[
        { title: '名称', dataIndex: 'name' }, { title: '前缀', dataIndex: 'prefix' }, { title: '并发上限', dataIndex: 'max_inflight' },
        { title: '操作', render: (_, row) => <Space>
          <Switch checked={Boolean(row.enabled)} aria-label={`启用 ${row.name}`} onChange={enabled => mutate(row.id, 'PATCH', { enabled })} />
          <Button danger onClick={() => modal.confirm({ title: '永久回收这个 Key？', content: '新请求将无法认证，已开始的请求和历史用量不受影响。', okText: '回收', okButtonProps: { danger: true }, onOk: () => mutate(row.id, 'DELETE') })}>回收</Button>
        </Space> },
      ]} />
    </> : <Empty description="选择已分配的应用以管理 Key" />}
  </Page>;
}
