<template>
  <AppLayout>
    <section class="mx-auto max-w-6xl space-y-4" :aria-label="t('version.history.title')">
      <nav class="flex flex-wrap gap-4 border-b border-gray-200 dark:border-dark-700" :aria-label="t('version.history.scope')">
        <RouterLink
          v-for="scope in scopes"
          :key="scope"
          :to="{ name: 'AdminUpdateHistory', query: scopeQuery(scope) }"
          :aria-current="activeScope === scope ? 'page' : undefined"
          class="inline-flex min-h-11 items-center border-b-2 px-1 text-sm font-semibold focus-visible:ring-2 focus-visible:ring-primary-500"
          :class="activeScope === scope ? 'border-primary-600 text-primary-700 dark:text-primary-300' : 'border-transparent text-gray-600 hover:text-gray-900 dark:text-gray-400 dark:hover:text-white'"
        >{{ t(`version.history.scopes.${scope}`) }}</RouterLink>
      </nav>

      <form class="flex flex-wrap items-end gap-3" @submit.prevent="applyFilters">
        <label v-if="activeScope === 'versions'" class="min-w-36 flex-1 text-sm font-medium">
          {{ t('version.history.versionFilter') }}
          <input v-model="draft.version" class="input mt-1 w-full" type="text" :placeholder="t('version.history.allVersions')" />
        </label>
        <label class="min-w-36 flex-1 text-sm font-medium">
          {{ t('version.history.outcome') }}
          <select v-model="draft.outcome" class="input mt-1 w-full">
            <option value="">{{ t('version.history.allOutcomes') }}</option>
            <option v-for="outcome in outcomes" :key="outcome" :value="outcome">{{ t(`version.history.status.${outcome}`) }}</option>
          </select>
        </label>
        <label class="min-w-36 flex-1 text-sm font-medium">
          {{ t('version.history.fromDate') }}
          <input v-model="draft.from" type="date" class="input mt-1 w-full" />
        </label>
        <label class="min-w-36 flex-1 text-sm font-medium">
          {{ t('version.history.beforeDate') }}
          <input v-model="draft.to" type="date" class="input mt-1 w-full" />
        </label>
        <button class="btn btn-primary" type="submit">{{ t('version.history.applyFilters') }}</button>
        <button class="btn btn-secondary" type="button" @click="clearFilters">{{ t('version.history.clearFilters') }}</button>
        <p v-if="invalidRange" role="alert" class="w-full text-sm text-red-700 dark:text-red-300">{{ t('version.history.invalidRange') }}</p>
      </form>

      <p v-if="syncFailed" role="status" class="rounded border-l-2 border-amber-500 bg-amber-50 px-3 py-2 text-sm text-amber-800 dark:bg-amber-950 dark:text-amber-200">
        {{ t('version.history.syncFailed') }}
      </p>
      <div v-if="failed" role="alert" class="flex flex-wrap items-center gap-3 text-sm text-red-700 dark:text-red-300">
        <p>{{ t(failed === 'more' ? 'version.history.moreFailed' : 'version.history.loadFailed') }}</p>
        <button v-if="failed === 'initial'" class="btn btn-secondary" type="button" @click="refreshKey++">{{ t('version.retry') }}</button>
      </div>
      <p v-if="loading" role="status" class="text-sm text-gray-600 dark:text-gray-400">{{ t('version.history.loading') }}</p>
      <p v-else-if="!failed && !invalidRange && !groups.length" role="status" class="text-sm text-gray-600 dark:text-gray-400">{{ t('version.history.empty') }}</p>

      <section v-for="group in groups" :key="group.version" class="overflow-hidden rounded-lg border border-gray-200 bg-white dark:border-dark-700 dark:bg-dark-800">
        <h2 class="break-all border-b border-gray-200 bg-gray-50 px-4 py-2.5 text-base font-semibold tabular-nums text-gray-900 dark:border-dark-700 dark:bg-dark-900 dark:text-white">
          {{ group.version || t(activeScope === 'branch' ? 'version.history.branchCI' : 'version.history.stage.upstream_sync') }}
        </h2>
        <div class="divide-y divide-gray-200 dark:divide-dark-700">
          <details v-for="attempt in group.attempts" :key="updateAttemptKey(attempt)" class="group" @toggle="trackExpanded(attempt, $event)">
            <summary class="grid cursor-pointer list-none grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1 px-4 py-3 text-sm hover:bg-gray-50 focus-visible:outline focus-visible:-outline-offset-2 focus-visible:outline-primary-500 sm:grid-cols-[minmax(0,1fr)_9rem_12rem_auto] dark:hover:bg-dark-700 [&::-webkit-details-marker]:hidden">
              <span class="font-medium text-gray-900 dark:text-white">
                {{ t(activeScope === 'branch' ? 'version.history.stage.branch_ci' : `version.history.source.${attempt.source}`) }}
              </span>
              <span class="col-start-2 row-start-2 justify-self-end font-medium sm:col-auto sm:row-auto sm:justify-self-start" :class="updateOutcomeColors[attempt.outcome]">
                {{ t(`version.history.status.${attempt.outcome}`) }}
              </span>
              <time class="col-start-1 row-start-2 tabular-nums text-gray-600 sm:col-auto sm:row-auto dark:text-gray-400" :datetime="attempt.occurred_at">
                {{ formatDateTime(attempt.occurred_at, undefined, locale) }}
              </time>
              <Icon name="chevronDown" size="sm" aria-hidden="true" class="col-start-2 row-start-1 justify-self-end group-open:rotate-180 sm:col-auto sm:row-auto" />
            </summary>
            <div v-if="expanded.has(updateAttemptKey(attempt))" class="border-t border-gray-100 px-4 py-4 dark:border-dark-700">
              <p v-if="attempt.operation_id" class="mb-3 break-all text-xs text-gray-600 dark:text-gray-400">{{ t('version.history.operation', { id: attempt.operation_id }) }}</p>
              <UpdateEventTimeline :events="attempt.events" />
            </div>
          </details>
        </div>
      </section>

      <div v-if="nextCursor" class="flex justify-center">
        <button class="btn btn-secondary" type="button" :disabled="loadingMore" @click="loadMore">
          {{ t(loadingMore ? 'version.history.loading' : failed === 'more' ? 'version.retry' : 'version.history.loadMore') }}
        </button>
      </div>
    </section>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { RouterLink, useRoute, useRouter, type LocationQueryRaw } from 'vue-router'
import { getUpdateAttempts, type UpdateAttempt, type UpdateAttemptFilters, type UpdateHistoryScope, type UpdateOutcome } from '@/api/admin/system'
import UpdateEventTimeline from '@/components/common/UpdateEventTimeline.vue'
import Icon from '@/components/icons/Icon.vue'
import AppLayout from '@/components/layout/AppLayout.vue'
import { formatDateTime } from '@/utils/format'
import { normalizeUpdateVersion, updateAttemptKey, updateOutcomeColors } from '@/utils/updateHistory'

const { t, locale } = useI18n()
const route = useRoute()
const router = useRouter()
const scopes: UpdateHistoryScope[] = ['versions', 'branch']
const outcomes: UpdateOutcome[] = ['succeeded', 'failed', 'warning', 'running', 'queued', 'skipped']
const activeScope = computed<UpdateHistoryScope>(() => route.query.scope === 'branch' ? 'branch' : 'versions')

function queryValue(key: string): string {
  const value = route.query[key]
  return typeof value === 'string' ? value.trim() : ''
}

function localDateToRFC3339(value: string): string | undefined {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(value)) return
  const calendarDate = new Date(`${value}T00:00:00Z`)
  if (Number.isNaN(calendarDate.getTime()) || calendarDate.toISOString().slice(0, 10) !== value) return
  const date = new Date(`${value}T00:00:00`)
  if (!Number.isNaN(date.getTime())) return date.toISOString()
}

const applied = computed(() => {
  const outcome: UpdateOutcome | '' = outcomes.find(option => option === queryValue('outcome')) || ''
  return {
    version: activeScope.value === 'versions' ? queryValue('version') : '',
    outcome,
    from: localDateToRFC3339(queryValue('from')) ? queryValue('from') : '',
    to: localDateToRFC3339(queryValue('to')) ? queryValue('to') : ''
  }
})
const draft = reactive({ ...applied.value })
const invalidRange = ref(false)
const refreshKey = ref(0)
const attempts = ref<UpdateAttempt[]>([])
const expanded = reactive(new Set<string>())
const loading = ref(false)
const loadingMore = ref(false)
const failed = ref<'initial' | 'more'>()
const syncFailed = ref(false)
const nextCursor = ref<string>()
let controller: AbortController | undefined

const groups = computed(() => {
  const byVersion = new Map<string, UpdateAttempt[]>()
  for (const attempt of attempts.value) {
    const version = activeScope.value === 'branch' ? '' : normalizeUpdateVersion(attempt.version)
    const entries = byVersion.get(version)
    if (entries) entries.push(attempt)
    else byVersion.set(version, [attempt])
  }
  return [...byVersion].map(([version, attempts]) => ({ version, attempts }))
})

function trackExpanded(attempt: UpdateAttempt, event: Event) {
  const key = updateAttemptKey(attempt)
  if ((event.currentTarget as HTMLDetailsElement).open) expanded.add(key)
  else expanded.delete(key)
}

function filterQuery(scope: UpdateHistoryScope, filters: typeof draft): LocationQueryRaw {
  return {
    ...(scope === 'branch' ? { scope } : filters.version.trim() ? { version: filters.version.trim() } : {}),
    ...(filters.outcome ? { outcome: filters.outcome } : {}),
    ...(filters.from ? { from: filters.from } : {}),
    ...(filters.to ? { to: filters.to } : {})
  }
}

function scopeQuery(scope: UpdateHistoryScope): LocationQueryRaw {
  return filterQuery(scope, applied.value)
}

function navigate(query: LocationQueryRaw) {
  const target = { name: 'AdminUpdateHistory', query }
  if (router.resolve(target).fullPath === route.fullPath) refreshKey.value++
  else void router.push(target)
}

function applyFilters() {
  invalidRange.value = !!(draft.from && draft.to && draft.from >= draft.to)
  if (!invalidRange.value) navigate(filterQuery(activeScope.value, draft))
}

function clearFilters() {
  navigate(filterQuery(activeScope.value, { version: '', outcome: '', from: '', to: '' }))
}

function requestFilters(): UpdateAttemptFilters {
  const { version, outcome, from, to } = applied.value
  return {
    scope: activeScope.value,
    version: version || undefined,
    outcome: outcome || undefined,
    from: localDateToRFC3339(from),
    to: localDateToRFC3339(to)
  }
}

async function loadPage(filters: UpdateAttemptFilters, signal: AbortSignal, cursor?: string) {
  if (cursor) loadingMore.value = true
  else loading.value = true
  failed.value = undefined
  try {
    const page = await getUpdateAttempts(cursor ? { ...filters, cursor } : filters, signal)
    if (signal.aborted) return
    const combined = new Map(attempts.value.map(attempt => [updateAttemptKey(attempt), attempt]))
    for (const attempt of page.attempts) combined.set(updateAttemptKey(attempt), attempt)
    attempts.value = [...combined.values()]
    syncFailed.value = page.sync_failed
    nextCursor.value = page.next_cursor === cursor ? undefined : page.next_cursor
  } catch {
    if (!signal.aborted) failed.value = cursor ? 'more' : 'initial'
  } finally {
    if (!signal.aborted) {
      loading.value = false
      loadingMore.value = false
    }
  }
}

function loadMore() {
  if (nextCursor.value && controller && !loadingMore.value) {
    void loadPage(requestFilters(), controller.signal, nextCursor.value)
  }
}

watch([activeScope, applied, refreshKey], (_values, _previous, onCleanup) => {
  const request = new AbortController()
  controller = request
  onCleanup(() => request.abort())
  Object.assign(draft, applied.value)
  const { from, to } = applied.value
  invalidRange.value = !!(from && to && from >= to)
  attempts.value = []
  expanded.clear()
  nextCursor.value = undefined
  syncFailed.value = false
  failed.value = undefined
  loading.value = false
  loadingMore.value = false
  if (!invalidRange.value) void loadPage(requestFilters(), request.signal)
}, { immediate: true })
</script>
