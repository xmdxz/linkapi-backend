import { buildGatewayUrl } from '@/api/url'

export function openUsageVideoDownload(path: string): void {
  if (!/^\/v1\/seedance\/download\/video_seedance_[\w-]+\?/.test(path)) {
    throw new Error('Invalid video download path')
  }
  const link = document.createElement('a')
  link.href = buildGatewayUrl(path)
  link.download = 'seedance.mp4'
  link.referrerPolicy = 'no-referrer'
  document.body.appendChild(link)
  link.click()
  link.remove()
}
