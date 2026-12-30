import { type FormEvent, type ReactNode, useEffect, useRef, useState } from 'react'
import { message } from './api'

export type Tone = 'good' | 'wait' | 'bad' | 'off'

export const Badge = ({ tone, children }: { tone: Tone; children: ReactNode }) => <span className={'badge ' + tone}>{children}</span>

export const Notice = ({ tone = 'bad', children }: { tone?: Tone; children: ReactNode }) => (
  <p className={'notice ' + tone} role={tone === 'bad' ? 'alert' : 'status'}>{children}</p>
)

export const Page = ({ title, actions, children }: { title: ReactNode; actions?: ReactNode; children: ReactNode }) => (
  <>
    <header className="title"><h1>{title}</h1><div className="actions">{actions}</div></header>
    {children}
  </>
)

export const Section = ({ title, about, actions, children }: { title: string; about?: ReactNode; actions?: ReactNode; children: ReactNode }) => (
  <section>
    <header><h2>{title}</h2><div className="actions">{actions}</div></header>
    {about && <p className="about">{about}</p>}
    {children}
  </section>
)

// Table becomes a list of blocks on narrow screens.
export function Table({ head, rows, empty }: { head: string[]; rows?: { key: string; cells: ReactNode[] }[]; empty: ReactNode }) {
  if (!rows) return <p className="empty">Loading…</p>
  if (rows.length === 0) return <p className="empty">{empty}</p>
  return (
    <table>
      <thead><tr>{head.map((h, i) => <th key={i}>{h}</th>)}</tr></thead>
      <tbody>{rows.map((r) => <tr key={r.key}>{r.cells.map((c, i) => <td key={i} data-label={head[i]} className={c || c === 0 ? undefined : 'blank'}><div>{c}</div></td>)}</tr>)}</tbody>
    </table>
  )
}

export const Field = ({ label, hint, children }: { label: string; hint?: ReactNode; children: ReactNode }) => (
  <label className="field"><span>{label}</span>{children}{hint && <small>{hint}</small>}</label>
)

// useAction runs something once at a time and keeps its error.
export function useAction() {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const run = async (f: () => Promise<unknown>) => {
    if (busy) return false
    setBusy(true)
    setError('')
    try {
      await f()
      return true
    } catch (e) {
      setError(message(e))
      return false
    } finally {
      setBusy(false)
    }
  }
  return { busy, error, run, setError }
}

export function Dialog({ title, onClose, children }: { title: string; onClose: () => void; children: ReactNode }) {
  const ref = useRef<HTMLDialogElement>(null)
  useEffect(() => { ref.current?.showModal() }, [])
  return (
    <dialog ref={ref} onClose={onClose} aria-label={title}>
      <header><h2>{title}</h2><button type="button" className="plain" aria-label="Close" onClick={() => ref.current?.close()}>✕</button></header>
      {children}
    </dialog>
  )
}

// FormDialog closes itself after its action worked, unless that returns
// something to show.
export function FormDialog({ title, submit, danger, action, onClose, children }: {
  title: string; submit: string; danger?: boolean; action: (f: FormData) => Promise<ReactNode | void>; onClose: () => void; children?: ReactNode
}) {
  const a = useAction()
  const [result, setResult] = useState<ReactNode>()
  const send = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    const data = new FormData(e.currentTarget)
    let shown: ReactNode
    if (await a.run(async () => { shown = (await action(data)) ?? undefined })) {
      if (shown) setResult(shown)
      else onClose()
    }
  }
  return (
    <Dialog title={title} onClose={onClose}>
      {result ?? (
        <form onSubmit={send}>
          {children}
          {a.error && <Notice>{a.error}</Notice>}
          <footer>
            <button type="button" className="plain" onClick={onClose}>Cancel</button>
            <button className={danger ? 'danger' : 'primary'} disabled={a.busy}>{submit}</button>
          </footer>
        </form>
      )}
    </Dialog>
  )
}

// useConfirm asks before something that cannot be undone.
export function useConfirm() {
  const [ask, setAsk] = useState<{ title: string; text: ReactNode; submit: string; action: () => Promise<unknown> }>()
  const dialog = ask && (
    <FormDialog title={ask.title} submit={ask.submit} danger action={async () => { await ask.action() }} onClose={() => setAsk(undefined)}>
      <p>{ask.text}</p>
    </FormDialog>
  )
  return { confirm: setAsk, dialog }
}

// Once shows something secret that cannot be read again.
export function Once({ about, value }: { about: string; value: string }) {
  const [copied, setCopied] = useState(false)
  return (
    <div className="once">
      <p>{about}</p>
      <textarea readOnly rows={4} value={value} onFocus={(e) => e.target.select()} />
      <footer>
        <button type="button" className="primary" onClick={() => void navigator.clipboard.writeText(value).then(() => setCopied(true))}>{copied ? 'Copied' : 'Copy'}</button>
      </footer>
    </div>
  )
}
