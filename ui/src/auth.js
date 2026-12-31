// Thin client for the UI authentication endpoints. All requests rely on the
// session cookie set by POST /api/v1/login (HttpOnly, so never touch it from
// JS). There are no flat /api/* aliases: every path is under /api/v1.

import { V1, apiJSON, readJSON, requestError } from './api'

// fetchMe probes GET /api/v1/me: it returns {authenticated, username?} when a
// session is valid or authentication is off, and null when authentication is
// on and the session is missing or expired (HTTP 401).
export async function fetchMe() {
  const res = await fetch(`${V1}/me`)
  if (res.status === 401) return null
  if (!res.ok) throw await requestError(res)
  return readJSON(res)
}

// fetchLoginMethods lists the enabled login backends via GET
// /api/v1/login/methods: a subset of "local", "ldap", "oauth2". The route is
// public, so the sign-in screen can call it before any session exists.
export async function fetchLoginMethods() {
  const body = await apiJSON(`${V1}/login/methods`)
  return body?.methods || []
}

// login authenticates against POST /api/v1/login (or /api/v1/login/ldap when
// backend is "ldap") and returns the me response on success. Throws an Error
// carrying the server's message on 401.
export function login(username, password, backend = 'local') {
  const path = backend === 'ldap' ? 'login/ldap' : 'login'
  return apiJSON(`${V1}/${path}`, {
    method: 'POST',
    body: { username, password },
  })
}

export const POST_LOGIN_KEY = 'strangsible_post_login'

// startOAuth2Login leaves the app for the provider: GET /api/v1/login/oauth2
// redirects to it, and the callback returns to the app root with the session
// cookie set (or ?login_error=1 on failure).
export function startOAuth2Login() {
  if (window.location.pathname === '/cli-login') {
    try {
      window.sessionStorage.setItem(
        POST_LOGIN_KEY,
        window.location.pathname + window.location.search,
      )
    } catch {
      // ignore storage errors
    }
  }
  window.location.assign(`${V1}/login/oauth2`)
}

// logout ends the session; failures are ignored (the cookie is cleared
// server-side, the UI just moves on to the login screen).
export async function logout() {
  try {
    await fetch(`${V1}/logout`, { method: 'POST' })
  } catch {
    // ignore
  }
}

// --- API tokens (global self-service) --------------------------------------
//
// A token is a global credential for the caller's account: it works against
// every project. The raw value is returned exactly once, at creation; only a
// display prefix is stored.

const tokenPath = (suffix = '') => `${V1}/tokens${suffix}`

// fetchTokens lists the caller's tokens. Throws with the server's message on
// 403/503 (no user account / no database).
export const fetchTokens = (signal) => apiJSON(tokenPath(), { signal })

// createToken returns { raw, token }; raw is the bearer value, shown once.
export function createToken(name, ttlHours) {
  return apiJSON(tokenPath(), {
    method: 'POST',
    body: { name, ttl_hours: ttlHours || 0 },
  })
}

// removeToken revokes one by name; a 404 (already gone) is not an error.
export async function removeToken(name) {
  const res = await fetch(tokenPath(`/${encodeURIComponent(name)}`), {
    method: 'DELETE',
  })
  if (!res.ok && res.status !== 404) throw await requestError(res)
}
