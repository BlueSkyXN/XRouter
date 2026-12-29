import type { Row } from './shared';

export const budgets: Record<string, string> = {
  max_calls: '调用上限', max_parallel: '并行上限', max_probe_calls: '探测上限', max_background_calls: '后台上限',
  deadline_ms: '截止时间（ms）', max_intermediate_bytes: '中间结果上限（字节）', max_request_cost_milli: '成本上限（千分之一货币单位）',
};

export function integer(value: unknown, min = 0, max = Number.MAX_SAFE_INTEGER) {
  const n = Number(value);
  if (!/^\d+$/.test(String(value)) || !Number.isSafeInteger(n) || n < min || n > max) {
    throw new Error('请输入 ' + min + ' 至 ' + max + ' 之间的整数');
  }
  return n;
}

// PATCH 只提交修改过的字段。清空月配额表示 null，清空可选单请求预算表示沿用 Core 的 0 语义。
export function resourceInput(values: Row, original?: Row) {
  const out: Row = {};
  for (const [key, raw] of Object.entries(values)) {
    let value = raw;
    const empty = raw == null || raw === '';
    if (key === 'quota') value = empty ? null : integer(raw);
    else if (key === 'max_inflight') value = integer(raw, 1);
    else if (key === 'max_calls') value = integer(raw, 1, 1024);
    else if (Object.hasOwn(budgets, key)) value = empty ? 0 : integer(raw);
    else if (empty) continue;
    if (!original || value !== original[key]) out[key] = value;
  }
  return out;
}

export function options(rows: Row[] = []) {
  return rows.map(r => ({ value: r.id, label: (r.name || r.username || r.id) + ' · ' + r.id + (r.enabled === 0 ? '（停用）' : '') }));
}

export function stringList(raw: unknown): string[] | undefined {
  try {
    const list = typeof raw === 'string' ? JSON.parse(raw) : raw;
    return Array.isArray(list) && list.every(value => typeof value === 'string') ? list : undefined;
  } catch { return undefined; }
}

export function effectiveServices(services: Row[], grants: Row[]) {
  const ids = new Set(grants.filter(item => item.effective === true).map(item => item.service_id));
  return services.filter(row => row.enabled && ids.has(row.id));
}
