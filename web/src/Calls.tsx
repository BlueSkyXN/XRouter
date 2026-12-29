import { useState } from 'react';
import { Alert, Button, Card, Form, Input, Select, Space, Statistic, Table, Typography } from 'antd';
import { useSearchParams } from 'react-router-dom';
import { AttemptDetail, tokenLabel } from './AttemptDetail';
import { AttemptStatus, ErrorBox, Page, Row, useData } from './shared';

const { Paragraph, Text } = Typography;
const timeLabel = (value?: string) => value ? new Date(value).toLocaleString('zh-CN', { hour12: false }) : '不在保留范围';

export function Calls() {
  const [form] = Form.useForm();
  const [params] = useSearchParams();
  const request = params.get('request_id') || '';
  const [query, setQuery] = useState(request ? 'request_id=' + encodeURIComponent(request) : '');
  const [history, setHistory] = useState<string[]>([]);
  const cursor = history.at(-1);
  const state = useData('/calls?' + query + (cursor ? '&cursor=' + encodeURIComponent(cursor) : ''));
  const summary = state.data.summary;
  const retention = state.data.retention ?? {};
  function filter(values: Row) {
    const params = new URLSearchParams();
    for (const [key, value] of Object.entries(values)) if (value !== undefined && String(value).trim()) params.set(key, String(value).trim());
    setHistory([]); setQuery(params.toString());
  }
  function wholeRequest(id: string) {
    form.resetFields(); form.setFieldValue('request_id', id); filter({ request_id: id, limit: 50 });
  }
  return <Page title="调用检索与尝试详情" description="查看 Core 持久日志中仍保留的实际尝试与运行版本。只读检索不会确认消费、回收日志或重新调用模型。">
    <Card className="section"><Form form={form} layout="inline" className="toolbar" initialValues={{ limit: 50, request_id: request }} onFinish={filter}>
      <Form.Item name="request_id" label="请求 ID"><Input aria-label="请求 ID" allowClear/></Form.Item>
      <Form.Item name="app_id" label="应用 ID"><Input aria-label="应用 ID" allowClear/></Form.Item>
      <Form.Item name="service_id" label="服务 ID"><Input aria-label="服务 ID" allowClear/></Form.Item>
      <Form.Item name="target_id" label="Target ID"><Input aria-label="Target ID" allowClear/></Form.Item>
      <Form.Item name="runtime_revision" label="运行版本"><Input aria-label="运行版本" allowClear/></Form.Item>
      <Form.Item name="limit" label="每页"><Select aria-label="每页条数" options={[5, 20, 50, 100, 200].map(value => ({ value, label: `${value} 条` }))}/></Form.Item>
      <Button type="primary" htmlType="submit" loading={state.loading}>检索</Button>
      <Button onClick={() => { if (history.length) setHistory([]); else void state.reload(); }}>刷新首页</Button>
      <Button onClick={() => { form.resetFields(); form.setFieldValue('request_id', ''); filter({ limit: 50 }); }}>全部保留记录</Button>
    </Form></Card>
    <Alert type="info" showIcon message="展开尝试可查看计划标识、执行节点、供应商和用量。" description="只显示日志实际记录的字段。未保留的历史计划、提示词与回答无法从这里恢复。"/>
    <ErrorBox error={state.error}/>
    {!state.error && <>
      {retention.history_pruned && <Alert type="warning" showIcon message="部分历史日志已经回收，结果只覆盖查询时的保留范围。" description="没有匹配项不等于从未调用。托管使用时，更早的用量请在 Platform 查询；不要通过修改消费游标恢复已回收内容。"/>}
      <div className="stats section">
        <Card><Statistic title="范围内匹配尝试" value={summary?.attempts ?? '—'}/></Card>
        <Card><Statistic title="已知 Token（非完整总量）" value={summary?.known_tokens ?? '—'}/></Card>
        <Card><Statistic title="未知用量尝试" value={summary?.unknown_attempts ?? '—'}/></Card>
      </div>
      {summary && (summary.pending_attempts > 0 || summary.missing_starts > 0 || summary.estimated_tokens > 0) && <Paragraph type="secondary">进行中：{summary.pending_attempts} 次 · 开始事件已不在保留范围：{summary.missing_starts} 次 · 估算 Token：{summary.estimated_tokens}（不计入已知）</Paragraph>}
      <Paragraph type="secondary">查询时间：{state.data.as_of ? timeLabel(state.data.as_of) : '尚未读取'} · 已回收至序号 {retention.pruned_through ?? '—'} · 最新序号 {retention.last_sequence ?? '—'} · 已确认序号 {retention.acknowledged ?? '—'}</Paragraph>
      <Table<Row> rowKey={row => row.record.producer_id + ':' + row.record.attempt_id} loading={state.loading} dataSource={state.data.data ?? []} pagination={false} scroll={{ x: 1260 }}
        locale={{ emptyText: state.loading ? '正在读取尝试' : '当前保留范围内没有匹配尝试；不能据此证明从未调用' }}
        columns={[
          { title: '请求 ID', width: 220, ellipsis: true, render: (_, row) => <Text copyable>{row.record.request_id}</Text> },
          { title: 'Target / 账号', width: 180, ellipsis: true, render: (_, row) => <>{row.record.target_id}<br/><Text type="secondary">{row.record.account_id}</Text></> },
          { title: '实际运行版本', width: 165, render: (_, row) => <Text code>{row.record.runtime_revision || '未记录'}</Text> },
          { title: '尝试 / Responses 状态', width: 160, render: (_, row) => <AttemptStatus phase={row.record.phase} responseStatus={row.record.response_status}/> },
          { title: 'Token', width: 100, render: (_, row) => tokenLabel(row.record) },
          { title: '开始时间', width: 190, render: (_, row) => timeLabel(row.started_at) },
          { title: '操作', width: 160, render: (_, row) => <Button onClick={() => wholeRequest(row.record.request_id)}>同请求全部尝试</Button> },
        ]}
        expandable={{ expandedRowRender: row => <AttemptDetail record={row.record} startedAt={row.started_at} startRetained={row.start_retained}/> }}/>
      <Space className="section"><Button disabled={!history.length || state.loading} onClick={() => setHistory(history.slice(0, -1))}>上一页</Button><Text>第 {history.length + 1} 页 · 按首次保留序号倒序</Text><Button disabled={!state.data.next_cursor || state.loading} onClick={() => setHistory([...history, state.data.next_cursor])}>下一页</Button></Space>
    </>}
  </Page>;
}
