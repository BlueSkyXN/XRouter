import { useState } from 'react';
import { App, Button, Card, Empty, Select, Space, Table, Tag } from 'antd';
import { api } from './api';
import { effectiveServices, options } from './resourceInput';
import { ErrorBox, Page, Row, useData } from './shared';

function Relation({ title, path, scope, rows, choices, loading, writable, refresh }: {
  title: string; path: '/memberships' | '/grants'; scope: Row; rows: Row[]; choices: Row[];
  loading: boolean; writable: boolean; refresh: () => Promise<void>;
}) {
  const { modal, message } = App.useApp();
  const [id, setID] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const membership = path === '/memberships';
  const field = membership ? 'user_id' : 'service_id';
  const action = membership ? '添加成员' : '授予服务';
  const remove = membership ? '移出团队' : '撤销授权';
  const existing = new Set(rows.map(row => row[field]));
  const available = choices.filter(row => !existing.has(row.id));
  async function submit(value: string, revoke: boolean) {
    setBusy(true); setError('');
    try {
      await api(path, 'POST', { ...scope, [field]: value, remove: revoke });
      setID(undefined); message.success('已提交' + title + '变更'); await refresh();
    } catch (e) { setError(String(e)); } finally { setBusy(false); }
  }
  return <Card title={title} className="section" size="small">
    <ErrorBox error={error}/>
    {writable && <Space wrap>
      <Select className="app-select" aria-label={title + '选择'} showSearch optionFilterProp="label" disabled={busy || loading}
        placeholder={membership ? '选择有效用户' : '选择可授权服务'} options={options(available)} value={id} onChange={setID}/>
      <Button type="primary" disabled={loading || !id || !available.some(row => row.id === id)}
        loading={busy} onClick={() => id && submit(id, false)}>{action}</Button>
    </Space>}
    <Table<Row> size="small" rowKey={field} dataSource={rows} loading={loading} scroll={{ x: 520 }} columns={[
      ...(membership ? [{ title: '用户', dataIndex: 'username' }] : []),
      { title: membership ? '用户 ID' : '服务 ID', dataIndex: field },
      { title: '状态', render: (_, row) => membership ? row.enabled ? '启用' : '停用' : row.effective === true ? '有效' : <Tag color="orange">未生效</Tag> },
      ...(writable ? [{ title: '操作', render: (_: unknown, row: Row) =>
        <Button danger size="small" disabled={loading || busy} onClick={() => modal.confirm({
          title: remove + '？', content: title + ' · ' + row[field] + ' · ' + (scope.team_id || scope.app_id),
          okText: remove, okButtonProps: { danger: true }, onOk: () => submit(row[field], true),
        })}>{remove}</Button> }] : []),
    ]}/>
  </Card>;
}

export function Grants({ admin }: { admin: boolean }) {
  const teams = useData('/teams');
  const projects = useData('/projects');
  const apps = useData('/apps');
  const services = useData('/services');
  const users = useData(admin ? '/users' : null);
  const [teamID, setTeamID] = useState<string>();
  const [appID, setAppID] = useState<string>();
  const team = teams.data.data?.find((r: Row) => r.id === teamID);
  const projectIDs = new Set((projects.data.data ?? []).filter((r: Row) => r.team_id === team?.id).map((r: Row) => r.id));
  const choices = (apps.data.data ?? []).filter((r: Row) => projectIDs.has(r.project_id));
  const app = choices.find((r: Row) => r.id === appID);
  const members = useData(team ? '/memberships?team_id=' + encodeURIComponent(team.id) : null);
  const teamGrants = useData(team ? '/grants?team_id=' + encodeURIComponent(team.id) : null);
  const appGrants = useData(app ? '/grants?app_id=' + encodeURIComponent(app.id) : null);
  const all = [teams, projects, apps, services, users, members, teamGrants, appGrants];
  const list: Row[] = services.data.data ?? [];
  const teamRows = teamGrants.data.data ?? [];
  return <Page title="成员与服务授权" description={admin ? '先选择团队，添加成员并授予团队服务，再为团队内的应用授权。' : '查看本团队成员与服务范围，为应用授予或撤销服务。成员关系和团队授权由平台管理员管理。'}>
    <Space wrap className="toolbar">
      <Select className="app-select" aria-label="选择团队" showSearch optionFilterProp="label" loading={teams.loading}
        placeholder="选择团队" value={team?.id} options={options(teams.data.data)} onChange={id => { setTeamID(id); setAppID(undefined); }}/>
      <Button onClick={() => void Promise.all(all.map(source => source.reload()))}>刷新授权</Button>
    </Space>
    <ErrorBox error={all.find(source => source.error)?.error ?? ''}/>
    {!team ? <Empty description="选择有管理权限的团队"/> : <>
      <Relation key={'member:' + team.id} title="团队成员" path="/memberships" scope={{ team_id: team.id }}
        writable={admin && !members.error} choices={(users.data.data ?? []).filter((r: Row) => r.enabled)} loading={members.loading}
        rows={members.data.data ?? []} refresh={members.reload}/>
      <Relation key={'team:' + team.id} title="团队服务授权" path="/grants" scope={{ team_id: team.id }}
        writable={admin && !teamGrants.error} choices={list.filter(r => r.enabled)} loading={teamGrants.loading}
        rows={teamRows} refresh={async () => { await teamGrants.reload(); await appGrants.reload(); }}/>
      <Select className="app-select" aria-label="选择应用" showSearch optionFilterProp="label" loading={apps.loading || projects.loading}
        value={app?.id} placeholder="选择团队内的应用" options={options(choices)} onChange={setAppID}/>
      {app && <Relation key={'app:' + app.id} title="应用服务授权" path="/grants" scope={{ app_id: app.id }}
        writable={!appGrants.error} choices={effectiveServices(list, teamRows)} loading={appGrants.loading || teamGrants.loading}
        rows={appGrants.data.data ?? []} refresh={appGrants.reload}/>}
    </>}
  </Page>;
}
