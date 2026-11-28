import { expect, it, vi } from 'vitest'
import { getUpdateAttempts } from '@/api/admin/system'

const { get } = vi.hoisted(() => ({ get: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: { get } }))

it('sends attempt-view parameters and returns the cursor response unchanged', async () => {
  const response = { attempts: [], next_cursor: 'opaque+cursor=', sync_failed: true }
  const filters = {
    scope: 'versions', version: 'v1.2.3-c.1.0', outcome: 'failed', limit: 12,
    from: '2026-11-28T00:00:00.000Z', to: '2026-11-30T00:00:00.000Z', cursor: 'incoming+cursor='
  } as const
  const { signal } = new AbortController()
  get.mockResolvedValue({ data: response })

  await expect(getUpdateAttempts(filters, signal)).resolves.toEqual(response)
  expect(get).toHaveBeenCalledWith('/admin/system/update-events', { params: { ...filters, view: 'attempts' }, signal })
})
