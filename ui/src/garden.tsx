import { useState } from 'react'
import { at, call, type Change, type Node, size, type Status, time, useData } from './api'
import { Badge, Field, FormDialog, Notice, Once, Page, Section, Table, type Tone, useAction, useConfirm } from './parts'

function state(n: Node, st: Status): [Tone, string] {
  if (!n.Alive) return ['bad', 'away']
  if (st.Reboot?.Node === n.ID) return ['wait', 'restarting']
  if (n.Report.Runtime) return ['bad', 'cannot run containers']
  if (n.Report.DiskFreeMB && n.Report.DiskFreeMB < 2048) return ['bad', 'disk almost full']
  if (n.Report.RebootRequired) return ['wait', 'restarts for updates soon']
  return ['good', 'ok']
}

const role = (n: Node, st: Status) => (n.ID === st.Leader ? 'leads' : n.Voter ? 'takes part' : n.Learner ? 'preparing' : '')

function Safety({ st }: { st: Status }) {
  const voters = st.Nodes.filter((n) => n.Voter)
  const alive = voters.filter((n) => n.Alive).length
  const spare = alive - (Math.floor(voters.length / 2) + 1)
  if (spare < 0) return <Notice>Too few servers of the control plane work. Apps keep running, but nothing can be changed.</Notice>
  if (spare > 0) return <Notice tone="good">The garden survives losing {spare === 1 ? 'any one server' : `any ${spare} servers`}. Volumes are the exception: each is on one server.</Notice>
  return <Notice tone="wait">{st.Nodes.length < 3 ? 'The garden does not survive losing a server. It needs at least 3 servers for that.' : 'The garden does not survive losing another server at the moment.'}</Notice>
}

export function Servers() {
  const { data: st, error, reload } = useData<Status>('status')
  const [dialogue, setDialogue] = useState<'add' | 'settings'>()
  const { confirm, dialog } = useConfirm()
  const gate = useAction()
  const close = () => { setDialogue(undefined); void reload() }
  return (
    <Page title="Servers" actions={<><button onClick={() => setDialogue('settings')} disabled={!st}>Settings</button><button className="primary" onClick={() => setDialogue('add')}>Add server</button></>}>
      {error && <Notice>{error}</Notice>}
      {gate.error && <Notice>{gate.error}</Notice>}
      {st && <Safety st={st} />}
      <Table head={['Server', 'State', 'Control plane', 'Machine', 'Internet', '']} empty="" rows={st?.Nodes.map((n) => {
        const [tone, text] = state(n, st)
        const problem = n.Report.Runtime || (n.Gateway && n.Report.Gateway?.Problem)
        return {
          key: n.Name, cells: [
            <><span className="strong name">{n.Name}</span><div className="small">{n.Site}</div></>, <><Badge tone={tone}>{text}</Badge>{problem && <div className="small">{problem}</div>}</>, role(n, st),
            <span className="small">{n.Report.OS}<br />{size(n.Report.MemoryMB)} memory{n.Report.DiskFreeMB ? `, ${size(n.Report.DiskFreeMB)} disk free` : ''}<br />Homegrown {n.Report.Version}, {n.Report.Arch}</span>,
            <button className="link" disabled={gate.busy} onClick={() => (n.Gateway ? confirm({
              title: `Turn off the gateway ${n.Name}?`, submit: 'Turn off', text: 'Traffic from the internet that goes to this server does not reach any app then.', action: async () => { await call('DELETE', 'gateways/' + at(n.Name)); await reload() },
            }) : void gate.run(async () => { await call('PUT', 'gateways/' + at(n.Name)); await reload() }))}>{n.Gateway ? 'gateway, turn off' : 'make it a gateway'}</button>,
            <button className="link bad" onClick={() => confirm({
              title: `Remove ${n.Name}?`, submit: 'Remove server', text: 'Its containers start on other servers. To use the server again, run “homegrown reset” on it first.',
              action: async () => { await call('DELETE', 'nodes/' + at(n.Name)); await reload() },
            })}>Remove</button>,
          ],
        }
      })} />
      <p className="about">Gateways accept traffic from the internet on ports 80 and 443. Certificates come from Let’s Encrypt. By using a gateway you accept its <a href="https://letsencrypt.org/repository/" target="_blank" rel="noreferrer">terms</a>.</p>
      {dialogue === 'add' && (
        <FormDialog title="Add server" submit="Create token" onClose={close} action={async () => <Once about="Install Homegrown on the new server, then run this there within one hour. It works once." value={'homegrown join ' + (await call<string>('POST', 'tokens'))} />}>
          <p>A new server joins with a token. It can be anywhere, also behind a router at home.</p>
        </FormDialog>
      )}
      {dialogue === 'settings' && st && (
        <FormDialog title="Settings" submit="Save" onClose={close} action={async (f) => {
          const w = String(f.get('window')).trim(), d = String(f.get('domain')).trim()
          if (w !== st.Settings.Window) await call('PUT', 'window', w)
          if (d !== (st.Settings.Domain ?? '')) await call('PUT', 'domain', d)
        }}>
          <Field label="When servers may restart for updates" hint="in UTC, for example 02:00-05:00, always or never. Only one server restarts at a time."><input name="window" required defaultValue={st.Settings.Window} /></Field>
          <Field label="Domain of the garden" hint="where people sign in. Its DNS record must lead to a gateway."><input name="domain" defaultValue={st.Settings.Domain} placeholder="cloud.example.com" /></Field>
        </FormDialog>
      )}
      {dialog}
    </Page>
  )
}

export function Changes({ path }: { path: string }) {
  const [limit, setLimit] = useState(50)
  const { data, error } = useData<Change[]>(`${path}?limit=${limit}`, 10000)
  return (
    <>
      {error && <Notice>{error}</Notice>}
      <Table head={['When', 'Who', 'What', 'Target', 'Project']} empty="Nothing was changed yet." rows={data?.map((c, i) => ({ key: c.At + i, cells: [time(c.At), c.By, c.Action, c.Target, c.Project] }))} />
      {data?.length === limit && <button onClick={() => setLimit(limit * 4)}>Show more</button>}
    </>
  )
}

export const Audit = ({ path }: { path: string }) => <Page title="Changes"><Section title="Who changed what"><Changes path={path} /></Section></Page>
