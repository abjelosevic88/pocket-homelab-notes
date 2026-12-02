// Pocket Notes offline helper (read only).
//
// The app's own files are kept on the device when it installs, and every note list and note the app
// reads while online is kept too. With no network, or a network so slow it would hang (a supermarket
// aisle), the app opens from what is kept and shows it read only. Nothing is ever written offline:
// saves go straight to the server and fail there when it cannot be reached.
//
// The build fills in VERSION and PRECACHE (vite.config.ts, plugin "offline").
/* eslint-disable no-restricted-globals */
const VERSION = '__VERSION__'
const PRECACHE = __PRECACHE__
const SHELL = `pn-shell-${VERSION}`
const DATA = 'pn-data'
const SLOW_MS = 4000 // weak signal tends to hang, not fail: past this, what is kept is shown
const OFFLINE = 'X-Pocket-Offline'

self.addEventListener('install', event => {
  event.waitUntil((async () => {
    const cache = await caches.open(SHELL)
    // One by one: a single missing file must not stop the rest from being kept.
    await Promise.all(PRECACHE.map(url => cache.add(new Request(url, { cache: 'reload' })).catch(() => {})))
    await self.skipWaiting()
  })())
})

self.addEventListener('activate', event => {
  event.waitUntil((async () => {
    for (const key of await caches.keys()) if (key.startsWith('pn-shell-') && key !== SHELL) await caches.delete(key)
    await self.clients.claim()
  })())
})

// Note answers are kept under one key whether they were asked with ?peek=1 or not.
const NOTE = /^\/api\/v1\/notes\/\d+$/
function dataKey(url) {
  const u = new URL(url)
  if (NOTE.test(u.pathname)) u.searchParams.delete('peek')
  u.searchParams.sort()
  return u.toString()
}

// Not kept: sign-in and sign-out, live streams, uploads, the Pocket Ask overlay's own calls,
// and background re-reads of the open note (?peek=1): those must never bring an older copy back
// over what was just typed.
function keepable(u) {
  if (!u.pathname.startsWith('/api/v1/')) return false
  if (u.pathname.startsWith('/api/v1/auth/') && u.pathname !== '/api/v1/auth/status') return false
  if (/\/(events|stream|ws|upload)/.test(u.pathname)) return false
  return true
}

function marked(res) {
  const h = new Headers(res.headers)
  h.set(OFFLINE, '1')
  return new Response(res.body, { status: res.status, statusText: res.statusText, headers: h })
}

function offlineAnswer() {
  return new Response(JSON.stringify({ error: "You're offline and this isn't kept on this device yet." }), {
    status: 503, headers: { 'Content-Type': 'application/json', [OFFLINE]: '1' },
  })
}

const isHTML = res => (res.headers.get('Content-Type') || '').includes('text/html')
const sleep = ms => new Promise(r => setTimeout(r, ms))

// The network first; if it fails, or is slower than SLOW_MS and a copy is kept, the copy.
// A slow answer that arrives later still refreshes the copy.
async function networkFirst(event, cacheName, key, fallback, keep = res => true) {
  const cache = await caches.open(cacheName)
  const net = fetch(event.request).then(async res => {
    if (res.ok && res.type === 'basic' && keep(res)) await cache.put(key, res.clone()).catch(() => {})
    return res
  })
  event.waitUntil(net.catch(() => {}))
  const slow = sleep(SLOW_MS).then(() => 'slow')
  try {
    const first = await Promise.race([net, slow])
    if (first !== 'slow') return first
    const kept = await fallback(cache)
    if (kept) return marked(kept)
    return await net
  } catch {
    const kept = await fallback(cache)
    return kept ? marked(kept) : null
  }
}

self.addEventListener('fetch', event => {
  const req = event.request
  const u = new URL(req.url)
  if (u.origin !== self.location.origin) return

  if (req.method !== 'GET') {
    // A saved note: its kept copy is read again a moment later, so offline shows what was saved.
    const m = u.pathname.match(/^\/api\/v1\/notes\/(\d+)$/)
    if (m && req.method === 'PUT') event.respondWith(fetch(req).then(res => { if (res.ok) later(m[1]); return res }))
    return
  }

  if (req.mode === 'navigate') {
    const page = u.pathname.startsWith('/editor') ? '/editor.html' : '/'
    event.respondWith(networkFirst(event, SHELL, page, cache => cache.match(page), isHTML).then(r => r || offlineAnswer()))
    return
  }
  if (u.pathname.startsWith('/assets/')) {
    event.respondWith(caches.match(req).then(hit => hit || fetch(req).then(async res => {
      if (res.ok) await (await caches.open(SHELL)).put(req, res.clone()).catch(() => {})
      return res
    })))
    return
  }
  if (u.pathname.startsWith('/api/')) {
    if (!keepable(u)) return
    if (NOTE.test(u.pathname) && u.searchParams.has('peek')) {
      // Re-reads keep the copy fresh but never answer from it.
      event.respondWith(fetch(req).then(async res => {
        if (res.ok) await (await caches.open(DATA)).put(dataKey(req.url), res.clone()).catch(() => {})
        return res
      }).catch(() => offlineAnswer()))
      return
    }
    const key = dataKey(req.url)
    event.respondWith(networkFirst(event, DATA, key, cache => cache.match(key)).then(r => r || offlineAnswer()))
    return
  }
  // The rest of the app's own files (icons, the manifest, the Pocket Ask script).
  event.respondWith(networkFirst(event, SHELL, req, cache => cache.match(req)).then(r => r || offlineAnswer()))
})

// ---------- keeping notes before they are needed ----------

const timers = new Map()
function later(id) {
  clearTimeout(timers.get(id))
  timers.set(id, setTimeout(() => { timers.delete(id); keepNotes([id]).catch(() => {}) }, 1500))
}

async function keepNotes(ids) {
  const cache = await caches.open(DATA)
  const done = []
  for (const id of ids) {
    try {
      const url = new URL(`/api/v1/notes/${id}?peek=1`, self.location.origin)
      const res = await fetch(url, { credentials: 'same-origin', headers: { 'X-Pocket-Source': 'web' } })
      if (!res.ok) continue
      await cache.put(dataKey(url.toString()), res)
      done.push(id)
    } catch { break } // the network went: try again next time
  }
  return done
}

self.addEventListener('message', event => {
  const m = event.data || {}
  if (m.type === 'keep' && Array.isArray(m.ids)) {
    event.waitUntil(keepNotes(m.ids.map(String)).then(ids => event.source && event.source.postMessage({ type: 'kept', ids })))
  } else if (m.type === 'clear') {
    event.waitUntil(caches.delete(DATA).then(() => event.source && event.source.postMessage({ type: 'cleared' })))
  } else if (m.type === 'count') {
    event.waitUntil(caches.open(DATA).then(c => c.keys()).then(keys => {
      const notes = keys.filter(r => NOTE.test(new URL(r.url).pathname)).length
      event.source && event.source.postMessage({ type: 'count', notes })
    }))
  }
})
