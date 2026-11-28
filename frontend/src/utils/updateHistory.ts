import type { UpdateAttempt, UpdateOutcome } from '@/api/admin/system'

export function normalizeUpdateVersion(version: string): string {
  return version.trim().replace(/^v(?=\d)/, '')
}

export function updateAttemptKey(attempt: UpdateAttempt): string {
  return JSON.stringify([attempt.source, normalizeUpdateVersion(attempt.version), attempt.operation_id])
}

export const updateOutcomeColors: Partial<Record<UpdateOutcome, string>> = {
  failed: 'text-red-700 dark:text-red-300',
  warning: 'text-amber-700 dark:text-amber-300',
  succeeded: 'text-green-700 dark:text-green-300',
  running: 'text-primary-700 dark:text-primary-300'
}
