import { useEffect, useState } from 'react';
import { Alert, Button, Card, Drawer, Empty, Pagination, Select, Space, Spin, Tag, Typography } from 'antd';
import { api } from './api';
import { AttemptStatus, ErrorBox, useData } from './shared';

export type Sample = { id: string; input: string; expected: string };
export type Run = {
  id: string; service_id: string; target_revision: string; base_revision: string; algorithm: string;
  status: string; created_at: string; source: 'platform' | 'external'; app_id?: string; error?: string;
  dataset_binding: 'current' | 'historical' | 'unverified';
};
type Attempt = {
  producer_id: string; attempt_id: string; phase: string; work_class: string;
  usage_state: string; total_tokens: number | null;
};
type Result = {
  sample_id: string; output: string; error: string; verdict: string; outcome: string; request_id?: string;
  attempts?: Attempt[]; evidence: 'restricted' | 'unavailable' | 'observed';
};
type Usage = { attempts: number; pending_attempts: number; unknown_attempts: number; known_tokens: number; estimated_attempts: number; estimated_tokens: number };
type Report = { run: Run; data: Result[]; as_of: string; usage?: Usage };
const statusNames: Record<string, string> = { running: '执行中', completed: '已完成', failed: '未完成', canceled: '已取消' };
const verdicts: Record<string, string> = { pending: '待判定', pass: '通过', fail: '未通过', error: '出错' };
const label = (run: Run) => [new Date(run.created_at).toLocaleString(), run.service_id, run.target_revision,
  run.source === 'external' ? '外部登记' : statusNames[run.status], run.id.slice(-6)].join(' · ');

function RunInfo({ report, canManage, refresh }: { report: Report; canManage: boolean; refresh?: () => void }) {
  const { run, usage } = report;
  const [error, setError] = useState('');
  const external = run.source === 'external';
  async function cancel() {
    try { await api('/eval_runs/' + encodeURIComponent(run.id) + '/cancel', 'POST', {}); refresh?.(); }
    catch (e) { setError(String(e)); }
  }
  return <div className="eval-summary">
    <Space wrap>
      <Tag color={external ? 'gold' : 'blue'}>{external ? '外部登记' : '平台执行'}</Tag>
      <Tag color={run.status === 'completed' ? 'green' : undefined}>
        {external && run.status === 'running' ? (run.dataset_binding === 'current' ? '登记中' : '只读') : statusNames[run.status]}
      </Tag>
      <strong>{run.service_id}</strong>
      <span>{run.algorithm || '算法版本未登记'}</span>
      {canManage && !external && run.status === 'running' && <Button size="small" danger onClick={cancel}>取消运行</Button>}
    </Space>
    <div>版本 {run.base_revision && run.base_revision !== run.target_revision && run.base_revision + ' → '}{run.target_revision}</div>
    {run.app_id && <div>应用 {run.app_id}</div>}
    <div>运行 <Typography.Text copyable>{run.id}</Typography.Text></div>
    {run.error && <Alert type="warning" message={run.error} showIcon />}
    <ErrorBox error={error} />
    {usage ? <div>
      <strong>已归集 {usage.attempts} 次尝试</strong> · 已知 {usage.known_tokens} Token
      {usage.estimated_attempts > 0 && <> · 估算 {usage.estimated_tokens} Token（{usage.estimated_attempts} 次）</>}
      {usage.unknown_attempts > 0 && <> · 用量未知 {usage.unknown_attempts} 次</>}
      {usage.pending_attempts > 0 && <> · 其中 {usage.pending_attempts} 次等待终态</>}
    </div> : <div>暂无可查看的用量</div>}
    <Typography.Text type="secondary">查询于 {new Date(report.as_of).toLocaleString()}，仅汇总当前可见的尝试。迟到记录可在刷新后查看。</Typography.Text>
  </div>;
}

function Answer({ result, title }: { result?: Result; title: string }) {
  if (!result) return <div className="eval-answer">{title} · 暂无结果</div>;
  return <div className="eval-answer">
    <Space wrap>
      <strong>{title}</strong>
      {result.outcome === 'external' && <Tag>登记判定 · {verdicts[result.verdict] ?? result.verdict}</Tag>}
      {result.outcome === 'answered' && <Tag>已回答 · 未判定</Tag>}
      {result.outcome === 'running' && <Tag>等待回答</Tag>}
    </Space>
    {result.output && <div className="eval-text">{result.output}</div>}
    {result.error && <Typography.Paragraph type="danger">{result.error}</Typography.Paragraph>}
    {result.evidence === 'restricted' ? <Typography.Text type="secondary">无此应用的用量查看权限</Typography.Text> :
      <details>
        <summary>{result.attempts?.length ? '查看 ' + result.attempts.length + ' 次尝试与用量' : '尚无可核对的尝试记录'}</summary>
        {result.request_id && <div>请求 <Typography.Text copyable>{result.request_id}</Typography.Text></div>}
        {result.attempts?.map(a => <div key={a.producer_id + '/' + a.attempt_id} className="eval-attempt">
          <div>{a.producer_id} / {a.attempt_id}</div>
          <Space wrap>
            <Tag>{a.work_class}</Tag>
            <AttemptStatus phase={a.phase} />
            {a.total_tokens == null || a.usage_state === 'unknown' ? '用量未知' :
              (a.usage_state === 'estimated' ? '估算 ' : '已知 ') + a.total_tokens + ' Token'}
          </Space>
        </div>)}
      </details>}
  </div>;
}

// 原始样本可能已经删除，只按旧运行自己的样本 ID 展示，不能套用当前输入或参考答案。
function HistoricalReport({ id }: { id: string }) {
  const state = useData('/eval_runs/' + encodeURIComponent(id));
  if (state.error) return <ErrorBox error={state.error} />;
  if (state.loading || state.data.run?.id !== id) return <Spin />;
  const report = state.data as Report;
  return <>
    <RunInfo report={report} canManage={false} />
    {report.data.length ? report.data.map(result => <Answer key={result.sample_id} result={result} title={'原样本 ' + result.sample_id} />)
      : <Empty description="该运行没有已登记的结果" />}
  </>;
}

function HistoricalRuns({ runs }: { runs: Run[] }) {
  const [id, setID] = useState<string>();
  const [open, setOpen] = useState(false);
  const selected = runs.find(run => run.id === id) ?? runs[0];
  return <>
    <Alert className="eval-notice" type="warning" showIcon message={runs.length + ' 条历史运行未纳入当前对照'}
      description="原始样本已删除或归属待核。历史结果和用量可单独查看。"
      action={<Button size="small" onClick={() => setOpen(true)}>查看历史</Button>} />
    <Drawer title="历史运行详情" width="min(540px, 100%)" open={open} onClose={() => setOpen(false)} destroyOnHidden>
      <Select className="eval-select" style={{ width: '100%' }} aria-label="历史运行" value={selected.id} onChange={setID}
        options={runs.map(run => ({ value: run.id, label: label(run) }))} />
      <Typography.Paragraph className="eval-details" type="secondary">
        {selected.dataset_binding === 'unverified' ? '样本归属待核' : '旧数据集记录'}。仅显示原运行的结果和用量。
      </Typography.Paragraph>
      <div className="evaluations"><HistoricalReport key={selected.id} id={selected.id} /></div>
    </Drawer>
  </>;
}

type Props = {
  samples: Sample[]; runs: Run[]; canManage: boolean; selected?: string;
  historical?: Run[];
  onSelect: (value: string) => void; refresh: () => void; refreshKey: number;
};

export function EvaluationResults({ samples, runs, historical = [], canManage, selected, onSelect, refresh, refreshKey }: Props) {
  const [other, setOther] = useState<string>();
  const [reports, setReports] = useState<Report[]>([]);
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(false);
  const [page, setPage] = useState(1);
  const current = runs.find(run => run.id === selected)?.id ?? runs[0]?.id;
  const baseline = runs.find(run => run.id !== current && run.id === other)?.id;
  useEffect(() => {
    if (!current) { setReports([]); return; }
    let active = true;
    setError(''); setLoading(true);
    const ids = baseline ? [current, baseline] : [current];
    Promise.all(ids.map(id => api<Report>('/eval_runs/' + encodeURIComponent(id))))
      .then(next => {
        if (!active) return;
        if (next.some(report => report.run.dataset_binding !== 'current')) throw new Error('运行的样本归属已变化，请刷新结果。');
        setReports(next);
      })
      .catch(e => { if (active) { setReports([]); setError(String(e)); } })
      .finally(() => { if (active) setLoading(false); });
    return () => { active = false; };
  }, [current, baseline, refreshKey]);

  const shown = reports[0]?.run.id === current && reports[1]?.run.id === baseline ? reports : [];
  const bySample = shown.map(report => new Map(report.data.map(result => [result.sample_id, result])));
  const options = runs.map(run => ({ value: run.id, label: label(run) }));
  return <Card className="section" title="样本与版本对照" extra={<Button onClick={refresh}>刷新结果</Button>}>
    <ErrorBox error={error} />
    {historical.length > 0 && <HistoricalRuns runs={historical} />}
    {!runs.length ? <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="当前样本还没有可用于对照的运行" /> : <>
      <div className="two-col">
        <label>查看运行<Select aria-label="查看运行" className="eval-select" options={options} value={current}
          onChange={value => { if (value === other) setOther(undefined); onSelect(value); }} /></label>
        <label>添加对照<Select aria-label="添加对照" className="eval-select" allowClear disabled={runs.length < 2}
          placeholder={runs.length < 2 ? '需要另一条运行记录' : '选择同一数据集的其他运行'}
          options={options.filter(option => option.value !== current)} value={baseline} onChange={setOther} /></label>
      </div>
      <Typography.Paragraph type="secondary" className="eval-details">
        只读取已保存的结果。文本一致表示两次输出完全相同，回答是否正确仍需复核。
      </Typography.Paragraph>
      {loading && <Spin aria-label="正在读取结果" />}
      <div className={baseline ? 'two-col' : ''}>
        {shown.map(report => <RunInfo key={report.run.id} report={report} canManage={canManage} refresh={refresh} />)}
      </div>
    </>}
    {samples.slice((page - 1) * 10, page * 10).map((sample, index) => {
      const [a, b] = bySample.map(results => results.get(sample.id));
      return <article key={sample.id} className="eval-sample">
        <Space wrap>
          <strong>样本 {(page - 1) * 10 + index + 1}</strong>
          {a?.output && b?.output && <Tag color={a.output === b.output ? 'blue' : 'orange'}>{a.output === b.output ? '文本一致' : '文本不同'}</Tag>}
        </Space>
        <div className="eval-text">{sample.input}</div>
        {sample.expected && <div className="eval-text"><Typography.Text type="secondary">参考答案　</Typography.Text>{sample.expected}</div>}
        {shown.length > 0 && <div className={baseline ? 'two-col' : ''}>
          <Answer title="查看运行" result={a} />
          {baseline && <Answer title="对照运行" result={b} />}
        </div>}
      </article>;
    })}
    <Pagination hideOnSinglePage current={page} total={samples.length} pageSize={10} showSizeChanger={false} onChange={setPage} />
  </Card>;
}
