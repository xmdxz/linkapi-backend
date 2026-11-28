<template>
  <section class="border-t border-gray-200 px-4 py-3 dark:border-dark-700" :aria-label="t('version.history.currentAttempt')">
    <h3 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('version.history.currentAttempt') }}</h3>
    <div v-if="attempt" class="mt-1 text-xs">
      <div class="flex flex-wrap items-baseline justify-between gap-x-2">
        <span>{{ t(`version.history.source.${attempt.source}`) }}</span>
        <span class="font-medium" :class="updateOutcomeColors[attempt.outcome]">
          {{ t(`version.history.status.${attempt.outcome}`) }}
        </span>
      </div>
      <time class="text-gray-600 dark:text-gray-400" :datetime="attempt.occurred_at">
        {{ formatDateTime(attempt.occurred_at, undefined, locale) }}
      </time>
    </div>
    <p v-if="notice" role="status" class="mt-1 text-xs text-gray-600 dark:text-gray-300">{{ notice }}</p>
    <p v-if="syncFailed" role="status" class="mt-1 text-xs text-amber-700 dark:text-amber-300">
      {{ t('version.history.syncFailed') }}
    </p>
    <RouterLink
      :to="{ name: 'AdminUpdateHistory', query: version ? { version } : {} }"
      class="mt-2 inline-flex min-h-8 items-center rounded text-xs font-medium text-primary-700 underline underline-offset-2 focus-visible:ring-2 focus-visible:ring-primary-500 dark:text-primary-400"
      @click="emit('navigate', $event)"
    >{{ t('version.history.link') }}</RouterLink>
  </section>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { RouterLink } from 'vue-router'
import { getUpdateAttempts, type UpdateAttempt } from '@/api/admin/system'
import { formatDateTime } from '@/utils/format'
import { normalizeUpdateVersion, updateOutcomeColors } from '@/utils/updateHistory'

const props = defineProps<{ version: string; refreshKey: number; versionLoading: boolean }>()
const emit = defineEmits<{ navigate: [event: MouseEvent] }>()
const { t, locale } = useI18n()
const attempt = ref<UpdateAttempt>()
const loading = ref(false)
const failed = ref(false)
const syncFailed = ref(false)

const notice = computed(() => {
  if (props.versionLoading || loading.value) return t('version.history.loading')
  if (!props.version) return t('version.history.versionUnknown')
  if (failed.value) return t('version.history.loadFailed')
  if (!attempt.value) return t('version.history.currentEmpty')
  return ''
})

watch(() => [props.version, props.versionLoading, props.refreshKey] as const, async ([version, versionLoading], _previous, onCleanup) => {
  attempt.value = undefined
  loading.value = false
  failed.value = false
  syncFailed.value = false
  if (!version || versionLoading) return

  const controller = new AbortController()
  onCleanup(() => controller.abort())
  loading.value = true
  try {
    const history = await getUpdateAttempts({ scope: 'versions', version, limit: 1 }, controller.signal)
    if (controller.signal.aborted) return
    attempt.value = history.attempts.find(record =>
      record.version && normalizeUpdateVersion(record.version) === normalizeUpdateVersion(version)
    )
    syncFailed.value = history.sync_failed
  } catch {
    if (!controller.signal.aborted) failed.value = true
  } finally {
    if (!controller.signal.aborted) loading.value = false
  }
}, { immediate: true })
</script>
