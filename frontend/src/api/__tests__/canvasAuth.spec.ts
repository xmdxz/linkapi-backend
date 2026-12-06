import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fetchCanvas } from '../canvasAuth'
import { refreshAuthTokens } from '../tokenRefresh'

vi.mock('../tokenRefresh', () => ({ refreshAuthTokens: vi.fn() }))

const endpoint = '/api/v1/canvas/workbench/accounts/7/groups/1/v1/chat/completions'
const send = vi.fn<typeof fetch>()
const refresh = vi.mocked(refreshAuthTokens)

describe('same-origin Canvas authentication', () => {
  beforeEach(() => {
    localStorage.setItem('auth_user', '{"id":7}')
    localStorage.setItem('auth_token', 'old-access')
    localStorage.setItem('refresh_token', 'old-refresh')
    send.mockReset()
    refresh.mockReset()
    vi.stubGlobal('fetch', send)
  })

  afterEach(() => {
    localStorage.clear()
    vi.unstubAllGlobals()
  })

  it('does not send a JWT to the standalone endpoint or another origin', async () => {
    await expect(fetchCanvas('/api/v1/canvas/session')).rejects.toThrow('Invalid Canvas request target')
    await expect(fetchCanvas(`https://canvas.example.test${endpoint}`)).rejects.toThrow('Invalid Canvas request target')
    expect(send).not.toHaveBeenCalled()
  })

  it('refreshes an expired JWT and retries the same request once', async () => {
    send.mockResolvedValueOnce(Response.json({ code: 'TOKEN_EXPIRED' }, { status: 401 }))
    send.mockResolvedValueOnce(Response.json({ success: true }))
    refresh.mockImplementationOnce(async () => {
      localStorage.setItem('auth_token', 'new-access')
      return { access_token: 'new-access', refresh_token: 'new-refresh', expires_in: 3600, token_type: 'Bearer' }
    })
    const body = '{"model":"example-model"}'
    const response = await fetchCanvas(endpoint, { method: 'POST', body }, '7')
    expect(response.ok).toBe(true)
    expect(send).toHaveBeenCalledTimes(2)
    expect(refresh).toHaveBeenCalledWith({ failedAccessToken: 'old-access' })
    const [first, second] = send.mock.calls
    expect(new Headers(first[1]?.headers).get('Authorization')).toBe('Bearer old-access')
    expect(new Headers(second[1]?.headers).get('Authorization')).toBe('Bearer new-access')
    expect(second[1]).toMatchObject({ credentials: 'omit', redirect: 'error' })
    expect(await (second[0] as Request).text()).toBe(body)
  })

  it('does not retry or clear the session on a workspace account mismatch', async () => {
    const skipped = await fetchCanvas(endpoint, undefined, '8')
    expect(skipped.status).toBe(401)
    expect(send).not.toHaveBeenCalled()
    send.mockResolvedValueOnce(Response.json({ code: 'CANVAS_ACCOUNT_CHANGED' }, { status: 401 }))
    expect((await fetchCanvas(endpoint, undefined, '7')).status).toBe(401)
    expect(refresh).not.toHaveBeenCalled()
    expect(localStorage.getItem('auth_token')).toBe('old-access')
  })
})
