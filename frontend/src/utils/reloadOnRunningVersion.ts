export async function reloadOnRunningVersion(version: string, signal: AbortSignal): Promise<boolean> {
  const response = await fetch('/health', {
    cache: 'no-store',
    signal: AbortSignal.any([signal, AbortSignal.timeout(5000)])
  })
  if (!response.ok) return false
  const health = await response.json()
  if (signal.aborted || health.status !== 'ok' || health.version !== version) return false

  window.location.reload()
  return true
}
