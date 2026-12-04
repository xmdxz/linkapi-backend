<template>
  <AppLayout>
    <section class="card mx-auto max-w-xl space-y-4 p-6 sm:p-8">
      <h1 class="text-xl font-semibold">{{ t('nav.canvas') }}</h1>
      <p>{{ copy.description }}</p>
      <p v-if="error" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ error }}</p>
      <button v-if="origin" type="button" class="btn btn-primary" :disabled="busy" @click="openCanvas">
        {{ copy.open }}
      </button>
      <p v-else>{{ copy.unavailable }}</p>
    </section>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRoute } from 'vue-router'
import { useI18n } from 'vue-i18n'
import api from '@/api/client'
import AppLayout from '@/components/layout/AppLayout.vue'
import { useAppStore } from '@/stores/app'

const route = useRoute()
const app = useAppStore()
const { t, locale } = useI18n()
const origin = computed(() => app.cachedPublicSettings?.canvas_origin)
const busy = ref(false)
const error = ref('')
const copy = computed(() => locale.value.startsWith('zh') ? {
  description: '使用本站账户和额度生图。画布作品保存在当前浏览器。',
  open: '打开画布',
  unavailable: '画布尚未启用。',
  failed: '无法打开画布，请重试。'
} : {
  description: 'Generate images with your site account and balance. Canvas projects stay in this browser.',
  open: 'Open Canvas',
  unavailable: 'Canvas is not enabled.',
  failed: 'Could not open Canvas. Please try again.'
})

function openCanvas() {
  if (origin.value) window.location.assign(`${origin.value}/#signin&portal=${encodeURIComponent(window.location.origin)}`)
}

onMounted(async () => {
  if (!origin.value) await app.fetchPublicSettings().catch(() => undefined)
  const challenge = route.query.challenge
  if (!origin.value || typeof challenge !== 'string' || !/^[A-Za-z0-9_-]{43}$/.test(challenge)) return
  busy.value = true
  try {
    const { data } = await api.post<{ url: string }>('/canvas/authorize', { challenge })
    const target = new URL(data.url)
    if (target.origin !== origin.value || target.pathname !== '/' || target.search || !/^#code=[A-Za-z0-9_-]{43}$/.test(target.hash)) {
      throw new Error(copy.value.failed)
    }
    window.location.replace(target.href)
  } catch (err) {
    const message = (err as { message?: unknown })?.message
    error.value = typeof message === 'string' ? message : copy.value.failed
  } finally {
    busy.value = false
  }
})
</script>
