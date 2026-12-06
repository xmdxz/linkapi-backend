import type { PublicSettings } from '@/types'

export const CANVAS_WORKBENCH_PATH = '/workbench/'

export function showCanvasEntry(settings: PublicSettings | null): boolean {
  if (typeof settings?.canvas_enabled === 'boolean') return settings.canvas_enabled
  if (typeof settings?.canvas_origin === 'string') return Boolean(settings.canvas_origin)
  return true
}

export function workbenchRedirect(value: unknown): string {
  if (typeof value !== 'string' || !value.startsWith(CANVAS_WORKBENCH_PATH)) return CANVAS_WORKBENCH_PATH
  const target = new URL(value, window.location.origin)
  return target.origin === window.location.origin && target.pathname.startsWith(CANVAS_WORKBENCH_PATH)
    ? target.pathname + target.search + target.hash
    : CANVAS_WORKBENCH_PATH
}
