import { useState } from 'react';
import { Alert, Button, Form, Input, Space, Table, Tag } from 'antd';
import { ErrorBox, JSONView, Page, Row, useData } from './shared';

const outcomes: Record<string, string> = {
  legacy: '旧记录，结果未分型', committed: '本地事务已提交', intent: '已记录操作意图',
  completed: 'Core 已响应', rejected: 'Core 拒绝', unconfirmed: '结果待核实',
  active: '已生效', conflict: '版本冲突', failed: '失败', superseded: '已被后续版本替代',
  canceled: '已取消', resolved_unknown: '历史结果未知，当前状态已核对',
};

export function Audit() {
  const [filters, setFilters] = useState({ action: '', object_id: '', user_id: '', operation_id: '' });
  const [before, setBefore] = useState<number>();
  const query = new URLSearchParams({ limit: '50', ...filters });
  if (before) query.set('before', String(before));
  const log = useData('/audit?' + query.toString());
  return <Page title="操作审计" description="记录身份、操作对象、结果和受控元数据；不保存密码、API Key、模型请求或 Core 原始响应。">
    <ErrorBox error={log.error} />
    <Alert type="info" message="结果待核实不等于操作失败" description="Core 操作先保存意图再发送一次。超时、进程退出或结果审计失败时保留未知，不自动重发。旧记录没有结果分型，不能补猜为成功。" />
    <Form className="section" layout="vertical" onFinish={values => { setBefore(undefined); setFilters({ action: values.action ?? '', object_id: values.object_id ?? '', user_id: values.user_id ?? '', operation_id: values.operation_id ?? '' }); }}>
      <div className="two-col">
        <Form.Item name="action" label="操作类型"><Input placeholder="例如 create_key" allowClear /></Form.Item>
        <Form.Item name="object_id" label="对象 ID"><Input allowClear /></Form.Item>
        <Form.Item name="user_id" label="操作者 ID"><Input allowClear /></Form.Item>
        <Form.Item name="operation_id" label="关联操作 ID"><Input allowClear /></Form.Item>
      </div>
      <Space><Button type="primary" htmlType="submit">筛选</Button><Button onClick={log.reload}>刷新当前页</Button></Space>
    </Form>
    <Table<Row> rowKey="id" loading={log.loading} dataSource={log.data.data ?? []} pagination={false} scroll={{ x: 1000 }} columns={[
      { title: '序号', dataIndex: 'id', width: 80 },
      { title: '时间', dataIndex: 'created_at', render: value => new Date(value).toLocaleString('zh-CN', { hour12: false }) },
      { title: '操作者', dataIndex: 'user_id', ellipsis: true },
      { title: '操作', dataIndex: 'action' },
      { title: '对象', dataIndex: 'object_id', ellipsis: true },
      { title: '记录结果', dataIndex: 'outcome', render: value => <Tag color={value === 'unconfirmed' ? 'orange' : undefined}>{outcomes[value] ?? value}</Tag> },
      { title: 'Core 操作最新状态', dataIndex: 'operation_status', render: value => value ? outcomes[value] ?? value : '—' },
    ]} expandable={{ expandedRowRender: row => <JSONView value={{ operation_id: row.operation_id, details: JSON.parse(row.details || '{}') }} /> }} />
    <Space className="section">
      <Button disabled={!before || log.loading} onClick={() => setBefore(undefined)}>返回最新</Button>
      <Button disabled={!log.data.next_cursor || log.loading} onClick={() => setBefore(log.data.next_cursor)}>下一页</Button>
    </Space>
  </Page>;
}
