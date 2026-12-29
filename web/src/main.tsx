import React, { useEffect, useState } from 'react';
import { createRoot } from 'react-dom/client';
import { BrowserRouter, Link, Route, Routes, useLocation } from 'react-router-dom';
import { App as AntApp, Button, Card, ConfigProvider, Empty, Form, Input, InputNumber, Layout, Menu, Modal, Select, Space, Spin, Switch, Table, Tag, Typography } from 'antd';
import zhCN from 'antd/locale/zh_CN';
import { api, consoleMode } from './api';
import './style.css';
import { Row, Identity, useData, ErrorBox, JSONView, Page } from './shared';
import { Runtime } from './Runtime';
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
const resourceFields: Record<string, string[]> = { users: ['username', 'password', 'role'], teams: ['name', 'quota', 'max_inflight'], projects: ['name', 'team_id', 'quota', 'max_inflight'], apps: ['name', 'project_id', 'owner_id', 'quota', 'max_inflight'], services: ['id', 'name', 'route_id', 'targets', 'max_calls'] };
const labels: Record<string, string> = { users: '用户', teams: '团队', projects: '项目', apps: '应用', services: '模型服务', name: '名称', id: '服务 ID', username: '用户名', password: '初始密码（至少 12 字符）', role: '角色', quota: '月度软 Token 配额（留空不附加限制）', team_id: '团队 ID', project_id: '项目 ID', owner_id: '负责人用户 ID', route_id: 'Core Route ID', targets: '允许的 Target（逗号分隔）', max_calls: '请求最多调用次数', max_inflight: '并发上限' };
function Resources({ kind, user }: { kind: string; user: Identity }) {
  const { message } = AntApp.useApp();
  const state = useData('/' + kind); const [open, setOpen] = useState(false); const [busy, setBusy] = useState(false); const [error, setError] = useState(''); const [form] = Form.useForm();
  const manage = user.role === 'admin' || (user.role === 'team_admin' && ['projects','apps'].includes(kind));
  const cols = ['id', ...(kind === 'users' ? ['username','role'] : ['name']), ...(kind === 'apps' ? ['project_id','owner_id'] : kind === 'services' ? ['route_id'] : [])].map(k => ({ title: labels[k] ?? k, dataIndex: k, ellipsis: true }));
  return <Page title={labels[kind]} description={kind === 'services' ? '服务是稳定的公开入口。创建后还需授权，并将配置发布到 Core。' : '权限在后端执行；停用资源会拒绝新请求，不中断已开始的调用。'}><Space className="toolbar"><Button onClick={state.reload}>刷新</Button>{manage && <Button type="primary" onClick={() => setOpen(true)}>新增{labels[kind]}</Button>}</Space><ErrorBox error={state.error}/><Table<Row> loading={state.loading} rowKey="id" dataSource={state.data.data ?? []} columns={[...cols, { title: '状态', dataIndex: 'enabled', render: (v, r) => manage ? <Switch checked={Boolean(v)} onChange={async enabled => { try { await api(`/${kind}/${encodeURIComponent(r.id)}`, 'PATCH', { enabled }); await state.reload(); } catch (e) { message.error(String(e)); } }} /> : <Tag>{v ? '启用' : '停用'}</Tag> }]} scroll={{ x: 700 }}/><Modal title={`新增${labels[kind]}`} open={open} onCancel={() => setOpen(false)} onOk={() => form.submit()} confirmLoading={busy} destroyOnHidden><ErrorBox error={error}/><Form form={form} layout="vertical" initialValues={{ role: 'member', max_calls: 32, max_inflight: 10 }} onFinish={async values => { setBusy(true); setError(''); try { const input = { ...values }; if (kind === 'services') input.targets = String(values.targets).split(',').map(x => x.trim()).filter(Boolean); await api('/' + kind, 'POST', input); setOpen(false); form.resetFields(); await state.reload(); } catch (e) { setError(String(e)); } finally { setBusy(false); } }}>{resourceFields[kind].map(field => <Form.Item key={field} name={field} label={labels[field]} rules={[{ required: !['quota','owner_id'].includes(field) }]}>{field === 'role' ? <Select options={['admin','team_admin','member'].map(value => ({ value, label: value }))}/> : ['quota','max_calls','max_inflight'].includes(field) ? <InputNumber min={0} style={{ width: '100%' }}/> : field === 'password' ? <Input.Password/> : <Input/>}</Form.Item>)}</Form></Modal></Page>;
}
function Grants() {
  const { message } = AntApp.useApp();
  const [error, setError] = useState('');
  return <Page title="成员与服务授权" description="先将用户加入团队，再授权团队服务，最后授权应用。应用权限不能超过团队。"><ErrorBox error={error}/><div className="two-col">{[{ title: '团队成员', path: '/memberships', fields: ['user_id','team_id'] }, { title: '服务授权', path: '/grants', fields: ['team_id','app_id','service_id'] }].map(item => <Card title={item.title} key={item.path}><Form layout="vertical" onFinish={async input => { try { await api(item.path, 'POST', input); message.success('已更新'); setError(''); } catch (e) { setError(String(e)); } }}>{item.fields.map(field => <Form.Item key={field} name={field} label={field}><Input/></Form.Item>)}{item.path === '/grants' && <Paragraph type="secondary">团队 ID 与应用 ID 只填写其中一个。</Paragraph>}<Form.Item name="remove" valuePropName="checked" label="撤销关系"><Switch/></Form.Item><Button type="primary" htmlType="submit">保存</Button></Form></Card>)}</div></Page>;
}
function Secrets() {
  const state=useData('/secrets');const runtime=useData(consoleMode?'/runtime/status':'/runtime');const readOnly=consoleMode&&runtime.data.mode!=='standalone';const [error,setError]=useState('');const [form]=Form.useForm();
  return <Page title="上游凭据" description="凭据加密保存在 Core，配置只引用凭据版本。这里不会读取或显示已保存的明文。"><ErrorBox error={error||state.error}/><Card><Form form={form} layout="inline" onFinish={async input=>{try{await api('/secrets','POST',input);form.resetFields();await state.reload();setError('');}catch(e){setError(String(e));}}}><Form.Item name="value" label="上游 Key" rules={[{required:true}]}><Input.Password autoComplete="off"/></Form.Item><Button type="primary" htmlType="submit" disabled={readOnly}>创建凭据版本</Button></Form></Card><Table<Row> rowKey="id" loading={state.loading} dataSource={state.data.data??[]} columns={[{title:'配置引用（credential_ref.secret）',dataIndex:'id',render:v=><Text code copyable>{v}</Text>},{title:'创建时间',dataIndex:'created_at'}]}/></Page>;
}
function Plan() {
  const [text,setText]=useState('{\n  "model": "xrouter/auto",\n  "kind": "chat",\n  "body": {"messages": [{"role": "user", "content": "解释这段代码"}]}\n}');const [result,setResult]=useState<Row>();const [error,setError]=useState('');const [busy,setBusy]=useState(false);
  return <Page title="路由试算" description="静态 Plan 不调用上游模型；这里展示当前 Core 的解释，不在前端重新评分。"><ErrorBox error={error}/><div className="two-col"><Card title="请求"><Input.TextArea aria-label="计划请求 JSON" rows={14} value={text} onChange={e=>setText(e.target.value)}/><Button className="section" type="primary" loading={busy} onClick={async()=>{setBusy(true);try{setResult(await api<Row>('/plan','POST',JSON.parse(text)));setError('');}catch(e){setError(String(e));}finally{setBusy(false);}}}>生成计划</Button></Card><Card title="解释与计划">{result?<JSONView value={result}/>:<Empty description="提交请求以查看实际计划"/>}</Card></div></Page>;
}
function App() {
  const [user,setUser]=useState<Identity>();const [loading,setLoading]=useState(true);const location=useLocation();
  useEffect(()=>{api<Identity>(consoleMode?'/runtime/status':'/me').then(u=>setUser(consoleMode?{id:'console',username:'Console',role:'admin'}:u)).catch(()=>{}).finally(()=>setLoading(false));},[]);
  if(loading)return <div className="login"><Spin/></div>;if(!user)return <Login onLogin={setUser}/>;
  const admin=user.role==='admin';const navigation=consoleMode?[['/','运行概览'],['/calls','调用检索'],['/resources','生效资源目录'],['/runtime','配置与发布'],['/plan','路由试算'],['/secrets','上游凭据'],['/upstreams','上游资源']]:[['/','调用与消耗'],['/services','模型服务'],['/apps','应用'],['/keys','API Keys'],['/evaluations','批量评测'],...(!admin&&user.role!=='team_admin'?[]:[['/teams','团队'],['/projects','项目'],['/grants','成员与授权']]),...(admin?[['/users','用户'],['/runtime','配置与发布'],['/secrets','上游凭据'],['/upstreams','上游资源'],['/plan','路由试算'],['/audit','操作审计']]:[])];
  return <Layout className="shell">
    <Layout.Sider breakpoint="lg" collapsedWidth="0" width={228} theme="light"><div className="brand"><strong>XRouter</strong><span>{consoleMode?'CONSOLE':'PLATFORM'}</span></div>
      <Menu selectedKeys={[location.pathname]} items={navigation.map(([key,label])=>({key,label:<Link to={key}>{label}</Link>}))}/>
      <div className="sidebar-note">{consoleMode?'模型调度与运行诊断':'团队模型服务与用量治理'}<br/>不提供向量、文生图或内容合规。</div>
    </Layout.Sider>
    <Layout><Layout.Header className="topbar"><Text type="secondary">{consoleMode?'独立调度控制台':'模型服务平台'}</Text><Space><Tag>{user.role}</Tag><Text>{user.username}</Text><Button onClick={async()=>{await api('/logout','POST',{});setUser(undefined);}}>退出</Button></Space></Layout.Header>
      <Layout.Content className="content"><Routes>
        <Route path="/" element={consoleMode ? <ConsoleOverview/> : <Usage/>}/>
        {consoleMode ? <><Route path="/calls" element={<Calls/>}/><Route path="/resources" element={<CoreResources/>}/></> : <>
          {['users','teams','projects','apps','services'].map(kind=><Route key={kind} path={'/'+kind} element={<Resources kind={kind} user={user}/>}/>)}
          <Route path="/keys" element={<Keys/>}/><Route path="/evaluations" element={<Evaluations/>}/><Route path="/grants" element={<Grants/>}/><Route path="/audit" element={<Audit/>}/>
        </>}
        <Route path="/runtime" element={<Runtime/>}/><Route path="/secrets" element={<Secrets/>}/><Route path="/upstreams" element={<Upstreams/>}/><Route path="/plan" element={<Plan/>}/>
        <Route path="*" element={<Empty description="页面不存在"/>}/>
      </Routes></Layout.Content>
    </Layout>
  </Layout>;
}
createRoot(document.getElementById('root')!).render(<React.StrictMode><ConfigProvider locale={zhCN} theme={{token:{colorPrimary:'#235b4f',borderRadius:6,fontFamily:'Inter, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif',colorBgLayout:'#f5f6f4'}}}><AntApp><BrowserRouter basename={consoleMode?'/console':undefined}><App/></BrowserRouter></AntApp></ConfigProvider></React.StrictMode>);
