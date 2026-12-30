import { useState } from 'react';
import { Button, Card, Space, Table, Tabs, Typography } from 'antd';
import { Link } from 'react-router-dom';
import { ErrorBox, JSONView, Page, Row, useData } from './shared';

const resources: Record<string, { title: string; fields: string[] }> = {
  providers: { title: 'Provider', fields: ['kind', 'adapter'] },
  accounts: { title: 'Account', fields: ['provider', 'priority', 'weight', 'enabled'] },
  models: { title: 'Model', fields: ['family', 'context_window', 'max_output_tokens'] },
  targets: { title: 'Target', fields: ['model', 'account', 'upstream_model', 'protocol'] },
  pools: { title: 'Pool', fields: ['kind', 'models', 'targets'] },
  routes: { title: 'Route / 公开入口', fields: ['type', 'target', 'flow', 'algorithm', 'profile', 'multi_model'] },
  routing_profiles: { title: 'Routing Profile', fields: ['version', 'cost_scale', 'latency_ms', 'prior', 'currency'] },
  services: { title: '模型服务', fields: ['route', 'targets', 'max_calls', 'capability', 'publishable'] },
};

function ResourceTable({ kind }: { kind: string }) {
  const state = useData('/' + kind);
  const listKey = kind === 'routing_profiles' ? 'routing_profiles' : kind === 'services' ? 'services' : kind;
  const config = resources[kind];
  const rows = [...(state.data[listKey] ?? [])].sort((a, b) => String(a.id).localeCompare(String(b.id)));
  return <><ErrorBox error={state.error}/><Space className="toolbar"><Button onClick={state.reload}>刷新 {config.title}</Button></Space>
    <Table<Row> rowKey="id" loading={state.loading} dataSource={state.error ? [] : rows} scroll={{ x: 800 }} columns={[
      { title: 'ID', dataIndex: 'id', width: 240, render: value => <Typography.Text copyable>{value}</Typography.Text> },
      ...config.fields.map(field => ({ title: field, dataIndex: field, ellipsis: true, render: (value: unknown) => value == null || value === '' ? '—' : Array.isArray(value) ? value.join(', ') : String(value) })),
    ]} expandable={{ expandedRowRender: row => <JSONView value={row}/> }}/></>;
}

export function CoreResources() {
  const [kind, setKind] = useState('providers');
  return <Page title="生效资源目录" description="Provider → Account 与 Model → Target 的配置关系；Route 是公开策略入口。Routing Profile 提供 two_stage_v1 的权重与尺度；模型服务只列出已通过能力门禁的可发布契约。">
    <Space wrap className="toolbar"><Link to="/runtime">在完整配置中编辑并发布</Link><Link to="/upstreams">账号模型发现与显式连接测试</Link></Space>
    <Card><Tabs activeKey={kind} onChange={setKind} items={Object.entries(resources).map(([key, value]) => ({ key, label: value.title }))}/><ResourceTable key={kind} kind={kind}/></Card>
  </Page>;
}
