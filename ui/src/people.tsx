import { type FormEvent, useMemo, useState } from 'react'
import { renderSVG } from 'uqr'
import { at, call, day, Failure, type Machine, may, type Me, type Project, type Registry, type Role, type Secret, type User, useData, type Volume } from './api'
import { Changes } from './garden'
import { Badge, Field, FormDialog, Notice, Once, Page, Section, Table, useAction, useConfirm } from './parts'

// secretOf reads an invitation like "homegrown login hgi1.…".
function secretOf(text: string): string {
  const body = text.match(/hgi1\.([\w-]+)/)?.[1]
  try {
    const s = JSON.parse(atob((body ?? '').replace(/-/g, '+').replace(/_/g, '/'))).s
    if (typeof s === 'string' && s) return s
  } catch { /* told below */ }
  throw new Error('The invitation is not complete. Copy all of it.')
}

export function SignIn({ invitation, onDone }: { invitation?: string; onDone: () => void }) {
  const [invited, setInvited] = useState(!!invitation)
  const [needCode, setNeedCode] = useState(false)
  const a = useAction()
  const send = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    const f = new FormData(e.currentTarget)
    const get = (k: string) => String(f.get(k) ?? '')
    const ok = await a.run(async () => {
      if (invited) {
        if (get('password') !== get('repeat')) throw new Error('The passwords differ.')
        await call('POST', 'accept', { Secret: secretOf(invitation ?? get('invitation')), Password: get('password') })
        return
      }
      try {
        await call('POST', 'login', { Name: get('name').trim(), Password: get('password'), Code: get('code') })
      } catch (e) {
        if (e instanceof Failure && e.need === 'code') setNeedCode(true)
        throw e
      }
    })
    if (ok) onDone()
  }
  return (
    <main className="alone">
      <form onSubmit={send}>
        <h1><img src="/icon.svg" alt="" width="34" height="34" />{invited ? 'Welcome' : 'Sign in'}</h1>
        {invited ? (
          <>
            {!invitation && <Field label="Invitation"><textarea name="invitation" required rows={3} autoFocus /></Field>}
            <Field label="Choose a password" hint="at least 12 characters"><input name="password" type="password" autoComplete="new-password" minLength={12} required autoFocus={!!invitation} /></Field>
            <Field label="Repeat it"><input name="repeat" type="password" autoComplete="new-password" required /></Field>
          </>
        ) : (
          <>
            <Field label="Name"><input name="name" autoComplete="username" required autoFocus autoCapitalize="none" /></Field>
            <Field label="Password"><input name="password" type="password" autoComplete="current-password" required /></Field>
            {needCode && <Field label="Code of your authenticator app"><input name="code" inputMode="numeric" autoComplete="one-time-code" required autoFocus /></Field>}
          </>
        )}
        {a.error && <Notice tone={needCode && a.error.startsWith('enter') ? 'wait' : 'bad'}>{a.error}</Notice>}
        <button className="primary" disabled={a.busy}>{invited ? 'Start' : 'Sign in'}</button>
        <button type="button" className="link" onClick={() => { setInvited(!invited); a.setError('') }}>{invited ? 'I already have a password' : 'I have an invitation'}</button>
      </form>
    </main>
  )
}

const Invitation = ({ text, name }: { text: string; name: string }) => (
  <>
    <Once about={`Send this link to ${name}. It works once, for three days.`} value={location.origin + '/#/invitation/' + text} />
    <Once about="Or this, for the command line:" value={'homegrown login ' + text} />
  </>
)

export function Users() {
  const { data, error, reload } = useData<User[]>('users', 10000)
  const [invite, setInvite] = useState<string | null>()
  const { confirm, dialog } = useConfirm()
  return (
    <Page title="People" actions={<button className="primary" onClick={() => setInvite(null)}>Invite someone</button>}>
      {error && <Notice>{error}</Notice>}
      <Table head={['Name', 'State', 'May do', 'Second factor', '']} empty="Nobody was invited yet." rows={data?.map((u) => ({
        key: u.Name, cells: [
          <span className="strong">{u.Name}</span>, u.Invited ? <Badge tone="wait">invited</Badge> : <Badge tone="good">active</Badge>,
          [u.Operator && 'everything, as an operator', ...Object.entries(u.Projects ?? {}).map(([p, r]) => `${r} in ${p}`)].filter(Boolean).join(', ') || 'nothing yet, add them to a project',
          u.Factor ? 'on' : 'off',
          <><button className="link" onClick={() => setInvite(u.Name)}>New invitation</button> <button className="link bad" onClick={() => confirm({
            title: `Remove ${u.Name}?`, submit: 'Remove', text: 'They are signed out everywhere and leave all projects. Machine tokens that they created still work.',
            action: async () => { await call('DELETE', 'users/' + at(u.Name)); await reload() },
          })}>Remove</button></>,
        ],
      }))} />
      {invite !== undefined && (
        <FormDialog title={invite ? 'New invitation for ' + invite : 'Invite someone'} submit="Create invitation" onClose={() => { setInvite(undefined); void reload() }} action={async (f) => {
          const name = invite ?? String(f.get('name')).trim()
          const text = await call<string>('POST', 'users/' + at(name) + (invite ? '/invitation' : ''), { Operator: f.get('operator') === 'on' })
          return <Invitation text={text} name={name} />
        }}>
          {invite ? <p>With it, {invite} chooses a new password. This also turns off their second factor and signs them out elsewhere.</p> : (
            <>
              <Field label="Name"><input name="name" required autoFocus pattern="[a-z0-9]([a-z0-9\-]*[a-z0-9])?" title="small letters, digits and hyphens" /></Field>
              <label className="check"><input type="checkbox" name="operator" /> Operator: manages servers and people, and may do everything</label>
            </>
          )}
        </FormDialog>
      )}
      {dialog}
    </Page>
  )
}

export function Projects({ me }: { me: Me }) {
  const { data, error, reload } = useData<Project[]>('projects', 10000)
  const [adding, setAdding] = useState(false)
  return (
    <Page title="Projects" actions={me.Operator && <button className="primary" onClick={() => setAdding(true)}>New project</button>}>
      {error && <Notice>{error}</Notice>}
      <Table head={['Project', 'Members', 'Created']} empty="You are not in a project yet. Ask an operator to add you." rows={data?.map((p) => ({
        key: p.Name, cells: [<a className="strong" href={'#/projects/' + at(p.Name)}>{p.Name}</a>, Object.keys(p.Members ?? {}).join(', '), day(p.Created)],
      }))} />
      {adding && (
        <FormDialog title="New project" submit="Create" onClose={() => { setAdding(false); void reload() }} action={async (f) => { await call('POST', 'projects/' + at(String(f.get('name')).trim())) }}>
          <p>Apps reach each other only within a project, and people get roles in it.</p>
          <Field label="Name"><input name="name" required autoFocus pattern="[a-z0-9]([a-z0-9\-]*[a-z0-9])?" title="small letters, digits and hyphens" /></Field>
        </FormDialog>
      )}
    </Page>
  )
}

const roles: [Role, string][] = [['viewer', 'viewer: sees apps and their output'], ['developer', 'developer: also changes apps and secrets'], ['admin', 'admin: also manages members']]

export function ProjectPage({ me, name }: { me: Me; name: string }) {
  const base = 'projects/' + at(name)
  const develops = may(me, name, 'developer'), admin = may(me, name, 'admin')
  const project = useData<Project[]>('projects', 10000)
  const secrets = useData<Secret[]>(base + '/secrets', 5000)
  const registries = useData<Registry[]>(base + '/registries', 10000)
  const volumes = useData<Volume[]>(base + '/volumes', 10000)
  const machines = useData<Machine[]>(admin ? base + '/tokens' : null, 10000)
  const [open, setOpen] = useState<'secret' | 'registry' | 'member' | 'machine'>()
  const { confirm, dialog } = useConfirm()
  const p = project.data?.find((p) => p.Name === name)
  if (project.data && !p) return <Page title={name}><p>This project does not exist, or you are not in it.</p></Page>
  const reload = () => { for (const d of [project, secrets, registries, volumes, machines]) void d.reload() }
  const close = () => { setOpen(undefined); reload() }
  const remove = (title: string, text: string, path: string) => (
    <button className="link bad" onClick={() => confirm({ title, text, submit: 'Remove', action: async () => { await call('DELETE', base + '/' + path); reload() } })}>Remove</button>
  )
  const error = [project, secrets, registries, volumes, machines].find((d) => d.error)?.error
  const add = (kind: typeof open, text: string, allowed: boolean) => allowed && <button onClick={() => setOpen(kind)}>{text}</button>
  return (
    <Page title={name} actions={admin && <button className="danger" onClick={() => confirm({
      title: `Remove the project ${name}?`, submit: 'Remove project', text: 'This only works once its apps and volumes are deleted.',
      action: async () => { await call('DELETE', base); location.hash = '#/projects' },
    })}>Remove</button>}>
      {error && <Notice>{error}</Notice>}
      <Section title="Secrets" about="Passwords and keys for apps. They are stored encrypted, and nobody can read them here again." actions={add('secret', 'Set secret', develops)}>
        <Table head={['Name', 'Used by', 'Changed', '']} empty="There are no secrets." rows={secrets.data?.map((s) => ({
          key: s.Name, cells: [<code>{s.Name}</code>, s.Apps?.join(', '), `${day(s.Changed)} by ${s.By}`, develops && remove(`Remove ${s.Name}?`, 'Its value is lost.', 'secrets/' + at(s.Name))],
        }))} />
      </Section>
      <Section title="Volumes" about="Data that stays when containers are replaced. Each volume is on one server and has no backup yet.">
        <Table head={['App', 'Volumes', 'Server', '']} empty="There are no volumes." rows={volumes.data?.map((v) => ({
          key: v.App, cells: [v.App, v.Names.join(', '), v.Server, v.Used ? 'in use' : develops && remove(`Delete the data of ${v.App}?`, 'The server keeps the files for 7 days, after that they are lost.', 'volumes/' + at(v.App))],
        }))} />
      </Section>
      <Section title="Private images" about="Logins for registries like ghcr.io." actions={add('registry', 'Add login', develops)}>
        <Table head={['Registry', 'User', '']} empty="Only public images can be used." rows={registries.data?.map((r) => ({
          key: r.Host, cells: [<code>{r.Host}</code>, r.User, develops && remove(`Remove the login for ${r.Host}?`, 'Apps with images from there cannot start on other servers any more.', 'registries/' + at(r.Host))],
        }))} />
      </Section>
      <Section title="Members" actions={add('member', 'Add member', admin)}>
        <Table head={['Name', 'Role', '']} empty="Only operators use this project." rows={p && Object.entries(p.Members ?? {}).map(([user, role]) => ({
          key: user, cells: [user, role, admin && remove(`Remove ${user} from ${name}?`, 'They lose access to this project.', 'members/' + at(user))],
        }))} />
      </Section>
      {admin && (
        <Section title="Machine tokens" about="For CI and other programs." actions={add('machine', 'New token', true)}>
          <Table head={['Name', 'Role', 'Valid until', '']} empty="There are no tokens." rows={machines.data?.map((t) => ({
            key: t.Name, cells: [t.Name, t.Role, day(t.Expires), remove(`Remove the token ${t.Name}?`, 'Programs that use it stop working.', 'tokens/' + at(t.Name))],
          }))} />
        </Section>
      )}
      {admin && <Section title="Changes"><Changes path={base + '/audit'} /></Section>}
      {open === 'secret' && (
        <FormDialog title="Set secret" submit="Store" onClose={close} action={async (f) => { await call('PUT', base + '/secrets/' + at(String(f.get('name')).trim()), String(f.get('value'))) }}>
          <Field label="Name"><input name="name" required autoFocus /></Field>
          <Field label="Value" hint="Apps that use it start again with the new value."><textarea name="value" required rows={3} spellCheck={false} /></Field>
        </FormDialog>
      )}
      {open === 'registry' && (
        <FormDialog title="Login for private images" submit="Store" onClose={close} action={async (f) => { await call('PUT', base + '/registries/' + at(String(f.get('host')).trim()), { User: f.get('user'), Password: f.get('password') }) }}>
          <Field label="Registry"><input name="host" required autoFocus placeholder="ghcr.io" /></Field>
          <Field label="User"><input name="user" required autoComplete="off" /></Field>
          <Field label="Password or token"><input name="password" type="password" required autoComplete="off" /></Field>
        </FormDialog>
      )}
      {open === 'member' && (
        <FormDialog title="Add member" submit="Add" onClose={close} action={async (f) => { await call('PUT', base + '/members/' + at(String(f.get('user')).trim()), f.get('role')) }}>
          <Field label="Name" hint="Someone new needs an invitation from an operator first."><input name="user" required autoFocus /></Field>
          <Field label="Role"><select name="role">{roles.map(([r, text]) => <option key={r} value={r}>{text}</option>)}</select></Field>
        </FormDialog>
      )}
      {open === 'machine' && (
        <FormDialog title="New machine token" submit="Create" onClose={close} action={async (f) => {
          const days = Number(f.get('days'))
          const token = await call<string>('POST', base + '/tokens/' + at(String(f.get('name')).trim()), { Role: f.get('role'), Expires: new Date(Date.now() + days * 864e5).toISOString() })
          return <Once about="Store this now, it is not shown again. Programs use it as HOMEGROWN_TOKEN." value={token} />
        }}>
          <Field label="Name"><input name="name" required autoFocus placeholder="ci" /></Field>
          <Field label="Role"><select name="role">{roles.slice(0, 2).map(([r, text]) => <option key={r} value={r}>{text}</option>)}</select></Field>
          <Field label="Valid for days"><input name="days" type="number" min="1" max="365" defaultValue={90} required /></Field>
        </FormDialog>
      )}
      {dialog}
    </Page>
  )
}

export function Account({ me, onChange }: { me: Me; onChange: () => Promise<void> }) {
  const [factor, setFactor] = useState<{ Secret: string; URL: string }>()
  const [open, setOpen] = useState(false)
  const a = useAction()
  const code = useMemo(() => factor && 'data:image/svg+xml;utf8,' + encodeURIComponent(renderSVG(factor.URL)), [factor])
  const field = <Field label="Code that the app shows"><input name="code" inputMode="numeric" autoComplete="one-time-code" required autoFocus /></Field>
  const send = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    const text = String(new FormData(e.currentTarget).get('code'))
    void a.run(async () => { await call('PUT', 'factor', text); setFactor(undefined); await onChange() })
  }
  return (
    <Page title="Your account">
      <Section title="Second factor" about="With it, a stolen password is not enough. You need an authenticator app on your phone."
        actions={!factor && <button onClick={() => setOpen(true)}>{me.Factor ? 'Turn off' : 'Turn on'}</button>}>
        {factor && code ? (
          <form onSubmit={send} className="factor">
            <img src={code} alt="QR code for the authenticator app" width="200" height="200" />
            <div>
              <p>Scan this with your authenticator app, or enter the key: <code>{factor.Secret}</code></p>
              {field}
              {a.error && <Notice>{a.error}</Notice>}
              <button className="primary" disabled={a.busy}>Turn on</button>
            </div>
          </form>
        ) : <p>{me.Factor ? <Badge tone="good">on</Badge> : <Badge tone="off">off</Badge>}</p>}
      </Section>
      <Section title="Command line"><p>Everything here also works with the command <code>homegrown</code>. Sign in with <code>homegrown login {location.hostname}</code></p></Section>
      {open && (
        <FormDialog title={me.Factor ? 'Turn off the second factor' : 'Turn on the second factor'} submit={me.Factor ? 'Turn off' : 'Continue'} onClose={() => setOpen(false)} action={async (f) => {
          if (me.Factor) { await call('DELETE', 'factor', f.get('code')); await onChange() } else setFactor(await call<{ Secret: string; URL: string }>('POST', 'factor', f.get('password')))
        }}>
          {me.Factor ? field : <Field label="Your password"><input name="password" type="password" autoComplete="current-password" required autoFocus /></Field>}
        </FormDialog>
      )}
    </Page>
  )
}
