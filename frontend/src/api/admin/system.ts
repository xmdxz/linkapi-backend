/**
 * System API endpoints for admin operations
 */

import { apiClient } from '../client'

export interface ReleaseInfo {
  name: string
  body: string
  published_at: string
  html_url: string
}

export interface VersionInfo {
  current_version: string
  latest_version: string
  has_update: boolean
  release_info?: ReleaseInfo
  custom_release_url?: string
  cached: boolean
  warning?: string
  build_type: string // "source" for manual builds, "release" for CI builds
  update_mode?: 'compose' | 'disabled'
  update_target?: string
  update_operation?: ComposeUpdateOperation
  blocking?: UpdateEvent
  upstream_check?: {
    version: string
    result: 'included' | 'clean' | 'conflict' | 'available'
    custom_commit?: string
    checked_at: string
  }
}

export type UpdateOutcome = 'queued' | 'running' | 'succeeded' | 'failed' | 'warning' | 'skipped'
export type UpdateHistoryScope = 'versions' | 'branch'

export interface UpdateEvent {
  id: string
  source: 'release' | 'install' | 'upstream'
  version: string
  operation_id: string
  stage: string
  status: UpdateOutcome
  message: string
  url?: string
  occurred_at: string
}

export interface UpdateAttempt {
  source: UpdateEvent['source']
  version: string
  operation_id: string
  outcome: UpdateOutcome
  occurred_at: string
  events: UpdateEvent[]
}

export interface UpdateAttemptFilters {
  scope?: UpdateHistoryScope
  version?: string
  outcome?: UpdateOutcome
  from?: string
  to?: string
  cursor?: string
  limit?: number
}

interface UpdateAttemptHistory {
  attempts: UpdateAttempt[]
  next_cursor?: string
  sync_failed: boolean
}

export async function getUpdateAttempts(
  filters: UpdateAttemptFilters,
  signal?: AbortSignal
): Promise<UpdateAttemptHistory> {
  const { data } = await apiClient.get<UpdateAttemptHistory>('/admin/system/update-events', {
    params: { ...filters, view: 'attempts' },
    signal
  })
  return data
}

export interface ComposeUpdateOperation {
  id: string
  version: string
  phase: 'queued' | 'pulling' | 'switching' | 'rolling_back' | 'succeeded' | 'failed' | 'rolled_back' | 'rollback_failed'
  message?: string
}

export interface ComposeUpdateRequest {
  operation_id: string
  target: string
}

/**
 * Get current version
 */
export async function getVersion(): Promise<{ version: string }> {
  const { data } = await apiClient.get<{ version: string }>('/admin/system/version')
  return data
}

/**
 * Check for updates
 * @param force - Force refresh from GitHub API
 */
export async function checkUpdates(force = false): Promise<VersionInfo> {
  const { data } = await apiClient.get<VersionInfo>('/admin/system/check-updates', {
    params: force ? { force: 'true' } : undefined
  })
  return data
}

export async function dispatchUpstreamSync(): Promise<void> {
  await apiClient.post('/admin/system/upstream-sync')
}

export interface UpdateResult {
  message: string
  need_restart: boolean
  update_operation?: ComposeUpdateOperation
}

export interface RollbackVersionInfo {
  version: string
  published_at: string
  html_url: string
}

/**
 * Get versions available for rollback (up to 3 versions older than current)
 */
export async function getRollbackVersions(): Promise<{ versions: RollbackVersionInfo[] }> {
  const { data } = await apiClient.get<{ versions: RollbackVersionInfo[] }>(
    '/admin/system/rollback-versions'
  )
  return data
}

/**
 * In-place update/rollback downloads a full release binary from GitHub, which
 * can take several minutes on slow links. The global 30s axios timeout would
 * abort the request mid-download (#4504), so these calls wait as long as the
 * backend allows (15 minutes server-side).
 */
const UPDATE_REQUEST_TIMEOUT_MS = 15 * 60 * 1000

/**
 * Perform system update
 * Downloads and applies the latest version
 */
export async function performUpdate(request?: ComposeUpdateRequest): Promise<UpdateResult> {
  const { data } = await apiClient.post<UpdateResult>('/admin/system/update', request, {
    timeout: request ? 10000 : UPDATE_REQUEST_TIMEOUT_MS
  })
  return data
}

export async function getComposeUpdateStatus(id: string, signal?: AbortSignal): Promise<ComposeUpdateOperation> {
  const { data } = await apiClient.get<ComposeUpdateOperation>(
    '/admin/system/update-status/' + encodeURIComponent(id),
    { timeout: 7000, signal }
  )
  return data
}

/**
 * Rollback to a previous version
 * @param version - Target version (e.g. "0.1.146"); omit to restore the local backup binary
 */
export async function rollback(version?: string): Promise<UpdateResult> {
  const { data } = await apiClient.post<UpdateResult>(
    '/admin/system/rollback',
    version ? { version } : undefined,
    { timeout: UPDATE_REQUEST_TIMEOUT_MS }
  )
  return data
}

export interface RestartResult {
  message: string
  operation_id?: string
  boot_id?: string
}

/**
 * Restart the service
 */
export async function restartService(): Promise<RestartResult> {
  const { data } = await apiClient.post<RestartResult>('/admin/system/restart')
  return data
}

export const systemAPI = {
  getVersion,
  checkUpdates,
  performUpdate,
  getRollbackVersions,
  rollback,
  restartService
}

export default systemAPI
