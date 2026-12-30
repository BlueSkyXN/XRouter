import { useState } from 'react';
import { Link } from 'react-router-dom';
import { App, Alert, Button, Card, Descriptions, Space, Table, Tag, Typography } from 'antd';
import { api, consoleMode } from './api';
import { ErrorBox, JSONView, Page, Row, useData } from './shared';

export function Upstreams() {
  const { modal } = App.useApp();
  const accounts = useData(consoleMode ? '/accounts' : '/upstreams/accounts');
  const targets = useData(consoleMode ? '/targets' : '/upstreams/targets');
  const health = useData(consoleMode ? '/health' : '/upstreams/health');
  const runtime = useData(consoleMode ? '/runtime/status' : '/runtime');
  const [error, setError] = useState(''); const [result, setResult] = useState<Row>(); const [busy, setBusy] = useState(false);
  const readOnly = consoleMode && (runtime.data.mode !== 'standalone' || !!runtime.error);
  async function action(path: string, body: Row) {
    if (readOnly || busy) return;
    setBusy(true); setError(''); setResult(undefined);
    try { setResult(await api<Row>(path, 'POST', body)); } catch (e) { setError(String(e)); }
    finally { setBusy(false); void health.reload(); }
  }
  return <Page title="上游资源与连接检查" description="只操作已发布资源；发现模型不自动写入配置，测试只调用选中的一个 Target。">
    <ErrorBox error={error || accounts.error || targets.error || runtime.error || health.error} />
    {readOnly && <Alert type="info" message="托管 Console 只读；网络探测由 Platform 管理员执行。" />}
    <Space className="toolbar"><Button onClick={() => { void accounts.reload(); void targets.reload(); void health.reload(); void runtime.reload(); }}>刷新资源</Button></Space>
    <Card title="账号与健康观测">
      <Table<Row> rowKey="id" dataSource={accounts.data.accounts ?? []} loading={accounts.loading || health.loading} scroll={{ x: 960 }} columns={[
        { title: '账号 ID', dataIndex: 'id' }, { title: '供应商', dataIndex: 'provider' }, { title: '地址', dataIndex: 'base_url', ellipsis: true },
        { title: '状态', dataIndex: 'enabled', render: value => <Tag>{value ? '启用' : '停用'}</Tag> },
        { title: '健康信号', render: (_, row) => {
          const data = health.data.accounts?.[row.id];
          if (health.error || !data) return '未知';
          if (!data.total_requests) return '尚无样本';
          return data.breaker_open ? '熔断中' : data.in_cooldown ? '冷却中' : data.is_healthy ? '当前可用信号' : '异常信号';
        } },
        { title: '成功 / 失败', render: (_, row) => {
          const data = health.data.accounts?.[row.id];
          return data?.total_requests ? (data.total_success ?? '—') + ' / ' + (data.total_failures ?? '—') : '—';
        } },
        { title: 'EWMA 延迟（ms）', render: (_, row) => {
          const data = health.data.accounts?.[row.id];
          return data?.total_requests ? data.latency_ewma_ms ?? '未知' : '—';
        } },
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
    {result && <Card title="本次结果">
      {Array.isArray(result.models) ? <>
        <Typography.Paragraph>{result.account_id} · 发现 {result.models.length} 个模型，请复制需要的 ID 后在配置中绑定部署。</Typography.Paragraph>
        <Table<Row> size="small" rowKey="id" dataSource={result.models.map((id: string) => ({ id }))} columns={[
          { title: '上游模型 ID', dataIndex: 'id', render: value => <Typography.Text copyable>{value}</Typography.Text> },
        ]}/>
      </> : <>
        <Alert type={result.ok ? 'success' : 'warning'} message={result.ok ? '连接测试通过' : '连接测试未通过'}/>
        <Descriptions size="small" bordered column={{ xs: 1, md: 2 }}>
          <Descriptions.Item label="部署">{result.target_id}</Descriptions.Item>
          <Descriptions.Item label="上游状态">{result.upstream_status || '未知'}</Descriptions.Item>
          <Descriptions.Item label="耗时（ms）">{result.duration_ms ?? '未知'}</Descriptions.Item>
          <Descriptions.Item label="Token">{result.usage ?? '未知'}</Descriptions.Item>
          <Descriptions.Item label="实际尝试">{result.upstream_attempted ? '已派发' : '未派发'}</Descriptions.Item>
          <Descriptions.Item label="请求 ID">{result.request_id && <Link to={(consoleMode ? '/calls' : '/') + '?request_id=' + encodeURIComponent(result.request_id)}>{result.request_id}</Link>}</Descriptions.Item>
        </Descriptions>
      </>}
      <details><summary>查看完整结果</summary><JSONView value={result}/></details>
    </Card>}
  </Page>;
}
