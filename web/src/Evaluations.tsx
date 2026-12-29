import { useState } from 'react';
import { App, Button, Card, Form, Input, Space, Table, Tag, Typography } from 'antd';
import { api } from './api';
import { ErrorBox, JSONView, Page, Row, useData } from './shared';

// 显式批量评测（U05）：数据集与运行结果都是显式提交；版本对照只记录
// base/target revision，不支持按请求回跑历史配置。普通调用不产生评测数据。
export function Evaluations() {
  const { modal } = App.useApp();
  const [form] = Form.useForm();
  const list = useData('/evaluations');
  const [selected, setSelected] = useState<string>();
  const detail = useData(selected ? '/evaluations/' + selected : '/capabilities');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);

  async function createDataset() {
    const values = await form.validateFields();
    const samples = String(values.samples || '')
      .split('\n')
      .map((line: string) => line.trim())
      .filter(Boolean)
      .map((line: string) => {
        const [input, expected = ''] = line.split('=>');
        return { input: input.trim(), expected: expected.trim() };
      });
    setBusy(true); setError('');
    try {
      const created = await api<Row>('/evaluations', 'POST', { team_id: values.team_id, name: values.name, samples });
      setSelected(created.id); await list.reload();
    } catch (e) { setError(String(e)); } finally { setBusy(false); }
  }

  async function removeDataset(id: string) {
    modal.confirm({
      title: '删除评测数据集？',
      content: '删除数据集与其样本；已记录的评测运行历史保留审计。',
      onOk: async () => {
        setError('');
        try { await api('/evaluations/' + encodeURIComponent(id), 'DELETE'); if (selected === id) setSelected(undefined); await list.reload(); }
        catch (e) { setError(String(e)); }
      },
    });
  }

  const runs = (detail.data.runs ?? []) as Row[];
  return <Page title="批量评测" description="显式提交评测数据集并关联真实运行版本与尝试记录；版本对照不回跑历史配置，也不把样本一致性当作回答正确率。">
    <ErrorBox error={error || list.error || (selected ? detail.error : '')} />
    <Card title="新建评测数据集" className="section">
      <Form form={form} layout="vertical" onFinish={createDataset}>
        <Space wrap align="start">
          <Form.Item name="team_id" label="团队 ID" rules={[{ required: true }]}><Input style={{ width: 220 }} placeholder="team_xxx" /></Form.Item>
          <Form.Item name="name" label="数据集名称" rules={[{ required: true }]}><Input style={{ width: 220 }} /></Form.Item>
        </Space>
        <Form.Item name="samples" label="样本（每行一条：输入 => 期望输出）" rules={[{ required: true }]}>
          <Input.TextArea rows={4} placeholder={'2+2? => 4\ncapital of France => Paris'} />
        </Form.Item>
        <Button type="primary" loading={busy} onClick={createDataset}>创建数据集</Button>
      </Form>
    </Card>
    <Card title="数据集" className="section">
      <Table<Row> rowKey="id" loading={list.loading} dataSource={list.data.data ?? []} scroll={{ x: 700 }} columns={[
        { title: 'ID', dataIndex: 'id', render: (v: string) => <Typography.Text copyable>{v}</Typography.Text> },
        { title: '名称', dataIndex: 'name' },
        { title: '团队', dataIndex: 'team_id', ellipsis: true },
        { title: '样本数', dataIndex: 'samples' },
        { title: '操作', render: (_: unknown, row: Row) => <Space><Button size="small" onClick={() => setSelected(row.id)}>查看</Button><Button size="small" danger onClick={() => removeDataset(row.id)}>删除</Button></Space> },
      ]} />
    </Card>
    {selected && <Card title={`数据集详情：${selected}`} className="section">
      <JSONView value={{ samples: detail.data.samples ?? [] }} />
      <Typography.Paragraph type="secondary" style={{ marginTop: 12 }}>评测运行（base → target 为记录用的版本对照，不自动执行）：</Typography.Paragraph>
      <Table<Row> rowKey="id" dataSource={runs} scroll={{ x: 700 }} columns={[
        { title: '运行 ID', dataIndex: 'id', ellipsis: true },
        { title: '服务', dataIndex: 'service_id' },
        { title: '基准版本', dataIndex: 'base_revision', ellipsis: true },
        { title: '目标版本', dataIndex: 'target_revision', ellipsis: true },
        { title: '状态', dataIndex: 'status', render: (v: string) => <Tag color={v === 'completed' ? 'green' : v === 'running' ? 'blue' : 'orange'}>{v}</Tag> },
      ]} expandable={{ expandedRowRender: row => <JSONView value={row} /> }} />
    </Card>}
  </Page>;
}
