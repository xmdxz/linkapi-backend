import { afterEach, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { createPinia } from 'pinia'
import { reactive } from 'vue'
import type { ReleaseInfo } from '@/api/admin/system'
import en from '@/i18n/locales/en/misc'
import VersionBadge from '../VersionBadge.vue'

vi.mock('@/stores', () => ({
  useAuthStore: () => ({ isAdmin: true }),
  useAppStore: () => appStore
}))

const customReleases = 'https://github.com/example/linkapi-backend/releases/tag/v'
const appStore = reactive({
  updateMode: 'compose',
  currentVersion: '0.2.26-c.1.3',
  latestVersion: '0.2.26-c.1.3',
  customReleaseUrl: `${customReleases}0.2.26-c.1.3`,
  versionLoading: false,
  hasUpdate: false,
  releaseInfo: null as ReleaseInfo | null,
  fetchVersion: vi.fn()
})

enableAutoUnmount(afterEach)

it('keeps both release notes links visible before and after installation', async () => {
  const wrapper = mount(VersionBadge, {
    global: {
      plugins: [createPinia(), createI18n({ legacy: false, locale: 'en', messages: { en } })],
      stubs: { Icon: true, CurrentVersionHistory: true }
    }
  })
  await wrapper.get('button').trigger('click')
  const links = () => wrapper.findAll('a').map(link => link.attributes('href'))
  const official = 'https://github.com/Wei-Shaw/sub2api/releases/tag/v0.2.26'
  const candidate = `${customReleases}0.2.26-c.1.4`
  expect(links()).toEqual([appStore.customReleaseUrl, official])

  Object.assign(appStore, {
    hasUpdate: true,
    latestVersion: '0.2.26-c.1.4',
    releaseInfo: { html_url: candidate }
  })
  await wrapper.vm.$nextTick()
  expect(links()).toEqual([candidate, official])

  Object.assign(appStore, {
    hasUpdate: false,
    currentVersion: appStore.latestVersion,
    customReleaseUrl: candidate,
    releaseInfo: null
  })
  await wrapper.vm.$nextTick()
  expect(links()).toEqual([candidate, official])
})
