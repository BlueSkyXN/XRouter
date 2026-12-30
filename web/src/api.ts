import { parseObject } from './manifest';

declare global { const __CONSOLE__: boolean; }
export const consoleMode = __CONSOLE__;
export const apiBase = consoleMode ? '/console/api' : '/api';
export class APIError extends Error {
  constructor(message: string, readonly status: number, readonly data: Record<string, any>) { super(message); }
}
export async function api<T = Record<string, unknown>>(path: string, method = 'GET', input?: unknown): Promise<T> {
  const res = await fetch(apiBase + path, { method, credentials: 'same-origin', headers: { 'Content-Type': 'application/json' }, body: input === undefined ? undefined : JSON.stringify(input) });
  if (res.status === 204) return {} as T;
  // 这些结果会再次提交。先检查原始 JSON，禁止把已取整的配置写回 Core。
  const value = res.ok && (path.startsWith('/runtime/export') || path.startsWith('/runtime/previous') ||
    path.startsWith('/drafts/') || ['/teams', '/projects', '/apps', '/services'].includes(path))
    ? parseObject(await res.text()) : await res.json();
  if (!res.ok) {
    const audit = typeof value.audit_operation_id === 'string' ? `（审计操作：${value.audit_operation_id}）` : '';
    throw new APIError((value.error?.message ?? value.error ?? `请求失败 (${res.status})`) + audit, res.status, value);
  }
  return value as T;
}
