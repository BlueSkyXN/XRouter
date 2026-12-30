import type { Row } from './shared';

export function isObject(value: unknown): value is Row {
  return value != null && typeof value === 'object' && !Array.isArray(value);
}

export function parseObject(text: string): Row {
  let value: unknown;
  try {
    value = JSON.parse(text, (_, item) => {
      if (typeof item === 'number' && (!Number.isFinite(item) || (Number.isInteger(item) && !Number.isSafeInteger(item)))) {
        throw new RangeError('数值超出浏览器可精确处理的范围');
      }
      return item;
    });
  } catch (e) {
    if (e instanceof RangeError) throw e;
    // 部分浏览器的 SyntaxError 包含输入片段，避免回显可能敏感的正文。
    throw new Error('JSON 格式错误，请检查引号、逗号和括号');
  }
  if (!isObject(value)) throw new Error('请输入一个 JSON 对象');
  return value;
}

// 仅编辑选中字段，不用表单值重建配置。资源 ID 可以包含点、斜线或与内建属性重名。
export function setField(source: Row, path: string[], value: unknown): Row {
  const [key, ...rest] = path;
  const result = { ...source };
  if (rest.length) {
    const previous = Object.hasOwn(source, key) ? source[key] : undefined;
    if (previous != null && !isObject(previous)) throw new Error('原字段不是对象，请在高级 JSON 中检查结构');
    return { ...result, [key]: setField(previous ?? {}, rest, value) };
  }
  if (value === undefined) delete result[key];
  else return { ...result, [key]: value };
  return result;
}

export type Change = { path: string; before: string; after: string; action: string };
export function changes(before: unknown, after: unknown, parts: string[] = []): Change[] {
  if (Object.is(before, after)) return [];
  const path = '/' + parts.map(key => key.replaceAll('~', '~0').replaceAll('/', '~1')).join('/');
  if ((isObject(before) || before === undefined) && (isObject(after) || after === undefined)) {
    const a: Row = before ?? {}, b: Row = after ?? {};
    const keys = [...new Set([...Object.keys(a), ...Object.keys(b)])].sort();
    if (keys.length) return keys.flatMap(key => changes(Object.hasOwn(a, key) ? a[key] : undefined, Object.hasOwn(b, key) ? b[key] : undefined, [...parts, key]));
    if (before !== undefined && after !== undefined) return [];
  }
  if (Array.isArray(before) && Array.isArray(after)) {
    return Array.from({ length: Math.max(before.length, after.length) }, (_, i) => changes(before[i], after[i], [...parts, String(i)])).flat();
  }
  // 整个对象/数组新增时也不展开潜在的凭据字段。
  const secret = parts.some(key => /^(headers|api_keys|hash_salt|value|extra_body)$/i.test(key));
  const format = (value: unknown) => value === undefined ? '—' : secret || isObject(value) || (Array.isArray(value) && value.some(isObject)) ? '内容已隐藏' : JSON.stringify(value);
  return [{ path, before: format(before), after: format(after), action: before === undefined ? '新增' : after === undefined ? '移除' : '修改' }];
}

export function canSubmit(manifest: Row, baseline: Row | undefined, platform: boolean): string {
  if (!baseline) return '请先读取当前配置或草稿';
  if (manifest.schema_version !== 'xrouter/v1') return '配置版本须为 xrouter/v1';
  for (const name of ['admin', 'server']) {
    if (changes(baseline[name], manifest[name]).length) return name + ' 由启动配置管理，请还原后发布';
  }
  if (platform && changes(baseline.services, manifest.services).length) return '请在模型服务目录修改服务，保存草稿时会固定启用的服务';
  if (manifest.auth?.api_keys?.length || Object.values(manifest.accounts ?? {}).some((account: any) =>
    account?.credential_ref?.value || Object.values(account?.headers ?? {}).includes('**REDACTED**'))) {
    return '配置含内联凭据或脱敏占位符。请先改用环境变量或上游凭据版本，并移除内联认证头';
  }
  return '';
}
