import { useEffect, useRef, useState } from 'react';
import { Alert, Button, Card, Form, Input, Select, Space, Statistic, Table, Typography } from 'antd';
import { useSearchParams } from 'react-router-dom';
import { AttemptStatus, ErrorBox, Page, Row, useData } from './shared';
import { AttemptDetail, attemptRecord, tokenLabel } from './AttemptDetail';

const { Text, Paragraph } = Typography;
const timeLabel = (value?: string) => value ? new Date(value).toLocaleString('zh-CN', { hour12: false }) : '尚无记录';
export function Usage() {
  const [form] = Form.useForm();
  const initialized = useRef(false);
  const [timezone, setTimezone] = useState('');
  const [params] = useSearchParams();
  const fields = ['team_id', 'project_id', 'app_id', 'service_id', 'request_id'];
  const initial = Object.fromEntries(fields.filter(field => params.get(field)).map(field => [field, params.get(field)!]));
  const [query, setQuery] = useState(() => new URLSearchParams(initial).toString());
  const [cursors, setCursors] = useState<number[]>([]);
  const before = cursors.at(-1);
  const state = useData('/usage?' + query + (before ? '&before=' + before : ''));
  const summary = state.data.summary?.[0];
  const progress = state.data.ingestion ?? {};
  const available = summary && !state.error;
  useEffect(() => {
    if (!state.error && state.data.timezone) setTimezone(state.data.timezone);
    if (!initialized.current && !state.error && state.data.from_month && state.data.to_month) {
      if (!form.isFieldsTouched(['from_month', 'to_month'])) form.setFieldsValue({ from_month: state.data.from_month, to_month: state.data.to_month });
      initialized.current = true;
    }
  }, [form, state.data.from_month, state.data.to_month, state.data.timezone, state.error]);
  return <Page title="调用与消耗" description={`按每次实际尝试开始的自然月统计（组织时区：${timezone || (state.error ? '读取失败' : '正在读取')}）。软配额只计算已归集的已知 Token，不是严格 Token 或金额封顶。`}>
    <Card className="section">
      <Form form={form} layout="inline" className="toolbar" initialValues={{ ...initial, limit: 50 }} onFinish={values => {
        const params = new URLSearchParams();
        for (const [key, value] of Object.entries(values)) if (value !== undefined && String(value).trim()) params.set(key, String(value).trim());
        setCursors([]); setQuery(params.toString());
      }}>
        <Form.Item name="from_month" label="开始月份" rules={[{ required: true }]}><Input type="month" aria-label="开始月份"/></Form.Item>
        <Form.Item name="to_month" label="结束月份" rules={[{ required: true }]}><Input type="month" aria-label="结束月份"/></Form.Item>
        <Form.Item name="team_id" label="团队 ID"><Input allowClear aria-label="团队 ID"/></Form.Item>
        <Form.Item name="project_id" label="项目 ID"><Input allowClear aria-label="项目 ID"/></Form.Item>
        <Form.Item name="app_id" label="应用 ID"><Input allowClear aria-label="应用 ID"/></Form.Item>
        <Form.Item name="service_id" label="服务 ID"><Input allowClear aria-label="服务 ID"/></Form.Item>
        <Form.Item name="request_id" label="请求 ID"><Input allowClear aria-label="请求 ID"/></Form.Item>
        <Form.Item name="limit" label="每页"><Select aria-label="每页条数" options={[5, 20, 50, 100, 200].map(value => ({ value, label: `${value} 条` }))}/></Form.Item>
        <Button type="primary" htmlType="submit" loading={state.loading}>查询</Button>
        <Button onClick={() => { if (cursors.length) setCursors([]); else void state.reload(); }}>刷新首页</Button>
        <Button onClick={() => { form.setFieldsValue(Object.fromEntries(fields.map(field => [field, '']))); form.submit(); }}>清除 ID 筛选</Button>
      </Form>
      <Text type="secondary">月份范围包含首尾，最多 12 个月；ID 精确匹配。汇总覆盖整个筛选范围，不只统计当前页。</Text>
    </Card>
    <ErrorBox error={state.error}/>
    {!state.error && <>
      <div className="stats usage-stats">
        <Card><Statistic title="实际尝试" value={available ? summary.attempts : '—'}/></Card>
        <Card><Statistic title="已知 Token" value={available ? summary.known_tokens : '—'}/></Card>
        <Card><Statistic title="估算 Token（不计入软配额）" value={available ? summary.estimated_tokens : '—'}/></Card>
        <Card><Statistic title="未知用量尝试（含进行中）" value={available ? summary.unknown_attempts : '—'}/></Card>
      </div>
      {(state.data.collector_error || !state.data.last_sync) && <Alert type="warning" showIcon message={state.data.collector_error || '尚未完成本次启动后的归集确认'} description="未收到的用量不是零。历史已入库数据仍可查询；归集恢复后会补拉，不会重新调用模型。"/>}
      {!!state.data.archived_periods?.length && <Alert type="info" showIcon message={'汇总包含已归档月份 ' + state.data.archived_periods.join('、')} description="已归档的尝试只保留汇总，无法展开或按请求 ID 检索。"/>}
      {new URLSearchParams(query).has('request_id') && <Alert type="info" message="按请求 ID 只查询所选月份中仍保留的明细。跨月请求请相应扩大月份范围。"/>}
      {available && (summary.unknown_attempts > 0 || summary.estimated_attempts > 0) && <Alert type="info" showIcon message={`用量不完整：${summary.unknown_attempts} 次未知，${summary.estimated_attempts} 次估算；其中 ${summary.pending_attempts} 次仍在进行。`} description="已知 Token 只是可确认部分，不能当作供应商账单或所有尝试的完整总量。"/>}
      <Paragraph className="section" type="secondary">统计读取时间：{timeLabel(state.data.as_of)} · 最近成功补拉/确认：{timeLabel(state.data.last_sync)}</Paragraph>
      {progress.cursors?.map((cursor: Row) => <Paragraph key={cursor.producer_id} type="secondary">
        已入库序号 {cursor.committed_sequence} / 最近观测序号 {cursor.producer_id === progress.observed_producer ? progress.observed_sequence ?? '未知' : '未知'}
        {' · '}最后入库事件时间：{timeLabel(cursor.last_event_at)}
        {cursor.producer_id === progress.observed_producer && typeof progress.backlog_lower_bound === 'number' && ` · 快照积压下界：${progress.backlog_lower_bound} 条`}
      </Paragraph>)}
      <Table<Row> rowKey="id" loading={state.loading} dataSource={state.data.data ?? []} pagination={false} scroll={{ x: 1260 }}
        locale={{ emptyText: state.loading ? '正在读取调用记录' : '当前月份和权限范围内没有匹配的调用' }}
        columns={[
          { title: '请求 ID', dataIndex: 'request_id', width: 220, ellipsis: true, render: v => <Text copyable>{v}</Text> },
          { title: '应用', dataIndex: 'app_id', width: 170, ellipsis: true, render: v => v || '独立 / 管理测试' },
          { title: '模型服务', dataIndex: 'service_id', width: 170, ellipsis: true, render: v => v || '—' },
          { title: '尝试 / Responses 状态', width: 160, render: (_, row) => <AttemptStatus phase={row.phase} responseStatus={attemptRecord(row.record).response_status}/> },
          { title: 'Token', width: 120, render: (_, row) => tokenLabel(row) },
          { title: '实际运行版本', width: 165, render: (_, row) => attemptRecord(row.record).runtime_revision ?? '未记录' },
          { title: '归属月份', dataIndex: 'period', width: 100 },
          { title: '最近事件时间', dataIndex: 'timestamp', width: 190, render: timeLabel },
          { title: '追踪', width: 150, render: (_, row) => <Button onClick={() => {
            form.setFieldsValue({ from_month: state.data.from_month, to_month: state.data.to_month,
              app_id: '', service_id: '', team_id: '', project_id: '', request_id: row.request_id });
            form.submit();
          }}>同请求尝试</Button> },
        ]}
        expandable={{ expandedRowRender: row => <AttemptDetail record={attemptRecord(row.record)}/> }}/>
      <Space className="section"><Button disabled={!cursors.length || state.loading} onClick={() => setCursors(cursors.slice(0, -1))}>上一页</Button>
        <Text>第 {cursors.length + 1} 页 · 按首次归集顺序倒序</Text>
        <Button disabled={!state.data.next_cursor || state.loading} onClick={() => setCursors([...cursors, state.data.next_cursor])}>下一页</Button></Space>
    </>}
  </Page>;
}
