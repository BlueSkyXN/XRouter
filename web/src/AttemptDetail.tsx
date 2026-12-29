import { Alert, Descriptions, Typography } from 'antd';
import { AttemptStatus, JSONView, Row } from './shared';

export function attemptRecord(raw: unknown): Row {
  try {
    const value = typeof raw === 'string' ? JSON.parse(raw) : raw;
    if (value && typeof value === 'object' && !Array.isArray(value)) return value;
  } catch { /* 损坏的历史元数据只影响当前行。 */ }
  return { error: '归集记录格式损坏，请联系管理员核对' };
}

export function tokenLabel(row: Row) {
  if (row.total_tokens == null || row.total_tokens < 0 || !['known', 'estimated'].includes(row.usage_state)) return '未知';
  return String(row.total_tokens) + (row.usage_state === 'estimated' ? '（估算）' : '');
}

export function AttemptDetail({ record, startedAt, startRetained }: { record: Row; startedAt?: string; startRetained?: boolean }) {
  if (record.error) return <Alert type="error" message={record.error}/>;
  const id = (text?: string) => text ? <Typography.Text copyable>{text}</Typography.Text> : '未记录';
  const work: Record<string, string> = { essential: '必要调用', enhancement: '增强或探测', background: '后台调用' };
  return <>
    <Descriptions bordered size="small" column={{ xs: 1, md: 2, xl: 3 }}>
      <Descriptions.Item label="请求 ID">{id(record.request_id)}</Descriptions.Item>
      <Descriptions.Item label="尝试 ID">{id(record.attempt_id)}</Descriptions.Item>
      <Descriptions.Item label="运行版本">{id(record.runtime_revision)}</Descriptions.Item>
      <Descriptions.Item label="计划 ID">{id(record.plan_id)}</Descriptions.Item>
      <Descriptions.Item label="执行节点">{id(record.node_id)}</Descriptions.Item>
      <Descriptions.Item label="工作类别">{work[record.work_class] ?? record.work_class ?? '未知'}</Descriptions.Item>
      <Descriptions.Item label="应用">{record.app_id || '未绑定应用'}</Descriptions.Item>
      <Descriptions.Item label="服务">{record.service_id || '未绑定服务'}</Descriptions.Item>
      <Descriptions.Item label="供应商">{record.provider_id || '未记录'}</Descriptions.Item>
      <Descriptions.Item label="部署">{record.target_id || '未记录'}</Descriptions.Item>
      <Descriptions.Item label="账号">{record.account_id || '未记录'}</Descriptions.Item>
      <Descriptions.Item label="HTTP 状态">{record.status || '未记录'}</Descriptions.Item>
      <Descriptions.Item label="尝试状态"><AttemptStatus phase={record.phase} responseStatus={record.response_status}/></Descriptions.Item>
      <Descriptions.Item label="耗时（ms）">{record.duration_ms ?? '未知'}</Descriptions.Item>
      <Descriptions.Item label="Token">{tokenLabel(record)}</Descriptions.Item>
      {startRetained !== undefined && <Descriptions.Item label="开始时间">{startRetained ? startedAt || '未知' : '不在保留范围'}</Descriptions.Item>}
      <Descriptions.Item label="最近事件时间">{record.timestamp || '未知'}</Descriptions.Item>
      <Descriptions.Item label="事件 ID">{id(record.event_id)}</Descriptions.Item>
    </Descriptions>
    <details><summary>查看尝试元数据</summary><JSONView value={record}/></details>
  </>;
}
