import React, { useEffect, useRef, useState } from 'react';
import { Alert, Space, Tag, Typography } from 'antd';
import { api } from './api';

export type Row = Record<string, any>;
export type Identity = { id: string; username: string; role: string };

export function useData(path: string) {
  const [data, setData] = useState<Row>({});
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const sequence = useRef(0);
  async function reload() {
    const ticket = ++sequence.current;
    setLoading(true); setError('');
    try {
      const next = await api<Row>(path);
      if (ticket === sequence.current) setData(next);
    } catch (e) {
      if (ticket === sequence.current) setError(String(e));
    } finally {
      if (ticket === sequence.current) setLoading(false);
    }
  }
  useEffect(() => {
    setData({}); void reload();
    return () => { sequence.current++; };
  }, [path]);
  return { data, loading, error, reload };
}
export function ErrorBox({ error }: { error: string }) {
  return error ? <Alert type="error" showIcon message={error} style={{ marginBottom: 16 }} /> : null;
}
export function AttemptStatus({ phase, responseStatus }: { phase: string; responseStatus?: string }) {
  const phases: Record<string, string> = { started: '进行中', completed: 'HTTP 已结束', failed: '尝试失败', interrupted: '中断' };
  const statuses: Record<string, string> = { completed: 'Responses 完成', failed: 'Responses 失败', incomplete: 'Responses 不完整' };
  return <Space direction="vertical" size={0}>
    <Tag color={phase === 'failed' || phase === 'interrupted' ? 'orange' : undefined}>{phases[phase] ?? phase}</Tag>
    {responseStatus && <Tag color={responseStatus === 'completed' ? undefined : 'orange'}>{statuses[responseStatus] ?? responseStatus}</Tag>}
  </Space>;
}
export function JSONView({ value }: { value: unknown }) {
  return <pre className="json">{JSON.stringify(value, null, 2)}</pre>;
}
export function Page({ title, description, children }: React.PropsWithChildren<{ title: string; description: string }>) {
  return <><header className="page-heading"><Typography.Title level={2}>{title}</Typography.Title><Typography.Paragraph type="secondary">{description}</Typography.Paragraph></header>{children}</>;
}
