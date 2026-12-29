import { Alert, Button, Card, Descriptions, Space, Statistic, Table, Tag, Typography } from 'antd';
import { Link } from 'react-router-dom';
import { ErrorBox, JSONView, Page, Row, useData } from './shared';

export function ConsoleOverview() {
  const runtime = useData('/runtime/status');
  const health = useData('/health');
  const scheduler = useData('/scheduler/stats');
  const journal = runtime.data.journal;
  const accounts = Object.values(health.data.accounts ?? {}) as Row[];
  return <Page title="Core 运行概览" description="生效配置、当前调度计数和可恢复日志状态。这里的健康观测不是实际模型质量或可用性保证。">
    <Space wrap className="toolbar"><Button onClick={() => { void runtime.reload(); void health.reload(); void scheduler.reload(); }}>刷新状态</Button>
      <Tag color={runtime.data.mode === 'managed' ? 'blue' : undefined}>{runtime.data.mode === 'managed' ? 'Platform 托管 · Console 只读' : runtime.data.mode === 'standalone' ? '独立模式' : '尚未读取运行模式'}</Tag>
      <Link to="/calls">查询实际调用</Link><Link to="/runtime">配置与发布</Link></Space>
    <ErrorBox error={runtime.error || health.error || scheduler.error}/>
    <Card title="生效运行版本"><Descriptions bordered column={1} items={[
      { key: 'revision', label: '当前版本', children: <Typography.Text code copyable>{runtime.data.revision_id ?? '尚未读取'}</Typography.Text> },
      { key: 'previous', label: '可回滚前驱', children: runtime.data.previous_revision || '没有前驱' },
      { key: 'compiled', label: '编译时间', children: runtime.data.compiled_at || '尚未读取' },
      { key: 'persistence', label: '运行状态持久化', children: runtime.data.persistent_state === undefined ? '尚未读取' : runtime.data.persistent_state ? '已启用' : '未启用；重启不恢复运行修改' },
      { key: 'resources', label: '生效资源数', children: ['providers', 'accounts', 'models', 'targets', 'pools', 'routes'].map(key => <Tag key={key}>{key}: {runtime.data[key] ?? '—'}</Tag>) },
    ]}/></Card>
    <div className="stats section"><Card><Statistic title="实际上游进行中" value={scheduler.error ? '—' : scheduler.data.global_inflight ?? '—'}/></Card><Card><Statistic title="本次进程累计获取租约" value={scheduler.error ? '—' : scheduler.data.acquired ?? '—'}/></Card><Card><Statistic title="日志待终结尝试" value={journal?.pending ?? '—'}/></Card></div>
    <Card title="持久调用日志">
      {journal ? <><Typography.Paragraph>已用 {(journal.bytes / 1048576).toFixed(2)} / {(journal.max_bytes / 1048576).toFixed(2)} MiB · 最新序号 {journal.last_sequence} · 已确认序号 {journal.acknowledged}</Typography.Paragraph>
        <Typography.Paragraph type="secondary">日志无法再预留终态空间时会拒绝新派发。Console 查询不会 ACK；独立模式需由受信消费者归集后确认。完整备份及保留期运维工具仍在后续计划中。</Typography.Paragraph>
        {journal.error && <Alert type="error" message={journal.error}/>}</> : <Alert type="warning" message="尚未读取或未启用持久日志" description="启动时配置 journal.enabled 与 server.state_dir 后，才能检索可恢复的实际尝试；不能把无日志当作零调用。"/>}
    </Card>
    <Card className="section" title="账号观测">
      <Table<Row> rowKey="account_id" dataSource={accounts} loading={health.loading} scroll={{ x: 700 }} columns={[
        { title: '账号', dataIndex: 'account_id' }, { title: '已观测请求', dataIndex: 'total_requests' },
        { title: '健康信号', render: (_, row) => !row.total_requests ? '尚无样本' : row.breaker_open ? '熔断中' : row.in_cooldown ? '冷却中' : row.is_healthy ? '当前可用信号' : '异常信号' },
        { title: '成功 / 失败', render: (_, row) => `${row.total_success} / ${row.total_failures}` },
        { title: 'EWMA 延迟 (ms)', dataIndex: 'latency_ewma_ms', render: (v, row) => row.total_requests ? Math.round(v) : '未观测' },
      ]} expandable={{ expandedRowRender: row => <JSONView value={row}/> }}/>
    </Card>
  </Page>;
}
