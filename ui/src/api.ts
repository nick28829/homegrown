// Types and calls of the API. The names are the ones of internal/garden.
import { useCallback, useEffect, useRef, useState } from 'react'

export type Role = 'viewer' | 'developer' | 'admin'
export type Me = { Name: string; User: boolean; Factor: boolean; Operator: boolean; Projects: Record<string, Role> | null; Addresses: string[] | null }
export type Path = { Kind: string; RTT?: number }
export type Node = {
  ID: number; Name: string; Site: string; Alive: boolean; Voter: boolean; Learner: boolean; Gateway: boolean
  Report: {
    Version: string; OS: string; Arch: string; MemoryMB: number; DiskFreeMB?: number; RebootRequired: boolean
    SlowDisk: boolean; Runtime?: string; Paths: Record<string, Path> | null; Gateway?: { Problem?: string }
  }
}
export type Status = { Settings: { Window: string; Domain?: string }; Nodes: Node[]; Leader: number; Reboot?: { Node: number } }
export type Spec = {
  Image: string; Command?: string[]; Env: Record<string, string> | null; Secrets?: Record<string, { Name: string }>
  Port?: number; Health?: string; MemoryMB: number; CPU?: number; Volumes?: Record<string, string>; Timeout?: number
}
export type Run = { ID: string; Started: string; Ended?: string; OK: boolean; Message?: string }
export type Container = { ID: string; Node: string; Address: string; Current: boolean; Ready: boolean; Restarts: number; Message: string }
export type App = {
  Project: string; Name: string; Replicas: number; Domains?: string[]; Schedule?: string; Spec: Spec
  State: { Message?: string; Failed?: string; Runs?: Run[] }
  Routes?: { Name: string; Ready: boolean; Message?: string }[]; Next?: string; Containers: Container[] | null
}
export type Project = { Name: string; Created: string; Members?: Record<string, Role> }
export type User = { Name: string; Operator: boolean; Invited: boolean; Factor: boolean; Projects?: Record<string, Role> }
export type Change = { At: string; By: string; Action: string; Project?: string; Target?: string }
export type Secret = { Name: string; Changed: string; By: string; Apps: string[] | null }
export type Registry = { Host: string; User: string }
export type Volume = { App: string; Names: string[]; Server: string; Created: string; Used: boolean }
export type Machine = { Name: string; Role: Role; By: string; Expires: string }

export class Failure extends Error {
  constructor(readonly status: number, text: string, readonly need?: string) { super(text) }
}

// "homegrown ui" adds a key to the address, which only this browser tab knows.
const local = (() => {
  const given = location.hash.match(/^#local=(\w+)$/)?.[1]
  if (given) {
    sessionStorage.setItem('local', given)
    history.replaceState(null, '', '#/')
  }
  return given ?? sessionStorage.getItem('local') ?? ''
})()

export const isLocal = local !== ''

let signedOut = () => {}
export const onSignedOut = (f: () => void) => { signedOut = f }

export async function call<T = null>(method: string, path: string, body?: unknown): Promise<T> {
  let r: Response
  try {
    r = await fetch('/api/v1/' + path, { method, body: body === undefined ? undefined : JSON.stringify(body), headers: { 'X-Homegrown-Web': local || '1' } })
  } catch {
    throw new Failure(0, 'The garden does not answer. Check your connection.')
  }
  const answer = await r.json().catch(() => null)
  if (!r.ok) {
    if (r.status === 401 && path !== 'login') signedOut()
    throw new Failure(r.status, answer?.Error ?? 'The garden does not answer at the moment.', answer?.Need)
  }
  return answer as T
}

export const at = (...parts: string[]) => parts.map(encodeURIComponent).join('/')

export const message = (e: unknown) => (e instanceof Error ? e.message : String(e))

// useData reads something again every few seconds while the tab is visible.
export function useData<T>(path: string | null, every = 3000) {
  const [state, set] = useState<{ path: string | null; data?: T; error?: string }>({ path })
  const latest = useRef(0)
  const load = useCallback(async () => {
    if (path === null) return
    const n = ++latest.current
    try {
      const data = await call<T>('GET', path)
      if (n === latest.current) set({ path, data })
    } catch (e) {
      if (n === latest.current) set((old) => ({ path, data: old.path === path ? old.data : undefined, error: message(e) }))
    }
  }, [path])
  useEffect(() => {
    void load()
    const t = setInterval(() => { if (!document.hidden) void load() }, every)
    return () => { clearInterval(t); latest.current++ }
  }, [load, every])
  const current = state.path === path
  return { data: current ? state.data : undefined, error: current ? state.error : undefined, reload: load }
}

const rank: Record<Role, number> = { viewer: 1, developer: 2, admin: 3 }
export const may = (me: Me, project: string, role: Role) => me.Operator || (rank[me.Projects?.[project] as Role] ?? 0) >= rank[role]

export const day = (t: string) => new Date(t).toLocaleDateString(undefined, { dateStyle: 'medium' })
export const time = (t: string) => new Date(t).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })
export const isSet = (t?: string) => !!t && !t.startsWith('0001-')
export const size = (mb: number) => (mb >= 1024 ? `${(mb / 1024).toFixed(mb >= 10240 ? 0 : 1)} GB` : `${mb} MB`)
