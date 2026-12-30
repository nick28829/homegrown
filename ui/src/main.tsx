import { StrictMode, useEffect, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { call, Failure, isLocal, type Me, message, onSignedOut } from './api'
import { AppPage, Apps } from './apps'
import { Audit, Servers } from './garden'
import { Notice } from './parts'
import { Account, ProjectPage, Projects, SignIn, Users } from './people'
import './style.css'

const parts = () => location.hash.replace(/^#\/?/, '').split('/').filter(Boolean).map((s) => { try { return decodeURIComponent(s) } catch { return s } })

function Root() {
  const [me, setMe] = useState<Me | null>()
  const [error, setError] = useState('')
  const [route, setRoute] = useState(parts)
  const load = async () => {
    try {
      setMe(await call<Me>('GET', 'me'))
      setError('')
    } catch (e) {
      if (e instanceof Failure && e.status === 401) setMe(null)
      else setError(message(e))
    }
  }
  useEffect(() => {
    onSignedOut(() => setMe(null))
    const change = () => { setRoute(parts()); window.scrollTo(0, 0) }
    addEventListener('hashchange', change)
    void load()
    return () => removeEventListener('hashchange', change)
  }, [])

  if (me === undefined) return <main className="alone">{error ? <><Notice>{error}</Notice><button onClick={() => void load()}>Try again</button></> : <p>Loading…</p>}</main>
  if (me === null) {
    if (isLocal) return <main className="alone"><Notice>You are not signed in any more. Use “homegrown login” and start “homegrown ui” again.</Notice></main>
    return <SignIn invitation={route[0] === 'invitation' ? route[1] : undefined} onDone={() => { location.hash = '#/'; void load() }} />
  }
  const [page = 'apps', a, b] = route
  const links = [
    ['apps', 'Apps'], ['projects', 'Projects'],
    ...(me.Operator ? [['servers', 'Servers'], ['users', 'People'], ['audit', 'Changes']] : []),
    ...(me.User ? [['account', 'Your account']] : []),
  ] as [string, string][]
  return (
    <div className="frame">
      <nav aria-label="Main">
        <a className="brand" href="#/"><img src="/icon.svg" alt="" width="26" height="26" />Homegrown</a>
        {links.map(([key, name]) => <a key={key} href={'#/' + key} aria-current={page === key ? 'page' : undefined}>{name}</a>)}
        <div className="who">
          <span>{me.Name}</span>
          {me.User && !isLocal && <button className="plain" onClick={() => void call('POST', 'logout').catch(() => {}).then(() => setMe(null))}>Sign out</button>}
        </div>
      </nav>
      <main>
        {page === 'apps' && (a && b ? <AppPage key={a + '/' + b} me={me} project={a} name={b} /> : <Apps me={me} />)}
        {page === 'projects' && (a ? <ProjectPage key={a} me={me} name={a} /> : <Projects me={me} />)}
        {page === 'servers' && <Servers />}
        {page === 'users' && <Users />}
        {page === 'audit' && <Audit path="audit" />}
        {page === 'account' && <Account me={me} onChange={load} />}
      </main>
    </div>
  )
}

createRoot(document.getElementById('root')!).render(<StrictMode><Root /></StrictMode>)
