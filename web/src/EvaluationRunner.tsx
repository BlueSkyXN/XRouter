import { useEffect, useRef, useState } from 'react';
import { Alert, Button, Card, Input, Modal, Select, Space, Typography } from 'antd';
import { api, apiBase } from './api';
import { ErrorBox } from './shared';

type Service = { id: string; name: string; algorithm: string; max_calls: number };
type Preview = {
  app_id: string; run_id: string; target_revision: string; snapshot: string;
  sample_count: number; services: Service[];
};
type RunResponse = { id: string; status: string; error?: string };

// 这两个请求同时需要管理会话和应用 Key。禁止把 Key 放进 URL、评测材料或共享客户端。
async function authorizedPost<T>(path: string, key: string, body: object, signal: AbortSignal): Promise<T> {
  if (!/^[\x21-\x7e]+$/.test(key)) throw new Error('应用 Key 格式无效');
  const response = await fetch(apiBase + path, {
    method: 'POST', credentials: 'same-origin', redirect: 'error', signal,
    headers: { 'Content-Type': 'application/json', Authorization: 'Bearer ' + key },
    body: JSON.stringify(body),
  });
  const value = await response.json();
  if (!response.ok) throw new Error(value.error?.message ?? '评测请求失败');
  return value as T;
}

type Props = {
  path: string;
  onBusy: (active: boolean) => void;
  onFinished: (id: string) => void;
};

export function EvaluationRunner({ path, onBusy, onFinished }: Props) {
  const [key, setKey] = useState('');
  const [plan, setPlan] = useState<Preview>();
  const [service, setService] = useState<Service>();
  const [confirm, setConfirm] = useState(false);
  const [busy, setBusy] = useState<'preview' | 'execute'>();
  const [canceling, setCanceling] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const controller = useRef<AbortController | null>(null);
  useEffect(() => () => controller.current?.abort(), []);

  async function preview() {
    if (!key.trim() || controller.current) return;
    const active = new AbortController();
    controller.current = active;
    setBusy('preview'); setError(''); setNotice(''); setPlan(undefined);
    try {
      const next = await authorizedPost<Preview>(path + '/preview', key.trim(), {}, active.signal);
      setPlan(next);
      setService(next.services.length === 1 ? next.services[0] : undefined);
    } catch (e) {
      setError(String(e)); setKey('');
    } finally {
      controller.current = null; setBusy(undefined);
    }
  }

  async function execute() {
    if (!plan || !service || controller.current) return;
    const active = new AbortController();
    controller.current = active;
    setConfirm(false); setBusy('execute'); onBusy(true); setNotice(''); setError(''); setKey('');
    try {
      const result = await authorizedPost<RunResponse>(path + '/execute', key.trim(), {
        confirm: true, service_id: service.id, app_id: plan.app_id, target_revision: plan.target_revision,
        run_id: plan.run_id, snapshot: plan.snapshot,
      }, active.signal);
      if (result.status === 'completed') setNotice('评测已完成。实际尝试可能稍后归集，可刷新结果核对。');
      else setError(result.error || '运行未完成，请核对下方记录。');
    } catch (e) {
      if (!active.signal.aborted) setError(String(e) + '。请先核对运行记录，避免重复调用。');
    } finally {
      controller.current = null;
      setBusy(undefined); setPlan(undefined); setService(undefined); setCanceling(false); onBusy(false);
      if (!active.signal.aborted) onFinished(plan.run_id);
    }
  }

  async function cancel() {
    const active = controller.current;
    if (!plan || !active || canceling) return;
    setCanceling(true);
    try {
      await api('/eval_runs/' + encodeURIComponent(plan.run_id) + '/cancel', 'POST', {});
    } catch (e) {
      // 请求可能还在复核权限，尚未登记运行。断开本次请求同样会把取消传到 Core。
      if (controller.current !== active) return;
      active.abort();
      setError('已中止本次请求，请刷新核对运行状态。' + String(e));
      onFinished(plan.run_id);
    } finally { setCanceling(false); }
  }

  return <Card className="section" title="执行评测">
    <Typography.Paragraph type="secondary">
      仅发送各条样本的输入。参考答案留在平台供对照。应用 Key 只用于本次授权，核对阶段不调用模型。
    </Typography.Paragraph>
    <ErrorBox error={error} />
    {notice && <Alert type="success" showIcon message={notice} className="eval-notice" />}
    {busy !== 'execute' && <form className="eval-actions" onSubmit={e => { e.preventDefault(); void preview(); }}>
      <Input.Password aria-label="应用 Key" placeholder="输入本团队的应用 Key" autoComplete="off" visibilityToggle={false}
        className="eval-key" value={key} disabled={!!busy} onChange={e => { setKey(e.target.value); setPlan(undefined); setService(undefined); }} />
      <Button htmlType="submit" disabled={!key.trim()} loading={busy === 'preview'}>核对授权和版本</Button>
    </form>}
    {plan && <div className="eval-details">
      <Typography.Paragraph>应用 <Typography.Text code>{plan.app_id}</Typography.Text> · 生效版本 <Typography.Text code>{plan.target_revision}</Typography.Text> · {plan.sample_count} 条样本</Typography.Paragraph>
      <div className="eval-actions">
        <Select aria-label="评测服务" placeholder="选择获准服务" className="eval-key" value={service?.id} disabled={!!busy}
          options={plan.services.map(s => ({ value: s.id, label: s.name + ' · ' + s.id + ' · ' + s.algorithm }))}
          onChange={id => setService(plan.services.find(s => s.id === id))} />
        {busy === 'execute' ? <Space wrap>
          <Typography.Text role="status">正在逐条执行</Typography.Text>
          <Button danger onClick={cancel} loading={canceling}>取消本次运行</Button>
        </Space> : <Button type="primary" disabled={!service} onClick={() => setConfirm(true)}>开始评测</Button>}
      </div>
      {busy === 'execute' && <Typography.Paragraph type="secondary">离开本页会中断请求。已提交的尝试仍可能产生用量。</Typography.Paragraph>}
    </div>}
    <Modal title="确认执行评测？" open={confirm && !!plan && !!service} onCancel={() => setConfirm(false)}
      okText="确认并执行" cancelText="返回核对" onOk={execute}>
      {plan && service && <>
        <p>使用 {service.name}（{service.id}）的 {plan.target_revision} 版本，逐条发送 {plan.sample_count} 条输入。</p>
        <p>每条最多 {service.max_calls} 次上游调用，可能消耗应用额度。平台会保存可见回答，供团队成员查阅。遇到错误将停止后续样本。</p>
      </>}
    </Modal>
  </Card>;
}
