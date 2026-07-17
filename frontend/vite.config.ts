import path from 'node:path'
import { defineConfig, type ProxyOptions } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'

const BACKEND = process.env.VITE_BACKEND_URL || 'http://localhost:8787'

// Socket errors that are benign in dev: the client tab closed, the WS
// dropped, or the backend was restarted (you do this often when iterating
// on the Go server). http-proxy emits these on the proxy as `error`
// events; left unhandled they bubble up as an uncaught EPIPE / ECONNRESET
// stack trace and spam the dev console. Swallow the known-noise ones and
// only log anything genuinely unexpected.
const BENIGN = new Set([
  'EPIPE',
  'ECONNRESET',
  'ECONNREFUSED',
  'ECONNABORTED',
  'ERR_STREAM_WRITE_AFTER_END',
])

function quietProxy(opts: Omit<ProxyOptions, 'configure'>): ProxyOptions {
  return {
    ...opts,
    configure: (proxy) => {
      proxy.on('error', (err: NodeJS.ErrnoException) => {
        if (err.code && BENIGN.has(err.code)) return
        console.warn(`[proxy] ${err.code || err.name}: ${err.message}`)
      })
    },
  }
}

// Vite dev server proxies /api and /auth to the Go backend so the SPA can
// stay on :5173 while OAuth cookies and API calls hit :8787. Set
// VITE_BACKEND_URL to override the target (e.g. for staging).

// Base path the app is served under, baked into asset URLs + import.meta.env
// .BASE_URL at build time. Empty/"/" at root; set VITE_BASE_PATH (e.g.
// /kanban) when path-routed (must match the server's BASE_PATH). Normalized to a leading
// and trailing slash, which is what vite expects.
const RAW_BASE = (process.env.VITE_BASE_PATH || '').trim().replace(/^\/+|\/+$/g, '')
const BASE = RAW_BASE ? `/${RAW_BASE}/` : '/'

export default defineConfig({
  base: BASE,
  plugins: [react(), tailwindcss()],
  resolve: {
    alias: {
      '@': path.resolve(__dirname, './src'),
    },
  },
  server: {
    port: 5173,
    proxy: {
      '/api': quietProxy({ target: BACKEND, changeOrigin: true }),
      '/auth': quietProxy({ target: BACKEND, changeOrigin: true }),
      '/dev': quietProxy({ target: BACKEND, changeOrigin: true }),
      '/ws': quietProxy({ target: BACKEND, changeOrigin: true, ws: true }),
      // Daemon installer + binary downloads, so the curl command the
      // onboarding dialog shows works against the Vite origin too.
      '/install.sh': quietProxy({ target: BACKEND, changeOrigin: true }),
      '/dl': quietProxy({ target: BACKEND, changeOrigin: true }),
    },
  },
  build: {
    outDir: 'dist',
  },
})
