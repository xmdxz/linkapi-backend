import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import { getUpdateAttempts, type UpdateAttempt } from '@/api/admin/system'
import en from '@/i18n/locales/en/misc'
import UpdateHistoryView from '../UpdateHistoryView.vue'

vi.mock('@/api/admin/system', () => ({ getUpdateAttempts: vi.fn() }))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<main><slot /></main>' } }))
enableAutoUnmount(afterEach)
beforeEach(() => vi.mocked(getUpdateAttempts).mockReset())

const version = '1.2.3-c.1.0'
const attempt: UpdateAttempt = {
  source: 'install', version, operation_id: 'install-1', outcome: 'failed',
  occurred_at: '2026-11-28T00:00:00Z', events: [{
    id: 'rollback-1', source: 'install', version, operation_id: 'install-1', stage: 'rollback',
    status: 'succeeded', message: 'Previous image restored.', occurred_at: '2026-11-28T00:00:00Z'
  }]
}

async function mountHistory(query = '') {
  const router = createRouter({ history: createMemoryHistory(), routes: [
    { path: '/admin/update-history', name: 'AdminUpdateHistory', component: UpdateHistoryView }
  ] })
  await router.push(`/admin/update-history${query}`)
  const wrapper = mount(UpdateHistoryView, {
    global: { plugins: [router, createI18n({ legacy: false, locale: 'en', messages: { en } })] }
  })
  await flushPromises()
  return { router, wrapper }
}

it('continues a filtered version ledger across cursor pages and keeps rollback separate from the attempt outcome', async () => {
  vi.mocked(getUpdateAttempts)
    .mockResolvedValueOnce({ attempts: [attempt], next_cursor: 'next', sync_failed: true })
    .mockRejectedValueOnce(new Error('pagination failed'))
    .mockResolvedValueOnce({ attempts: [attempt, { ...attempt, version: `v${version}`, operation_id: 'install-2', outcome: 'warning', events: [] }], sync_failed: false })

  const { wrapper } = await mountHistory(`?version=v${version}`)
  const filters = { scope: 'versions', version: `v${version}` }
  expect(getUpdateAttempts).toHaveBeenNthCalledWith(1, expect.objectContaining(filters), expect.any(AbortSignal))
  expect(wrapper.get('h2').text()).toBe(version)
  expect(wrapper.get('summary').text()).toContain('Failed')
  expect(wrapper.text()).toContain('Showing saved events only')
  expect(wrapper.text()).not.toContain('Previous image restored.')
  const details = wrapper.get('details')
  details.element.open = true
  await details.trigger('toggle')
  expect(details.text()).toContain('Operation: install-1')
  expect(details.text()).toContain('Previous image restored.')
  expect(details.get('summary').text()).toContain('Failed')

  const pagination = wrapper.get('section > div.flex.justify-center > button')
  await pagination.trigger('click')
  await flushPromises()
  expect(wrapper.get('[role=alert]').text()).toContain('Could not load more attempts')
  expect(wrapper.findAll('summary')).toHaveLength(1)

  await pagination.trigger('click')
  await flushPromises()
  expect(getUpdateAttempts).toHaveBeenNthCalledWith(3, expect.objectContaining({ ...filters, cursor: 'next' }), expect.any(AbortSignal))
  expect(wrapper.findAll('h2')).toHaveLength(1)
  expect(wrapper.findAll('summary')).toHaveLength(2)
  expect(wrapper.text()).toContain('Warning')
  expect(wrapper.text()).not.toContain('Load more attempts')
})

it('switches to branch CI without a version and applies inclusive/exclusive local date bounds', async () => {
  vi.mocked(getUpdateAttempts).mockResolvedValue({ attempts: [], sync_failed: false })
  const { router, wrapper } = await mountHistory(`?version=${version}`)
  const branchLink = wrapper.get('a[href*="scope=branch"]')
  await branchLink.trigger('click')
  await flushPromises()
  expect(router.currentRoute.value.query).toEqual({ scope: 'branch' })
  expect(getUpdateAttempts).toHaveBeenLastCalledWith(expect.objectContaining({ scope: 'branch', version: undefined }), expect.any(AbortSignal))
  expect(wrapper.find('input[type=text]').exists()).toBe(false)

  const [from, to] = wrapper.findAll('input[type=date]')
  await from.setValue('2026-11-28')
  await to.setValue('2026-11-28')
  await wrapper.get('form').trigger('submit')
  expect(wrapper.get('[role=alert]').text()).toContain('end date must be after')
  expect(getUpdateAttempts).toHaveBeenCalledTimes(2)

  await to.setValue('2026-11-30')
  await wrapper.get('select').setValue('warning')
  await wrapper.get('form').trigger('submit')
  await flushPromises()
  expect(getUpdateAttempts).toHaveBeenLastCalledWith({
    scope: 'branch', version: undefined, outcome: 'warning',
    from: new Date(2026, 10, 28).toISOString(), to: new Date(2026, 10, 30).toISOString()
  }, expect.any(AbortSignal))
})

it('discards an in-flight cursor page when filters change', async () => {
  let complete: ((page: Awaited<ReturnType<typeof getUpdateAttempts>>) => void) | undefined
  vi.mocked(getUpdateAttempts)
    .mockResolvedValueOnce({ attempts: [attempt], next_cursor: 'stale-cursor', sync_failed: false })
    .mockImplementationOnce(() => new Promise(resolve => { complete = resolve }))
    .mockResolvedValueOnce({ attempts: [], sync_failed: false })
  const { wrapper } = await mountHistory()
  await wrapper.get('section > div.flex.justify-center > button').trigger('click')
  const staleSignal = vi.mocked(getUpdateAttempts).mock.calls[1][1]
  await wrapper.get('a[href*="scope=branch"]').trigger('click')
  await flushPromises()
  complete?.({ attempts: [attempt], next_cursor: 'old', sync_failed: true })
  await flushPromises()

  expect(staleSignal?.aborted).toBe(true)
  expect(wrapper.find('summary').exists()).toBe(false)
  expect(wrapper.text()).not.toContain('Showing saved events only')
  expect(wrapper.text()).not.toContain('Load more attempts')
})
