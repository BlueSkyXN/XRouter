import React, { useEffect, useState } from 'react';
import { createRoot } from 'react-dom/client';
import { BrowserRouter, Link, Route, Routes, useLocation } from 'react-router-dom';
import { Alert, App as AntApp, Button, Card, ConfigProvider, Drawer, Empty, Form, Grid, Input, Layout, Menu, Result, Space, Spin, Table, Tag, Typography } from 'antd';
import zhCN from 'antd/locale/zh_CN';
import { api, APIError, consoleMode } from './api';
import './style.css';
import { Row, Identity, useData, ErrorBox, Page } from './shared';
import { Resources } from './Management';
import { Grants } from './Grants';
import { Runtime } from './Runtime';
import { Plan } from './Plan';
import { Upstreams } from './Upstreams';
import { Keys } from './Keys';
import { Audit } from './Audit';
import { Usage } from './Usage';
import { Evaluations } from './Evaluations';
import { Calls } from './Calls';
import { ConsoleOverview } from './ConsoleOverview';
import { CoreResources } from './CoreResources';

const { Title, Text, Paragraph } = Typography;

function Login({ onLogin }: { onLogin: (u: Identity) => void }) {
  const [error, setError] = useState(''); const [busy, setBusy] = useState(false);
  return <div className="login"><Card><div className="wordmark">XROUTER <span>{consoleMode ? 'CONSOLE' : 'PLATFORM'}</span></div><Title level={2}>登录{consoleMode ? '调度控制台' : '模型服务平台'}</Title><Paragraph type="secondary">{consoleMode ? '使用独立 Console 密码；无需向浏览器提供 Core Admin Key。' : '管理团队的模型服务、应用授权与调用消耗。'}</Paragraph><ErrorBox error={error}/><Form layout="vertical" onFinish={async values => { setBusy(true); setError(''); try { const u = await api<Identity>('/login', 'POST', values); onLogin(consoleMode ? { id: 'console', username: 'Console', role: 'admin' } : u); } catch (e) { setError(String(e)); } finally { setBusy(false); } }}>{!consoleMode && <Form.Item name="username" label="用户名" rules={[{ required: true }]}><Input autoComplete="username" /></Form.Item>}<Form.Item name="password" label="密码" rules={[{ required: true }]}><Input.Password autoComplete="current-password" /></Form.Item><Button block type="primary" htmlType="submit" loading={busy}>登录</Button></Form></Card></div>;
}
function Secrets() {
  const { modal } = AntApp.useApp();
  const state = useData('/secrets');
  const runtime = useData(consoleMode ? '/runtime/status' : null);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [form] = Form.useForm();
  const readOnly = consoleMode && (runtime.data.mode !== 'standalone' || !!runtime.error);
  async function mutate(id?: string) {
    if (readOnly || busy) return;
    setBusy(true); setError('');
    try {
      if (id) await api('/secrets/' + encodeURIComponent(id), 'DELETE');
      else { await api('/secrets', 'POST', { value: form.getFieldValue('value') }); form.resetFields(); }
      await state.reload();
    } catch (e) { setError(String(e)); } finally { setBusy(false); }
  }
  return <Page title="上游凭据" description="凭据加密保存在 Core。复制版本 ID 到账号的 credential_ref.secret，发布后新请求使用该版本。">
    <ErrorBox error={error || state.error || runtime.error}/>
    {readOnly ? <Alert type="info" message="Console 只读，请在 Platform 管理凭据。"/> :
      <Card><Form form={form} layout="inline" disabled={busy} onFinish={() => mutate()}>
        <Form.Item name="value" label="上游 Key" rules={[{ required: true, whitespace: true }]}><Input.Password autoComplete="off"/></Form.Item>
        <Button type="primary" loading={busy} htmlType="submit">创建凭据版本</Button>
      </Form></Card>}
    <Button className="section" disabled={busy} onClick={state.reload}>刷新凭据</Button>
    <Table<Row> rowKey="id" loading={state.loading} dataSource={state.data.data ?? []} scroll={{ x: 660 }} columns={[
      { title: '版本 ID', dataIndex: 'id', render: value => <Text code copyable>{value}</Text> },
      { title: '创建时间', dataIndex: 'created_at' },
      { title: '操作', render: (_, row) => !readOnly && <Button danger disabled={busy} onClick={() => modal.confirm({
        title: '删除凭据版本 ' + row.id + '？', okText: '删除版本', okButtonProps: { danger: true },
        content: 'Core 将拒绝删除生效或保留版本引用的凭据。请先核对尚未发布的草稿，删除后无法恢复。', onOk: () => mutate(row.id),
      })}>删除版本</Button> },
    ]}/>
  </Page>;
}

function App() {
  const [user, setUser] = useState<Identity>();
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [open, setOpen] = useState(false);
  const screens = Grid.useBreakpoint();
  const location = useLocation();
  useEffect(() => {
    let active = true;
    api<Identity>(consoleMode ? '/runtime/status' : '/me')
      .then(u => { if (active) setUser(consoleMode ? { id: 'console', username: 'Console', role: 'admin' } : u); })
      .catch(e => { if (active && (!(e instanceof APIError) || e.status !== 401)) setError(String(e)); })
      .finally(() => { if (active) setLoading(false); });
    return () => { active = false; };
  }, []);
  if (loading) return <div className="login"><Spin/></div>;
  if (!user) return <><ErrorBox error={error}/><Login onLogin={u => { setUser(u); setError(''); }}/></>;
  const admin = user.role === 'admin';
  const manager = admin || user.role === 'team_admin';
  type Entry = [string, string, React.ReactNode, boolean?];
  const pages: Entry[] = consoleMode ? [
    ['/', '运行概览', <ConsoleOverview/>], ['/calls', '调用检索', <Calls/>], ['/resources', '生效资源目录', <CoreResources/>],
  ] : [
    ['/', '调用与消耗', <Usage key={location.search}/>],
    ['/services', '模型服务', <Resources kind="services" user={user}/>],
    ['/apps', '应用', <Resources kind="apps" user={user}/>],
    ['/keys', 'API Keys', <Keys/>], ['/evaluations', '批量评测', <Evaluations/>],
    ['/teams', '团队', <Resources kind="teams" user={user}/>, manager],
    ['/projects', '项目', <Resources kind="projects" user={user}/>, manager],
    ['/grants', '成员与授权', <Grants admin={admin}/>, manager],
    ['/users', '用户', <Resources kind="users" user={user}/>, admin],
    ['/audit', '操作审计', <Audit/>, admin],
  ];
  pages.push(['/runtime', '配置与发布', <Runtime/>, admin], ['/plan', '路由试算', <Plan/>, admin],
    ['/secrets', '上游凭据', <Secrets/>, admin], ['/upstreams', '上游资源', <Upstreams/>, admin]);
  const menu = <>
    <div className="brand"><strong>XRouter</strong><span>{consoleMode ? 'CONSOLE' : 'PLATFORM'}</span></div>
    <Menu selectedKeys={[location.pathname]} onClick={() => setOpen(false)} items={pages.filter(([, , , allowed]) => allowed !== false)
      .map(([key, label]) => ({ key, label: <Link to={key}>{label}</Link> }))}/>
    <div className="sidebar-note">{consoleMode ? '模型调度与运行诊断' : '团队模型服务与用量治理'}</div>
  </>;
  return <Layout className="shell">
    {screens.lg ? <Layout.Sider width={228} theme="light">{menu}</Layout.Sider> :
      <Drawer open={open} title="导航" onClose={() => setOpen(false)} placement="left" width={270} styles={{ body: { padding: 0 } }}>{menu}</Drawer>}
    <Layout>
      <Layout.Header className="topbar">
        {!screens.lg && <Button aria-expanded={open} onClick={() => setOpen(true)}>导航</Button>}
        <Text type="secondary">{consoleMode ? '调度控制台' : '模型服务平台'}</Text>
        <Space><Tag>{user.role}</Tag><Text ellipsis style={{ maxWidth: screens.lg ? 260 : 95 }}>{user.username}</Text>
          <Button onClick={async () => {
            try { await api('/logout', 'POST', {}); setUser(undefined); setError(''); setOpen(false); }
            catch (e) { setError(String(e)); }
          }}>退出</Button>
        </Space>
      </Layout.Header>
      <Layout.Content className="content">
        <ErrorBox error={error}/>
        <Routes>
          {pages.map(([path, label, element, allowed]) => <Route key={path} path={path}
            element={allowed === false ? <Result status="403" title={'无权访问' + label} extra={<Link to="/">返回首页</Link>}/> : <React.Fragment key={path}>{element}</React.Fragment>}/>)}
          <Route path="*" element={<Empty description="页面不存在"/>}/>
        </Routes>
      </Layout.Content>
    </Layout>
  </Layout>;
}
createRoot(document.getElementById('root')!).render(<React.StrictMode><ConfigProvider locale={zhCN} theme={{token:{colorPrimary:'#235b4f',borderRadius:6,fontFamily:'Inter, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif',colorBgLayout:'#f5f6f4'}}}><AntApp><BrowserRouter basename={consoleMode?'/console':undefined}><App/></BrowserRouter></AntApp></ConfigProvider></React.StrictMode>);
