'use strict'

// Open Kanban — Send to Kanban (popup controller)
//
// Auth model: the extension logs in via POST /auth/token, which returns a
// session id in the body as `token`. We store it and present it as
// `Authorization: Bearer <token>` on every request — the SameSite=Lax
// ot_session cookie is never sent on the extension's cross-origin requests, so
// a header credential is the only thing that works. host_permissions:<all_urls>
// lets these cross-origin fetches bypass CORS.

const MAX_CONTENT_CHARS = 6000

const els = {
  loginView: document.getElementById('login-view'),
  captureView: document.getElementById('capture-view'),
  loginForm: document.getElementById('login-form'),
  email: document.getElementById('email'),
  password: document.getElementById('password'),
  loginBtn: document.getElementById('login-btn'),
  loginError: document.getElementById('login-error'),
  who: document.getElementById('who'),
  logoutBtn: document.getElementById('logout-btn'),
  taskForm: document.getElementById('task-form'),
  title: document.getElementById('title'),
  description: document.getElementById('description'),
  agent: document.getElementById('agent'),
  priority: document.getElementById('priority'),
  sendBtn: document.getElementById('send-btn'),
  taskStatus: document.getElementById('task-status'),
}

// ---- storage helpers -------------------------------------------------------

const store = {
  get: (keys) => chrome.storage.local.get(keys),
  set: (obj) => chrome.storage.local.set(obj),
  remove: (keys) => chrome.storage.local.remove(keys),
}

// ---- api -------------------------------------------------------------------

function joinURL(base, path) {
  return base.replace(/\/+$/, '') + path
}

// AuthError signals the stored token is no longer valid (401), so the caller
// bounces back to the login view.
class AuthError extends Error {}

async function api(path, { method = 'GET', body, token } = {}) {
  const base = window.OK_SERVER_URL
  // token: undefined → use the stored token; '' → send no auth header (login).
  const tok = token !== undefined ? token : (await store.get(['token'])).token
  const headers = { 'Content-Type': 'application/json' }
  if (tok) headers['Authorization'] = 'Bearer ' + tok

  let resp
  try {
    resp = await fetch(joinURL(base, path), {
      method,
      headers,
      body: body == null ? undefined : JSON.stringify(body),
    })
  } catch (e) {
    throw new Error('Network error — check the server URL.')
  }

  if (resp.status === 401) throw new AuthError('unauthenticated')
  if (!resp.ok) {
    let detail = ''
    try {
      const j = await resp.json()
      detail = j.message || j.error || ''
    } catch {}
    throw new Error(detail || `Request failed (${resp.status})`)
  }
  if (resp.status === 204) return undefined
  return resp.json()
}

// ---- view switching --------------------------------------------------------

function showLogin(message) {
  els.captureView.hidden = true
  els.loginView.hidden = false
  if (message) {
    els.loginError.textContent = message
    els.loginError.hidden = false
  } else {
    els.loginError.hidden = true
  }
}

function showCapture(user) {
  els.loginView.hidden = true
  els.captureView.hidden = false
  els.who.textContent = user ? user.name || user.email || '' : ''
}

async function bounceToLogin(message) {
  await store.remove(['token', 'user'])
  showLogin(message)
}

// ---- page content extraction ----------------------------------------------

// otExtract runs in the active tab's isolated world (alongside the injected
// Readability). It must be fully self-contained — no closures over popup state.
function otExtract() {
  const url = location.href
  const selection =
    (window.getSelection && window.getSelection().toString().trim()) || ''
  let title = document.title || ''
  let text = ''
  try {
    const R = window.__OTReadability
    if (R) {
      const article = new R(document.cloneNode(true)).parse()
      if (article) {
        if (article.title) title = article.title
        text = (article.textContent || '').replace(/\s+\n/g, '\n').trim()
      }
    }
  } catch (e) {
    /* fall through to DOM fallback */
  }
  if (!text) {
    const el = document.querySelector('article, main') || document.body
    text = (el && el.innerText ? el.innerText : '').trim()
  }
  return { url, title, selection, text }
}

async function extractActivePage() {
  const [tab] = await chrome.tabs.query({ active: true, currentWindow: true })
  if (!tab || !tab.id) return null
  // Skip pages we can't inject into (chrome://, the web store, etc.).
  const injectable = /^https?:|^file:/.test(tab.url || '')
  if (!injectable) {
    return { url: tab.url || '', title: tab.title || '', selection: '', text: '' }
  }
  try {
    await chrome.scripting.executeScript({
      target: { tabId: tab.id },
      files: ['vendor/Readability.js'],
    })
    const [res] = await chrome.scripting.executeScript({
      target: { tabId: tab.id },
      func: otExtract,
    })
    return res && res.result ? res.result : null
  } catch (e) {
    return { url: tab.url || '', title: tab.title || '', selection: '', text: '' }
  }
}

function buildDescription(extracted) {
  const url = extracted.url || ''
  // A user selection is almost always exactly what they want; fall back to the
  // article body otherwise.
  let content = extracted.selection || extracted.text || ''
  if (content.length > MAX_CONTENT_CHARS) {
    content =
      content.slice(0, MAX_CONTENT_CHARS).trimEnd() +
      '\n\n…(truncated — see original page)'
  }
  return url ? `Source: ${url}\n\n${content}` : content
}

// ---- agents ----------------------------------------------------------------

async function loadAgents() {
  const agents = await api('/api/agents')
  const { lastAgentId } = await store.get(['lastAgentId'])
  els.agent.innerHTML = ''

  const none = document.createElement('option')
  none.value = ''
  none.textContent = '— No agent (hold in To Do) —'
  els.agent.appendChild(none)

  for (const a of agents || []) {
    const opt = document.createElement('option')
    opt.value = a.id
    opt.textContent = a.name || a.id
    els.agent.appendChild(opt)
  }

  if (lastAgentId && (agents || []).some((a) => a.id === lastAgentId)) {
    els.agent.value = lastAgentId
  } else if (agents && agents.length) {
    els.agent.value = agents[0].id
  }
}

// ---- flows -----------------------------------------------------------------

async function initCapture(user) {
  showCapture(user)
  els.taskStatus.hidden = true
  els.title.value = ''
  els.description.value = 'Loading page content…'
  els.sendBtn.disabled = true

  try {
    await loadAgents()
  } catch (e) {
    if (e instanceof AuthError) return bounceToLogin('Session expired — sign in again.')
    // Non-fatal: capture can still proceed without the agent list.
    setStatus(els.taskStatus, 'Could not load agents: ' + e.message, 'error')
  }

  const extracted = await extractActivePage()
  if (extracted) {
    els.title.value = extracted.title || ''
    els.description.value = buildDescription(extracted)
  } else {
    els.description.value = ''
  }
  els.sendBtn.disabled = false
  els.title.focus()
}

function setStatus(el, msg, kind) {
  el.textContent = msg
  el.className = 'status' + (kind ? ' ' + kind : '')
  el.hidden = false
}

async function onLogin(e) {
  e.preventDefault()
  els.loginError.hidden = true
  els.loginBtn.disabled = true
  els.loginBtn.textContent = 'Signing in…'
  try {
    const out = await api('/auth/token', {
      method: 'POST',
      token: '',
      body: { email: els.email.value, password: els.password.value },
    })
    await store.set({ token: out.token, user: out.user })
    await initCapture(out.user)
  } catch (e) {
    const msg = e instanceof AuthError ? 'Invalid email or password.' : e.message
    els.loginError.textContent = msg
    els.loginError.hidden = false
  } finally {
    els.loginBtn.disabled = false
    els.loginBtn.textContent = 'Sign in'
  }
}

async function onSend(e) {
  e.preventDefault()
  const title = els.title.value.trim()
  if (!title) {
    setStatus(els.taskStatus, 'Title is required.', 'error')
    return
  }
  els.sendBtn.disabled = true
  els.sendBtn.textContent = 'Sending…'
  const agentId = els.agent.value
  try {
    await api('/api/tasks', {
      method: 'POST',
      body: {
        title,
        description: els.description.value,
        assigned_agent_id: agentId,
        priority: els.priority.value,
        // With an agent it dispatches immediately on the user's runtime; with
        // none there's nothing to run it, so hold it in To Do.
        to_todo: !agentId,
      },
    })
    await store.set({ lastAgentId: agentId })
    setStatus(
      els.taskStatus,
      agentId ? 'Sent ✓ — running now.' : 'Sent ✓ — added to To Do.',
      'ok',
    )
    els.sendBtn.textContent = 'Sent ✓'
  } catch (e) {
    if (e instanceof AuthError) return bounceToLogin('Session expired — sign in again.')
    setStatus(els.taskStatus, e.message, 'error')
    els.sendBtn.disabled = false
    els.sendBtn.textContent = 'Send to Kanban'
  }
}

async function onLogout() {
  await store.remove(['token', 'user'])
  showLogin()
}

// ---- boot ------------------------------------------------------------------

async function boot() {
  els.loginForm.addEventListener('submit', onLogin)
  els.taskForm.addEventListener('submit', onSend)
  els.logoutBtn.addEventListener('click', onLogout)

  const { token, user } = await store.get(['token', 'user'])
  if (token) {
    await initCapture(user)
  } else {
    showLogin()
  }
}

boot()
