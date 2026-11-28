<template>
  <p v-if="!groups.length" class="text-sm text-gray-600 dark:text-gray-400">{{ t('version.history.noStages') }}</p>
  <ol v-else class="space-y-4 border-l border-gray-300 pl-4 dark:border-dark-600">
    <li v-for="group in groups" :key="group.phase" class="relative min-w-0">
      <span class="absolute -left-[21px] top-1.5 size-2.5 rounded-full border-2 border-white bg-gray-500 dark:border-dark-800 dark:bg-gray-400" aria-hidden="true" />
      <h4 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t(`version.history.phase.${group.phase}`) }}</h4>
      <ul class="mt-1.5 space-y-2">
        <li v-for="{ event, link } in group.entries" :key="event.id" class="min-w-0 text-xs">
          <div class="flex flex-wrap items-baseline gap-x-2 gap-y-1">
            <span class="break-words font-medium text-gray-900 dark:text-white">{{ stageLabel(event.stage) }}</span>
            <span :class="updateOutcomeColors[event.status]">{{ t(`version.history.status.${event.status}`) }}</span>
            <time class="text-gray-600 dark:text-gray-400" :datetime="event.occurred_at">
              {{ formatDateTime(event.occurred_at, undefined, locale) }}
            </time>
          </div>
          <p v-if="event.message" class="mt-0.5 break-words text-gray-700 dark:text-gray-300">{{ event.message }}</p>
          <a
            v-if="link"
            :href="link"
            target="_blank"
            rel="noopener noreferrer"
            class="mt-0.5 inline-block rounded text-primary-700 underline underline-offset-2 focus-visible:ring-2 focus-visible:ring-primary-500 dark:text-primary-400"
          >{{ t('version.history.sourceLink') }}</a>
        </li>
      </ul>
    </li>
  </ol>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { UpdateEvent } from '@/api/admin/system'
import { formatDateTime } from '@/utils/format'
import { sanitizeUrl } from '@/utils/url'
import { updateOutcomeColors } from '@/utils/updateHistory'

const props = defineProps<{ events: UpdateEvent[] }>()
const { t, te, locale } = useI18n()

const phases = {
  checks: ['approval', 'preflight', 'milestone', 'merge_preflight', 'upstream_sync', 'upstream_prepare', 'tag_validation', 'branch_ci_gate', 'test', 'frontend', 'shell', 'golangci_lint', 'release_helpers', 'unit_tests', 'integration_tests', 'package', 'image_build', 'container_verification'],
  publish: ['publish', 'upstream_push', 'ghcr_push', 'release_publish'],
  deploy: ['discovery', 'retain_previous', 'pull', 'revalidate', 'switch'],
  verify: ['health'],
  rollback: ['rollback'],
  other: []
} as const
type Phase = keyof typeof phases
const phaseOrder = Object.keys(phases) as Phase[]
const phaseByStage = new Map<string, Phase>(phaseOrder.flatMap(phase =>
  phases[phase].map(stage => [stage, phase] as const)
))

const groups = computed(() => {
  const sorted = [...props.events].sort((left, right) =>
    Date.parse(left.occurred_at) - Date.parse(right.occurred_at) || left.id.localeCompare(right.id)
  )
  return phaseOrder.map(phase => ({ phase, entries: sorted.flatMap(event => {
    const eventPhase = phaseByStage.get(event.stage) || (event.stage.startsWith('advisory_') ? 'checks' : 'other')
    return eventPhase === phase ? [{ event, link: sanitizeUrl(event.url || '') }] : []
  }) })).filter(group => group.entries.length)
})

function stageLabel(stage: string) {
  if (stage.startsWith('advisory_')) return t('version.history.advisory')
  const key = `version.history.stage.${stage}`
  return te(key) ? t(key) : stage.replace(/_/g, ' ')
}
</script>
