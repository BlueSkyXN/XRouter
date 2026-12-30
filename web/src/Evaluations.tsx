import { useState } from 'react';
import { App, Button, Card, Empty, Form, Input, Modal, Select, Space, Spin, Typography } from 'antd';
import { api } from './api';
import { ErrorBox, Page, useData } from './shared';
import { EvaluationRunner } from './EvaluationRunner';
import { EvaluationResults } from './EvaluationResults';
import './evaluations.css';

type Dataset = { id: string; name: string; team_id: string; samples: number };
type Team = { id: string; name: string; enabled: number };
type Draft = { team_id: string; name: string; samples: string };

function CreateDataset({ teams, onCreated }: { teams: Team[]; onCreated: (id: string) => void }) {
  const [form] = Form.useForm<Draft>();
  const [open, setOpen] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');
  async function create(values: Draft) {
    const samples = values.samples.split('\n').filter(line => line.trim()).map(line => {
      const separator = line.indexOf('=>');
      return separator < 0 ? { input: line.trim(), expected: '' } :
        { input: line.substring(0, separator).trim(), expected: line.substring(separator + 2).trim() };
    });
    if (!samples.length || samples.some(sample => !sample.input)) {
      setError('请为每条样本填写输入。'); return;
    }
    setSaving(true); setError('');
    try {
      const created = await api<Dataset>('/evaluations', 'POST', { team_id: values.team_id, name: values.name.trim(), samples });
      setOpen(false); form.resetFields(); onCreated(created.id);
    } catch (e) { setError(String(e)); }
    finally { setSaving(false); }
  }
  return <>
    <Button type="primary" onClick={() => { setOpen(true); setError(''); }}>新建数据集</Button>
    <Modal title="新建评测数据集" open={open} confirmLoading={saving} okText="保存数据集" cancelText="取消"
      onOk={() => form.submit()} onCancel={() => { if (!saving) setOpen(false); }}>
      <ErrorBox error={error} />
      <Form form={form} layout="vertical" onFinish={create}>
        <Form.Item name="team_id" label="所属团队" rules={[{ required: true, message: '请选择团队' }]}>
          <Select placeholder="选择团队" options={teams.map(t => ({ value: t.id, label: t.name + ' · ' + t.id, disabled: !t.enabled }))} />
        </Form.Item>
        <Form.Item name="name" label="数据集名称" rules={[{ required: true, whitespace: true, message: '请输入名称' }]}><Input /></Form.Item>
        <Form.Item name="samples" label="样本" rules={[{ required: true, whitespace: true, message: '请填写至少一条样本' }]}
          extra="每行一条，可在 => 后填写参考答案。单批最多执行 100 条样本。">
          <Input.TextArea rows={5} placeholder={'2 + 2 = ? => 4\n请概括这段文字'} />
        </Form.Item>
        <Typography.Text type="secondary">团队成员可查看评测材料。保存数据集不会调用模型。</Typography.Text>
      </Form>
    </Modal>
  </>;
}

function DatasetDetail({ id, manage, setBusy }: { id: string; manage: boolean; setBusy: (v: boolean) => void }) {
  const path = '/evaluations/' + encodeURIComponent(id);
  const detail = useData(path);
  const [selected, setSelected] = useState<string>();
  const [refreshKey, setRefreshKey] = useState(0);
  async function refresh() {
    await detail.reload();
    setRefreshKey(n => n + 1);
  }
  if (detail.error) return <Card className="section"><ErrorBox error={detail.error} /><Button onClick={refresh}>重新读取数据集</Button></Card>;
  if (detail.data.id !== id) return <Spin aria-label="正在读取数据集" />;
  return <>
    {manage && <EvaluationRunner path={path} onBusy={setBusy} onFinished={run => { setSelected(run); void refresh(); }} />}
    <EvaluationResults samples={detail.data.samples} runs={detail.data.runs} historical={detail.data.historical_runs} selected={selected} onSelect={setSelected}
      canManage={manage} refresh={refresh} refreshKey={refreshKey} />
  </>;
}

export function Evaluations() {
  const { modal } = App.useApp();
  const user = useData('/me');
  const teams = useData('/teams');
  const list = useData('/evaluations');
  const [selected, setSelected] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const datasets: Dataset[] = list.data.data ?? [];
  const groups: Team[] = teams.data.data ?? [];
  const manage = user.data.role === 'admin' || user.data.role === 'team_admin';
  const current = datasets.find(dataset => dataset.id === selected) ?? datasets[0];

  function remove(dataset: Dataset) {
    modal.confirm({
      title: '删除数据集“' + dataset.name + '”？',
      content: '将删除输入和参考答案。已有运行及其结果会保留。删除后无法再按样本对照。',
      okText: '删除数据集', okButtonProps: { danger: true }, cancelText: '取消',
      onOk: async () => {
        try {
          await api('/evaluations/' + encodeURIComponent(dataset.id), 'DELETE');
          setSelected(undefined); setError(''); await list.reload();
        } catch (e) { setError(String(e)); }
      },
    });
  }

  return <Page title="批量评测" description={manage ? '选择测试材料，核对应用授权和生效版本后执行。可按同一批样本对照两次运行的回答和用量。' :
    '可查看本团队已保存的评测材料。实际尝试与用量按应用权限显示。'}>
    <div className="evaluations">
      <ErrorBox error={error || user.error || list.error || teams.error} />
      <Card title="评测数据集" extra={manage && !busy && <CreateDataset teams={groups} onCreated={id => { setSelected(id); void list.reload(); }} />}>
        {list.loading && !current ? <Spin /> : !current ? <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="还没有可查看的数据集" /> :
          <>
            <div className="eval-actions">
              <Select aria-label="选择数据集" className="eval-key" showSearch optionFilterProp="label" disabled={busy}
                value={current.id} onChange={setSelected} options={datasets.map(d => ({
                  value: d.id, label: d.name + ' · ' + (groups.find(t => t.id === d.team_id)?.name ?? d.team_id) + ' · ' + d.samples + ' 条样本',
                }))} />
              <Space wrap>
                <Button onClick={list.reload} disabled={busy}>刷新列表</Button>
                {manage && <Button danger disabled={busy} onClick={() => remove(current)}>删除数据集</Button>}
              </Space>
            </div>
            <div className="eval-details"><Typography.Text type="secondary" copyable>{current.id}</Typography.Text></div>
          </>}
        {!current && list.error && <Button onClick={list.reload}>重新读取列表</Button>}
      </Card>
      {current && <DatasetDetail key={current.id} id={current.id} manage={manage} setBusy={setBusy} />}
    </div>
  </Page>;
}
