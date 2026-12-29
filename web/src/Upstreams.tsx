import { useState } from 'react';
import { App, Alert, Button, Card, Space, Table, Tag } from 'antd';
import { api, consoleMode } from './api';
import { ErrorBox, JSONView, Page, Row, useData } from './shared';

export function Upstreams() {
  const { modal } = App.useApp();
  const accounts = useData(consoleMode ? '/accounts' : '/upstreams/accounts');
  const targets = useData(consoleMode ? '/targets' : '/upstreams/targets');
  const runtime = useData(consoleMode ? '/runtime/status' : '/runtime');
  const [error, setError] = useState(''); const [result, setResult] = useState<Row>(); const [busy, setBusy] = useState(false);
  const readOnly = consoleMode && runtime.data.mode !== 'standalone';
  async function action(path: string, body: Row) {
    setBusy(true); setError('');
    try { setResult(await api<Row>(path, 'POST', body)); } catch (e) { setError(String(e)); } finally { setBusy(false); }
  }
  return <Page title="上游资源与连接检查" description="只操作已发布资源；发现模型不自动写入配置，测试只调用选中的一个 Target。">
    <ErrorBox error={error || accounts.error || targets.error || runtime.error} />
    {readOnly && <Alert type="info" message="托管 Console 只读；网络探测由 Platform 管理员执行。" />}
    <Space className="toolbar"><Button onClick={() => { void accounts.reload(); void targets.reload(); }}>刷新资源</Button></Space>
    <Card title="账号">
      <Table<Row> rowKey="id" dataSource={accounts.data.accounts ?? []} loading={accounts.loading} scroll={{ x: 680 }} columns={[
        { title: '账号 ID', dataIndex: 'id' }, { title: '供应商', dataIndex: 'provider' }, { title: '地址', dataIndex: 'base_url', ellipsis: true },
        { title: '状态', dataIndex: 'enabled', render: value => <Tag>{value ? '启用' : '停用'}</Tag> },
        { title: '操作', render: (_, row) => <Button disabled={readOnly || busy || !row.enabled} onClick={() => action(`/accounts/${encodeURIComponent(row.id)}/discover-models`, {})}>发现模型</Button> },
      ]} />
    </Card>
    <Card title="执行目标" className="section">
      <Table<Row> rowKey="id" dataSource={targets.data.targets ?? []} loading={targets.loading} scroll={{ x: 680 }} columns={[
        { title: 'Target ID', dataIndex: 'id' }, { title: '模型', dataIndex: 'model' }, { title: '账号', dataIndex: 'account' }, { title: '协议', dataIndex: 'protocol' },
        { title: '操作', render: (_, row) => <Button disabled={readOnly || busy} onClick={() => modal.confirm({
          title: '执行一次真实模型测试？', content: '会发送“Reply OK.”并产生用量或费用。不会自动重试、发现其他账号或发布配置。',
          onOk: () => action(`/targets/${encodeURIComponent(row.id)}/test`, { confirm: true, kind: row.protocol === 'responses' ? 'responses' : 'chat' }),
        })}>测试连接</Button> },
      ]} />
    </Card>
    {result && <Card title="本次结果"><JSONView value={result} /></Card>}
  </Page>;
}
