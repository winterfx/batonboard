# Open Kanban — Send to Kanban (browser extension)

A Manifest V3 browser extension that captures the current page's main content
and creates a task in your Open Kanban board.

## What it does

1. Click the extension icon → if you're not signed in, a login form appears
   (email + password). It signs in via `POST /auth/token` and stores the
   returned token in `chrome.storage.local`. The server URL is set once in
   `config.js` (the only place to edit it).
2. Once signed in, opening the popup auto-extracts the page:
   - If you **selected text** on the page, that selection becomes the content.
   - Otherwise [Readability](https://github.com/mozilla/readability) extracts
     the article body (nav/ads/footer stripped).
   - The title and `Source: <url>` + content are pre-filled (editable).
3. Pick an **agent** and (optionally) a **priority**, then **Send to Kanban**:
   - With an agent → the task dispatches immediately on your runtime.
   - With no agent → it's held in **To Do**.
   - The task's reviewer is always you (the signed-in user).

## Auth — why a token, not the session cookie

The backend session cookie `ot_session` is `HttpOnly; SameSite=Lax`. The
extension's requests originate from `chrome-extension://…` (or an injected page),
which is **cross-site** to the dashboard, so the Lax cookie is never attached.
Instead the extension logs in via `POST /auth/token`, which returns the session
id in the body as `token`, and sends it as `Authorization: Bearer <token>`.
`host_permissions: <all_urls>` lets the cross-origin fetches bypass CORS.

The extension's session is its own row (30-day TTL) — independent of any
dashboard login, so logging out of the dashboard does not sign the extension
out. On any `401` the extension clears the token and returns to the login form.

## Backend support (already implemented)

- `POST /auth/token` — `{email, password}` → `{token, user}` (no cookie set).
- `RequireAuth` accepts `Authorization: Bearer <token>` in addition to the
  `ot_session` cookie (both resolve via the `sessions` table).
- CORS `AllowedHeaders` includes `Authorization`.

## Load it (Chrome / Edge)

1. Set your server URL in `config.js`.
2. Go to `chrome://extensions`.
3. Enable **Developer mode**.
4. **Load unpacked** → select this `extension/` directory.
5. Click the icon, enter your credentials, and sign in.

## Notes / future

- The toolbar icon reuses the app logo (`icons/icon{16,48,128}.png`, generated
  from `frontend/public/robot.png`).
- Content is truncated to ~6000 chars (with a "truncated" note) to keep tasks
  reasonable; the source URL is always included.
- A right-click "Send selection to Kanban" context-menu entry is a natural next
  step (would need a background service worker + a default agent setting).
