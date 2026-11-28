import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import { getUpdateAttempts, type UpdateAttempt } from '@/api/admin/system'
import en from '@/i18n/locales/en/misc'
import CurrentVersionHistory from '../CurrentVersionHistory.vue'

vi.mock('@/api/admin/system', () => ({ getUpdateAttempts: vi.fn() }))
enableAutoUnmount(afterEach)
beforeEach(() => vi.mocked(getUpdateAttempts).mockReset())

const version = 'v1.2.3-c.1.0'
const attempt: UpdateAttempt = {
  source: 'install', version: '1.2.3-c.1.0', operation_id: 'local-1', outcome: 'warning',
  occurred_at: '2026-11-28T00:00:00Z', events: []
}

async function mountPopup(currentVersion = version, versionLoading = false) {
  const router = createRouter({ history: createMemoryHistory(), routes: [
    { path: '/', component: { template: '<div />' } },
    { path: '/admin/update-history', name: 'AdminUpdateHistory', component: { template: '<div />' } }
  ] })
  await router.push('/')
  return mount(CurrentVersionHistory, {
    props: { version: currentVersion, refreshKey: 0, versionLoading },
    global: { plugins: [router, createI18n({ legacy: false, locale: 'en', messages: { en } })] }
  })
}

it('queries one attempt using the exact server version and prefilters the history link', async () => {
  vi.mocked(getUpdateAttempts).mockResolvedValue({ attempts: [attempt], sync_failed: true })
  const wrapper = await mountPopup()
  await flushPromises()

  expect(getUpdateAttempts).toHaveBeenCalledWith({ scope: 'versions', version, limit: 1 }, expect.any(AbortSignal))
  expect(wrapper.get('a').attributes('href')).toBe(`/admin/update-history?version=${version}`)
  expect(wrapper.text()).toContain('Warning')
  expect(wrapper.text()).toContain('Showing saved events only')
  expect(wrapper.get('time').attributes('datetime')).toBe(attempt.occurred_at)
})

it('avoids global requests and hides a different custom suffix', async () => {
  vi.mocked(getUpdateAttempts).mockResolvedValue({ attempts: [{ ...attempt, version: '1.2.3-c.1.1' }], sync_failed: false })
  const wrapper = await mountPopup('')
  expect(getUpdateAttempts).not.toHaveBeenCalled()
  expect(wrapper.get('a').attributes('href')).toBe('/admin/update-history')

  await wrapper.setProps({ version, versionLoading: true })
  expect(getUpdateAttempts).not.toHaveBeenCalled()
  await wrapper.setProps({ versionLoading: false })
  await flushPromises()
  expect(wrapper.text()).toContain('No attempts recorded for the running version.')
  expect(wrapper.find('time').exists()).toBe(false)
})

it('discards an old response when the running version changes', async () => {
  let complete: ((page: Awaited<ReturnType<typeof getUpdateAttempts>>) => void) | undefined
  vi.mocked(getUpdateAttempts)
    .mockImplementationOnce(() => new Promise(resolve => { complete = resolve }))
    .mockResolvedValueOnce({ attempts: [], sync_failed: false })
  const wrapper = await mountPopup()
  const oldSignal = vi.mocked(getUpdateAttempts).mock.calls[0][1]
  await wrapper.setProps({ version: '1.2.4' })
  complete?.({ attempts: [attempt], sync_failed: true })
  await flushPromises()

  expect(oldSignal?.aborted).toBe(true)
  expect(wrapper.find('time').exists()).toBe(false)
  expect(wrapper.text()).not.toContain('Showing saved events only')
})
