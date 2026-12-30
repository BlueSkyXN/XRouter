import { useState } from 'react';
import { Alert, App, Button, Card, Collapse, Empty, Form, Input, InputNumber, Modal, Select, Space, Table, Tabs, Typography } from 'antd';
import { api, consoleMode } from './api';
import { Change, changes, isObject, setField } from './manifest';
import { Field, fieldGroups, Group, resourceNames } from './resourceFields';
import { integer } from './resourceInput';
import { ErrorBox, Row } from './shared';

type EditProps = { config: Row; locked: boolean; update: (config: Row) => void };
export type Revision = { revision_id: string; manifest: Row };

function EditorField({ spec, row, apply }: { spec: Field; row: Row; apply: (row: Row) => void }) {
  const { key, title, control, options } = spec;
  const [inputError, setInputError] = useState('');
  const path = key.split('.');
  const value = path.reduce((object, part) => object?.[part], row as any) ?? (key === 'kind' ? row.type : undefined);
  const change = (next: unknown) => {
    let updated = setField(row, path, next ?? undefined);
    // Core 导出同时携带 kind 和 type，解析时 kind 优先。
    if (key === 'kind' && Object.hasOwn(row, 'type')) updated = setField(updated, ['type'], next);
    apply(updated);
  };
  const many = control === 'multiple' || control === 'tags';
  const malformed = (path.length > 1 && row[path[0]] != null && !isObject(row[path[0]])) ||
    (value != null && (many ? !Array.isArray(value) || value.some(x => typeof x !== 'string') : typeof value === 'object'));
  const label = <>{title} <Typography.Text type="secondary" className="field-key">{key}</Typography.Text></>;
  const choices = (Array.isArray(options) ? options : []).filter(v => typeof v === 'string').map(v => ({ value: v, label: v }));
  return <Form.Item label={label} validateStatus={inputError ? 'error' : undefined} help={inputError || undefined}
    className={control === 'prompt' ? 'wide-field' : undefined}>
    {malformed ? <Alert type="warning" message="请在高级 JSON 中检查字段类型"/> :
      control === 'boolean' ? <Select aria-label={title} value={value == null ? undefined : String(value)} allowClear placeholder="沿用默认值"
        onChange={v => change(v === undefined ? undefined : v === 'true')} options={[{ label: '是', value: 'true' }, { label: '否', value: 'false' }]}/> :
      control === 'integer' ? <Input aria-label={title} inputMode="numeric" value={value ?? ''} onChange={event => {
        const input = event.target.value;
        try { change(input === '' ? undefined : integer(input)); setInputError(''); }
        catch { setInputError('超出非负安全整数范围，已保留原值'); }
      }}/> :
      control === 'number' ? <InputNumber aria-label={title} value={value} onChange={change}/> :
      control === 'prompt' ? <Input.TextArea aria-label={title} value={value ?? ''} rows={3} onChange={e => change(e.target.value)}/> :
      control === 'text' ? <Input aria-label={title} value={value ?? ''} onChange={e => change(e.target.value)}/> :
      <Select aria-label={title} value={value ?? undefined} showSearch allowClear options={choices} mode={many ? control === 'tags' ? 'tags' : 'multiple' : undefined}
        placeholder={control === 'tags' ? '输入后按回车添加' : '请选择'} onChange={change}/>}
  </Form.Item>;
}

function FieldGroup({ group, row, apply, locked }: { group: Group; row: Row; apply: (row: Row) => void; locked: boolean }) {
  const list = group.list;
  const fields = (item: Row, update: (row: Row) => void) => <div className="editor-grid">
    {group.fields.map(spec => <EditorField key={spec.key} spec={spec} row={item} apply={update}/>)}
  </div>;
  if (!list) return <>
    {group.help && <Typography.Paragraph type="secondary">{group.help}</Typography.Paragraph>}
    {group.title === '显式权重' && <Button className="toolbar" disabled={locked || !isObject(row.weights)} onClick={() => {
      const weights = { ...row.weights };
      for (const spec of group.fields) delete weights[spec.key.split('.')[1]];
      apply({ ...row, weights });
    }}>清除显式权重</Button>}
    {fields(row, apply)}
  </>;
  const items = row[list] ?? [];
  if (!Array.isArray(items) || !items.every(isObject)) return <Alert type="error" message="请在高级 JSON 中检查列表格式"/>;
  return <>
    {items.map((item: Row, i: number) => <Card key={i} size="small" title={group.title + ' ' + (i + 1)} extra={
      <Button disabled={locked} danger onClick={() => apply({ ...row, [list]: items.filter((_, j) => i !== j) })}>移除</Button>}>
      {fields(item, changed => apply({ ...row, [list]: items.map((old, j) => j === i ? changed : old) }))}
    </Card>)}
    <Button disabled={locked} onClick={() => apply({ ...row, [list]: [...items, {}] })}>新增{group.title}</Button>
  </>;
}

function ResourcesEditor({ config, locked, update }: EditProps) {
  const { modal } = App.useApp();
  const [kind, setKind] = useState('providers');
  const [selected, setSelected] = useState('');
  const [adding, setAdding] = useState(false);
  const [error, setError] = useState('');
  const items = config[kind] ?? {};
  const ids = Object.keys(items).sort();
  const id = ids.includes(selected) ? selected : ids[0];
  const item = items[id];
  const serviceCatalog = !consoleMode && kind === 'services';
  const disabled = locked || serviceCatalog;
  function save(id: string, value?: Row) {
    if (disabled) return;
    try {
      update(setField(config, [kind, id], value));
      setSelected(value ? id : ''); setError(''); setAdding(false);
    } catch (e) { setError(String(e)); }
  }
  const groups = isObject(item) ? fieldGroups(kind, item, config, consoleMode && config.mode === 'standalone') : [];
  return <>
    <Space wrap className="toolbar">
      <Select className="category-select" aria-label="资源类型" value={kind} onChange={v => { setKind(v); setSelected(''); setError(''); }}
        options={Object.entries(resourceNames).map(([value, label]) => ({ value, label }))}/>
      <Select className="resource-select" aria-label="资源 ID" placeholder="还没有资源" value={id} showSearch
        options={ids.map(value => ({ value, label: value }))} onChange={v => { setSelected(v); setError(''); }}/>
      <Button disabled={disabled || !isObject(items)} onClick={() => setAdding(true)}>新增资源</Button>
      <Button disabled={disabled || !id} danger onClick={() => modal.confirm({ title: '从编辑中的配置移除 ' + id + '？',
        content: '请同步调整引用并重新校验。发布前不影响运行版本。', onOk: () => save(id) })}>移除资源</Button>
    </Space>
    <ErrorBox error={error}/>
    {serviceCatalog && <Alert showIcon type="info" message="此处展示读取的服务定义。请在模型服务目录修改预算和启停状态，保存草稿时会固定当时启用的服务。"/>}
    {!isObject(items) || (id && !isObject(item)) ? <Alert type="warning" message="原资源结构异常，请在高级 JSON 中检查"/> :
      !id ? <Empty description="该类型还没有资源"/> :
      <Form layout="vertical" disabled={disabled} component="div" key={kind + ':' + id} className="resource-form">
        <Collapse defaultActiveKey={[groups[0]?.title]} items={groups.map(group => ({
          key: group.title, label: group.title,
          children: <FieldGroup group={group} locked={disabled} row={item} apply={next => save(id, next)}/>,
        }))}/>
      </Form>}
    <Modal title={'新增 ' + resourceNames[kind]} open={adding && !disabled} footer={null} destroyOnHidden onCancel={() => setAdding(false)}>
      <Form layout="vertical" onFinish={({ id }) => save(id, kind === 'routing_profiles' ? { version: 'two_stage_v1' } : {})}>
        <Form.Item name="id" label="新资源 ID" rules={[{ required: true, whitespace: true }, { validator: async (_, v) => {
          if (v && v !== v.trim()) throw new Error('请移除首尾空格');
          if (Object.hasOwn(items, v)) throw new Error('此 ID 已存在');
        } }]}><Input autoFocus/></Form.Item>
        <Button type="primary" htmlType="submit">添加到配置</Button>
      </Form>
    </Modal>
  </>;
}

export function DiffTable({ before, after, label }: { before: Row; after: Row; label: string }) {
  const rows = changes(before, after);
  return <>
    <Typography.Paragraph>{label} · {rows.length} 项差异</Typography.Paragraph>
    <Typography.Paragraph type="secondary">按 JSON Pointer 显示字段路径，ID 中的 / 写作 ~1，~ 写作 ~0。认证头和内联凭据等内容已隐藏。</Typography.Paragraph>
    <Table<Change> rowKey="path" dataSource={rows} size="small" scroll={{ x: 700 }} locale={{ emptyText: '两个版本内容一致' }} columns={[
      { title: '变化', dataIndex: 'action', width: 80 }, { title: '字段路径', dataIndex: 'path', width: '36%' },
      { title: '原值', dataIndex: 'before' }, { title: '新值', dataIndex: 'after' },
    ]}/>
  </>;
}

function VersionDiff({ active, previousID, config }: { active: Revision; previousID?: string; config: Row }) {
  const [previous, setPrevious] = useState<Revision>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  return <>
    {consoleMode && previousID && <Space className="toolbar" wrap>
      <Button aria-label="比较前驱与生效版本" aria-busy={busy} loading={busy} onClick={async () => {
        setBusy(true); setError(''); setPrevious(undefined);
        try {
          const value = await api<Revision>('/runtime/previous');
          if (value.revision_id !== previousID || !isObject(value.manifest)) throw new Error('前驱版本发生变化，请重新读取当前配置');
          setPrevious(value);
        } catch (e) { setError(String(e)); } finally { setBusy(false); }
      }}>比较前驱与生效版本</Button>
      {previous && <Button onClick={() => setPrevious(undefined)}>返回编辑差异</Button>}
    </Space>}
    <ErrorBox error={error}/>
    {previous && previous.revision_id === previousID
      ? <DiffTable before={previous.manifest} after={active.manifest} label={previous.revision_id + ' → ' + active.revision_id}/>
      : <DiffTable before={active.manifest} after={config} label={active.revision_id + ' → 编辑中的配置'}/>}
  </>;
}

export function ConfigEditor({ text, config, locked, active, previousID, onChange, error }: {
  text: string; config?: Row; active?: Revision; previousID?: string; locked: boolean; error: string; onChange: (value: string) => void;
}) {
  if (!text && !active) return <Empty description="请先读取当前配置或草稿"/>;
  return <Card className="section">
    <ErrorBox error={error}/>
    <Tabs items={[
      { key: 'fields', label: '资源表单', children: config && <ResourcesEditor config={config} locked={locked} update={next => onChange(JSON.stringify(next, null, 2))}/> },
      { key: 'raw', label: '高级 JSON', children: <Input.TextArea aria-label="运行配置 JSON" readOnly={locked} rows={22} className="config-editor" value={text} onChange={e => onChange(e.target.value)}/> },
      { key: 'diff', label: '版本差异', children: config && active ? <VersionDiff active={active} previousID={previousID} config={config}/> : <Empty description="请读取有效配置后比较版本"/> },
    ]}/>
  </Card>;
}
