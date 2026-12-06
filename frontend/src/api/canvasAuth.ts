import axios from 'axios'
import { refreshAuthTokens } from './tokenRefresh'

function storedAccount(): string | null {
  try {
    const id = JSON.parse(localStorage.getItem('auth_user') || 'null')?.id
    return id ? String(id) : null
  } catch {
    return null
  }
}

export async function fetchCanvas(input: RequestInfo | URL, init?: RequestInit, expectedAccount?: string): Promise<Response> {
  const request = new Request(typeof input === 'string' ? new URL(input, location.origin) : input, init)
  const target = new URL(request.url)
  if (target.origin !== location.origin || !target.pathname.startsWith('/api/v1/canvas/workbench/')) {
    throw new Error('Invalid Canvas request target')
  }

  const account = storedAccount()
  const token = localStorage.getItem('auth_token')
  const refreshToken = localStorage.getItem('refresh_token')
  if (!token || !account || (expectedAccount && account !== expectedAccount)) return new Response(null, { status: 401 })

  const send = (accessToken: string, body: Request) => {
    const headers = new Headers(body.headers)
    headers.set('Authorization', `Bearer ${accessToken}`)
    return fetch(body, { headers, credentials: 'omit', redirect: 'error', cache: 'no-store' })
  }
  let replayed = false
  try {
    const response = await send(token, request.clone())
    if (response.status !== 401) return response
    const failure = await response.clone().json().catch(() => null)
    if (account !== storedAccount()) return response
    if (failure?.code === 'TOKEN_EXPIRED' && refreshToken) {
      try {
        const refreshed = await refreshAuthTokens({ failedAccessToken: token })
        if (account !== storedAccount() || refreshed.access_token !== localStorage.getItem('auth_token')) return response
        void response.body?.cancel().catch(() => undefined)
        replayed = true
        return send(refreshed.access_token, request)
      } catch (error) {
        if (!axios.isAxiosError(error) || ![400, 401, 403].includes(error.response?.status ?? 0)) throw error
      }
    } else if (!['TOKEN_EXPIRED', 'INVALID_TOKEN', 'TOKEN_REVOKED', 'USER_NOT_FOUND', 'USER_INACTIVE', 'SESSION_REVOKED', 'SESSION_BINDING_MISMATCH'].includes(failure?.code)) {
      return response
    }

    if (account === storedAccount() && token === localStorage.getItem('auth_token') && refreshToken === localStorage.getItem('refresh_token')) {
      for (const key of ['auth_token', 'refresh_token', 'auth_user', 'token_expires_at']) localStorage.removeItem(key)
    }
    return response
  } finally {
    if (!replayed) void request.body?.cancel().catch(() => undefined)
  }
}
