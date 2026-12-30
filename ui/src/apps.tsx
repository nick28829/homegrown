import { type ReactNode, useEffect, useRef, useState } from 'react'
import { type App, at, call, type Container, isSet, may, type Me, size, type Spec, time, useData } from './api'
import { Badge, Field, FormDialog, Notice, Page, Section, Table, type Tone, useAction, useConfirm } from './parts'

const byName = (a: App, b: App) => (a.Project + '/' + a.Name).localeCompare(b.Project + '/' + b.Name)

function health(a: App): [Tone, string] {
  if (a.Schedule) {
    const last = a.State.Runs?.[0]
    if (a.State.Message) return ['wait', 'waiting']
    if (!last) return ['off', 'has not run yet']
    if (!isSet(last.Ended)) return ['wait', 'running']
    return last.OK ? ['good', 'last run worked'] : ['bad', 'last run failed']
  }
  const ready = a.Containers?.filter((c) => c.Ready).length ?? 0
  const text = `${ready} of ${a.Replicas} ready`
  if (a.State.Failed) return ['bad', ready >= a.Replicas ? 'new version failed' : text]
  if (a.Routes?.some((r) => !r.Ready)) return ['wait', ready >= a.Replicas ? 'domain not ready' : text]
  return [ready >= a.Replicas ? 'good' : ready > 0 || !a.State.Message ? 'wait' : 'bad', text]
}

const Health = ({ app }: { app: App }) => { const [tone, text] = health(app); return <Badge tone={tone}>{text}</Badge> }

export function Apps({ me }: { me: Me }) {
  const { data, error, reload } = useData<App[]>('apps')
  const [adding, setAdding] = useState(false)
  const projects = useData<{ Name: string }[]>('projects', 30000)
  const mine = projects.data?.map((p) => p.Name).filter((p) => may(me, p, 'developer')) ?? []
  return (
    <Page title="Apps" actions={mine.length > 0 && <button className="primary" onClick={() => setAdding(true)}>New app</button>}>
      {error && <Notice>{error}</Notice>}
      <Table head={['App', 'Project', 'State', 'Image', 'Reached at']} empty="Nothing runs here yet. An app is a container image that Homegrown keeps running, or runs on a schedule."
        rows={data?.toSorted(byName).map((a) => ({
          key: a.Project + '/' + a.Name,
          cells: [
            <a className="strong" href={'#/apps/' + at(a.Project, a.Name)}>{a.Name}</a>, a.Project, <Health app={a} />, <code>{a.Spec.Image}</code>,
            a.Domains?.length ? a.Domains.map((d) => <div key={d}><a href={'https://' + d} target="_blank" rel="noreferrer">{d}</a></div>) : a.Schedule ? 'task' : 'only from its project',
          ],
        }))} />
      {adding && <Deploy projects={mine} onClose={() => { setAdding(false); void reload() }} />}
    </Page>
  )
}

const lines = (o?: Record<string, string> | null) => Object.entries(o ?? {}).map(([k, v]) => `${k}=${v}`).join('\n')

function parse(text: string, what: string) {
  const all: Record<string, string> = {}
  for (const line of text.split('\n').map((l) => l.trim()).filter(Boolean)) {
    const i = line.indexOf('=')
    if (i < 1) throw new Error(`${what}: write NAME=VALUE in each line, not “${line}”`)
    all[line.slice(0, i)] = line.slice(i + 1)
  }
  return all
}

// Deploy creates an app, or changes one while keeping what the form does not
// show.
function Deploy({ projects, app, onClose }: { projects: string[]; app?: App; onClose: () => void }) {
  const [kind, setKind] = useState(app?.Schedule ? 'task' : 'service')
  const [volumes, setVolumes] = useState(lines(app?.Spec.Volumes))
  const s = app?.Spec
  const save = async (f: FormData) => {
    const text = (k: string) => String(f.get(k) ?? '').trim()
    const number = (k: string) => Number(text(k)) || 0
    const project = app?.Project ?? text('project')
    const spec: Spec = {
      Image: text('image'), Command: s?.Command, CPU: number('cpu'), MemoryMB: number('memory'), Env: parse(text('env'), 'Variables'),
      Secrets: Object.fromEntries(Object.entries(parse(text('secrets'), 'Secrets')).map(([k, v]) => [k, { Name: v }])),
      Volumes: parse(text('volumes'), 'Volumes'), Port: number('port'), Health: text('health'), Timeout: kind === 'task' ? number('timeout') || 60 : 0,
    }
    await call('PUT', 'projects/' + at(project, 'apps', app?.Name ?? text('name')), {
      Spec: spec, Replicas: kind === 'task' ? 1 : number('replicas'), Schedule: kind === 'task' ? text('schedule') : '',
      Domains: text('domains').split(/[\s,]+/).filter(Boolean),
    })
  }
  return (
    <FormDialog title={app ? 'Change ' + app.Name : 'New app'} submit={app ? 'Save and update' : 'Start'} action={save} onClose={onClose}>
      {!app && (
        <div className="pair">
          <Field label="Name"><input name="name" required autoFocus pattern="[a-z0-9]([a-z0-9\-]*[a-z0-9])?" title="small letters, digits and hyphens" /></Field>
          <Field label="Project"><select name="project">{projects.map((p) => <option key={p}>{p}</option>)}</select></Field>
        </div>
      )}
      <Field label="Image"><input name="image" required defaultValue={s?.Image} placeholder="ghcr.io/acme/shop:1.4.2" /></Field>
      <fieldset className="choice">
        <legend>What it does</legend>
        <label><input type="radio" name="kind" checked={kind === 'service'} onChange={() => setKind('service')} />Runs all the time</label>
        <label><input type="radio" name="kind" checked={kind === 'task'} onChange={() => setKind('task')} />Runs and ends, like a backup</label>
      </fieldset>
      {kind === 'task' ? (
        <div className="pair">
          <Field label="When" hint="hourly, daily, weekly, manual, or like cron in UTC: 30 2 * * *"><input name="schedule" required defaultValue={app?.Schedule || 'daily'} /></Field>
          <Field label="Longest run in minutes"><input name="timeout" type="number" min="1" max="10080" defaultValue={s?.Timeout || 60} /></Field>
        </div>
      ) : (
        <>
          <div className="pair">
            <Field label="Port" hint="that the app listens on"><input name="port" type="number" min="1" max="65535" defaultValue={s?.Port || ''} /></Field>
            <Field label="Containers"><input name="replicas" type="number" min="1" max="100" required defaultValue={app?.Replicas ?? 1} /></Field>
          </div>
          <Field label="Domains" hint="where the internet reaches it, optional"><input name="domains" defaultValue={app?.Domains?.join(', ')} placeholder="shop.example.com" /></Field>
        </>
      )}
      <Field label="Memory for each container in MB"><input name="memory" type="number" min="16" required defaultValue={s?.MemoryMB ?? 256} /></Field>
      <details>
        <summary>Variables, secrets and volumes</summary>
        <Field label="Variables" hint="one NAME=VALUE in each line"><textarea name="env" rows={3} defaultValue={lines(s?.Env)} /></Field>
        <Field label="Secrets" hint="one VARIABLE=SECRET in each line. Create secrets in the project."><textarea name="secrets" rows={2} defaultValue={lines(Object.fromEntries(Object.entries(s?.Secrets ?? {}).map(([k, v]) => [k, v.Name])))} /></Field>
        <Field label="Volumes" hint="one NAME=PATH in each line, for data that must stay"><textarea name="volumes" rows={2} value={volumes} onChange={(e) => setVolumes(e.target.value)} /></Field>
        {volumes.trim() && <Notice tone="wait">Volumes are on one server and have no backup yet. If that server is lost, so is their data.</Notice>}
        {kind === 'service' && <Field label="Health check" hint="path that answers when the app works, for example /health"><input name="health" defaultValue={s?.Health} /></Field>}
        <Field label="CPU limit" hint="in thousandths of a core, 0 for none"><input name="cpu" type="number" min="0" defaultValue={s?.CPU ?? 0} /></Field>
      </details>
    </FormDialog>
  )
}

function Facts({ items }: { items: [string, ReactNode][] }) {
  return <dl className="facts">{items.filter(([, v]) => v).map(([k, v]) => <div key={k}><dt>{k}</dt><dd>{v}</dd></div>)}</dl>
}

const state = (c: Container, task: boolean): [Tone, string] => (c.Ready ? ['good', 'ready'] : [c.Message === 'finished' ? 'good' : c.Restarts > 0 || (task && c.Message !== 'running' && c.Message !== 'starting') ? 'bad' : 'wait', c.Message || 'starting'])

export function AppPage({ me, project, name }: { me: Me; project: string; name: string }) {
  const { data, error, reload } = useData<App[]>('apps')
  const app = data?.find((a) => a.Project === project && a.Name === name)
  const [editing, setEditing] = useState(false)
  const [log, setLog] = useState('')
  const { confirm, dialog } = useConfirm()
  const start = useAction()
  const mayChange = may(me, project, 'developer')
  if (!app) return <Page title={name}>{error ? <Notice>{error}</Notice> : <p>{data ? 'This app does not exist (any more).' : 'Loading…'}</p>}</Page>
  const s = app.Spec
  const containers = app.Containers ?? []
  const shown = containers.find((c) => c.ID === log)?.ID ?? containers[0]?.ID
  const running = app.State.Runs?.some((r) => !isSet(r.Ended))
  return (
    <Page title={<>{name} <Health app={app} /></>} actions={mayChange && (
      <>
        {app.Schedule && <button disabled={running || start.busy} onClick={() => void start.run(async () => { await call('POST', 'projects/' + at(project, 'apps', name) + '/run'); await reload() })}>Run now</button>}
        <button onClick={() => setEditing(true)}>Change</button>
        <button className="danger" onClick={() => confirm({
          title: 'Delete ' + name + '?', submit: 'Delete app',
          text: s.Volumes && Object.keys(s.Volumes).length ? 'Its containers stop and its domains stop working. Its volumes stay until you delete them in the project.' : 'Its containers stop and its domains stop working.',
          action: async () => { await call('DELETE', 'projects/' + at(project, 'apps', name)); location.hash = '#/apps' },
        })}>Delete</button>
      </>
    )}>
      {error && <Notice>{error}</Notice>}
      {start.error && <Notice>{start.error}</Notice>}
      {app.State.Message && <Notice tone={app.State.Failed ? 'bad' : 'wait'}>{app.State.Message}</Notice>}
      {app.Routes?.filter((r) => !r.Ready).map((r) => <Notice key={r.Name} tone="wait">{r.Name}: {r.Message}</Notice>)}
      <Facts items={[
        ['Project', <a href={'#/projects/' + at(project)}>{project}</a>], ['Image', <code>{s.Image}</code>],
        ['Reached at', app.Domains?.map((d) => <div key={d}><a href={'https://' + d} target="_blank" rel="noreferrer">{d}</a></div>)],
        ['Inside the project', !app.Schedule && s.Port && <code>{name}.internal:{s.Port}</code>],
        ['Runs', app.Schedule && (app.Schedule === 'manual' ? 'when you start it' : app.Schedule)], ['Next run', isSet(app.Next) && time(app.Next!)],
        ['Memory', size(s.MemoryMB)], ['Variables', Object.keys(s.Env ?? {}).join(', ')],
        ['Secrets', Object.entries(s.Secrets ?? {}).map(([k, v]) => `${k} from ${v.Name}`).join(', ')],
        ['Volumes', Object.entries(s.Volumes ?? {}).map(([k, v]) => `${k} at ${v}`).join(', ')],
      ]} />
      {app.Schedule && (
        <Section title="Runs">
          <Table head={['Started', 'Ended', 'Result']} empty="It has not run yet." rows={(app.State.Runs ?? []).map((r) => ({
            key: r.ID, cells: [time(r.Started), isSet(r.Ended) ? time(r.Ended!) : '', isSet(r.Ended) ? <Badge tone={r.OK ? 'good' : 'bad'}>{r.OK ? 'worked' : r.Message || 'failed'}</Badge> : <Badge tone="wait">running</Badge>],
          }))} />
        </Section>
      )}
      <Section title="Containers">
        <Table head={['Container', 'Server', 'State', 'Restarts']} empty="No container runs at the moment." rows={containers.map((c) => {
          const [tone, text] = state(c, !!app.Schedule)
          return { key: c.ID, cells: [<button className="link" aria-pressed={c.ID === shown} onClick={() => setLog(c.ID)}><code>{c.ID}</code></button>, c.Node, <><Badge tone={tone}>{text}</Badge>{!c.Current && ' old version'}</>, c.Restarts] }
        })} />
      </Section>
      {shown && <Log key={shown} id={shown} />}
      {editing && <Deploy projects={[]} app={app} onClose={() => { setEditing(false); void reload() }} />}
      {dialog}
    </Page>
  )
}

function Log({ id }: { id: string }) {
  const { data, error } = useData<string>(at('containers', id) + '/logs')
  const box = useRef<HTMLPreElement>(null)
  const follow = useRef(true)
  useEffect(() => { if (box.current && follow.current) box.current.scrollTop = box.current.scrollHeight }, [data])
  return (
    <Section title={'Output of ' + id}>
      {error && <Notice>{error}</Notice>}
      <pre ref={box} tabIndex={0} onScroll={(e) => { const b = e.currentTarget; follow.current = b.scrollHeight - b.scrollTop - b.clientHeight < 30 }}>
        {data === undefined ? 'Loading…' : data.slice(-200000) || 'It has not written anything yet.'}
      </pre>
    </Section>
  )
}
