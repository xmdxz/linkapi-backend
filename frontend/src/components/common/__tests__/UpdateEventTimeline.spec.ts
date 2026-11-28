import { afterEach, expect, it } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import type { UpdateEvent } from '@/api/admin/system'
import en from '@/i18n/locales/en/misc'
import zh from '@/i18n/locales/zh/misc'
import UpdateEventTimeline from '../UpdateEventTimeline.vue'

enableAutoUnmount(afterEach)

it('separates advisory warnings, failed verification and successful rollback', async () => {
  const url = 'https://github.com/owner/repo/actions/runs/1/attempts/2'
  const event: UpdateEvent = {
    id: 'warning', source: 'install', operation_id: 'attempt-1', version: '1.2.3-c.1.0',
    stage: 'advisory_optional-check', status: 'warning', message: 'Optional check found an issue.',
    url, occurred_at: '2026-11-28T00:00:00Z'
  }
  const i18n = createI18n({ legacy: false, locale: 'en', messages: { en, zh } })
  const wrapper = mount(UpdateEventTimeline, {
    props: { events: [
      { ...event, id: 'rollback', stage: 'rollback', status: 'succeeded', url: undefined },
      { ...event, id: 'health', stage: 'health', status: 'failed', url: 'javascript:alert(1)' },
      event
    ] },
    global: { plugins: [i18n] }
  })

  expect(wrapper.findAll('h4').map(heading => heading.text())).toEqual(['Build and checks', 'Verify', 'Rollback'])
  expect(wrapper.findAll('ul li div').map(row => row.findAll('span').map(span => span.text()))).toEqual([
    ['Advisory check', 'Warning'], ['Verify health', 'Failed'], ['Rollback', 'Passed']
  ])
  expect(wrapper.text()).toContain('Optional check found an issue.')
  expect(wrapper.get('time').attributes('datetime')).toBe(event.occurred_at)
  expect(wrapper.findAll('a')).toHaveLength(1)
  expect(wrapper.get('a').attributes()).toMatchObject({ href: url, rel: 'noopener noreferrer' })

  i18n.global.locale.value = 'zh'
  await wrapper.vm.$nextTick()
  expect(wrapper.text()).toContain('提示性检查')
  expect(wrapper.text()).toContain('警告')
})
