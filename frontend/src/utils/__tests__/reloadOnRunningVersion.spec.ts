// @vitest-environment node
import { afterEach, describe, expect, it, vi } from 'vitest'
import { reloadOnRunningVersion } from '../reloadOnRunningVersion'

afterEach(() => vi.unstubAllGlobals())

describe('reloadOnRunningVersion', () => {
  it.each([
    [200, 'ok', '0.2.25-custom.4', true],
    [200, 'ok', '0.2.25-custom.3', false],
    [503, 'unavailable', '0.2.25-custom.4', false]
  ])('reloads only when the expected version is healthy (%i %s %s)', async (status, health, version, shouldReload) => {
    const reload = vi.fn()
    vi.stubGlobal('window', { location: { reload } })
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(Response.json({ status: health, version }, { status })))

    expect(await reloadOnRunningVersion('0.2.25-custom.4', new AbortController().signal)).toBe(shouldReload)
    expect(reload).toHaveBeenCalledTimes(shouldReload ? 1 : 0)
  })

  it('does not reload after the page stops tracking an update', async () => {
    const reload = vi.fn()
    const controller = new AbortController()
    vi.stubGlobal('window', { location: { reload } })
    vi.stubGlobal('fetch', vi.fn().mockImplementation(async () => {
      controller.abort()
      return Response.json({ status: 'ok', version: '0.2.25-custom.4' })
    }))

    expect(await reloadOnRunningVersion('0.2.25-custom.4', controller.signal)).toBe(false)
    expect(reload).not.toHaveBeenCalled()
  })
})
