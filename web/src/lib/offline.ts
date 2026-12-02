/// <reference types="vite/client" />
// Offline reading: the helper in sw/sw.js keeps the app and the notes it reads on this device.
// Here: whether the page is offline right now, and which notes to keep before they are needed.
import { useSyncExternalStore } from 'react'
import type { Note } from './types'

let offline = typeof navigator !== 'undefined' && navigator.onLine === false
const listeners = new Set<() => void>()
const emit = () => listeners.forEach(l => l())

export function setOffline(v: boolean) {
  if (v === offline) return
  offline = v
  emit()
}

if (typeof window !== 'undefined') {
  window.addEventListener('offline', () => setOffline(true))
  // Back on the network: the next answer from the server says whether it really is.
  window.addEventListener('online', () => emit())
}

/** True while what is on screen comes from this device rather than the server. */
export function useOffline() {
  return useSyncExternalStore(cb => { listeners.add(cb); return () => listeners.delete(cb) }, () => offline)
}

const supported = () => typeof navigator !== 'undefined' && 'serviceWorker' in navigator

/** Starts the helper. Only in a built app, and not in the editor frame or a Hub embed. */
export function registerOffline() {
  if (!supported() || !import.meta.env.PROD || window.top !== window.self) return
  window.addEventListener('load', () => { navigator.serviceWorker.register('/sw.js').catch(() => {}) })
  navigator.serviceWorker.addEventListener('message', e => {
    const m = e.data || {}
    if (m.type === 'kept' && Array.isArray(m.ids)) {
      const seen = keptMap()
      for (const id of m.ids) seen[id] = pending[id] ?? seen[id]
      localStorage.setItem(KEPT, JSON.stringify(seen))
    }
  })
}

async function worker(): Promise<ServiceWorker | null> {
  if (!supported()) return null
  const reg = await navigator.serviceWorker.getRegistration()
  return reg?.active ?? null
}

const KEPT = 'pn-offline-kept' // note id → the "modified" it was kept at
const keptMap = (): Record<string, number> => { try { return JSON.parse(localStorage.getItem(KEPT) || '{}') } catch { return {} } }
const pending: Record<string, number> = {}

/** How many of the newest notes are kept besides the pinned, favourite and shared ones. */
const RECENT = 60

/**
 * Asks the helper to keep the notes worth having offline: pinned, favourites, notes shared with
 * me and the most recently changed. Only the ones that changed since they were last kept are read.
 */
export async function keepForOffline(mine: Note[], sharedWithMe: Note[]) {
  const w = await worker()
  if (!w || offline) return
  const byNewest = [...mine].sort((a, b) => b.modified - a.modified)
  const want = new Map<number, Note>()
  for (const n of [...mine.filter(n => n.pinned || n.favorite), ...sharedWithMe, ...byNewest.slice(0, RECENT)]) want.set(n.id, n)
  const seen = keptMap()
  const ids: number[] = []
  for (const [id, n] of want) if (seen[id] !== n.modified) { ids.push(id); pending[id] = n.modified }
  if (ids.length) w.postMessage({ type: 'keep', ids })
}

/** Forgets every note kept on this device (on sign-out, and from Settings). */
export async function forgetOffline() {
  localStorage.removeItem(KEPT)
  const w = await worker()
  if (!w) return
  await new Promise<void>(resolve => {
    const done = (e: MessageEvent) => { if (e.data?.type === 'cleared') { navigator.serviceWorker.removeEventListener('message', done); resolve() } }
    navigator.serviceWorker.addEventListener('message', done)
    w.postMessage({ type: 'clear' })
    setTimeout(resolve, 3000)
  })
}

/** How many notes this device keeps for offline reading (null when the helper isn't running). */
export async function offlineCount(): Promise<number | null> {
  const w = await worker()
  if (!w) return null
  return new Promise(resolve => {
    const done = (e: MessageEvent) => { if (e.data?.type === 'count') { navigator.serviceWorker.removeEventListener('message', done); resolve(e.data.notes) } }
    navigator.serviceWorker.addEventListener('message', done)
    w.postMessage({ type: 'count' })
    setTimeout(() => resolve(null), 3000)
  })
}
