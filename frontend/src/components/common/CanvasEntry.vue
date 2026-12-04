<template>
  <a
    v-if="href"
    :href="href"
    class="canvas-entry"
    :class="{ 'canvas-entry--compact': compact }"
  >
    <Icon name="sparkles" size="sm" aria-hidden="true" />
    <span>{{ t('nav.canvas') }}</span>
  </a>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import { useAppStore } from '@/stores/app'
import { useAuthStore } from '@/stores/auth'

defineProps<{ compact?: boolean }>()

const app = useAppStore()
const auth = useAuthStore()
const { t } = useI18n()
const href = computed(() => {
  const origin = app.cachedPublicSettings?.canvas_origin
  if (!origin) return undefined
  try {
    const url = new URL(origin)
    if (url.protocol === 'https:' && origin === url.origin) {
      return auth.isAuthenticated ? `${url.origin}/#signin&portal=${encodeURIComponent(window.location.origin)}` : '/login?redirect=%2Fcanvas'
    }
  } catch {
    return undefined
  }
  return undefined
})
</script>

<style scoped>
a.canvas-entry {
  display: inline-flex;
  flex: none;
  min-height: 40px;
  align-items: center;
  gap: 8px;
  padding: 0 14px;
  border: 1px solid #46a9a1;
  border-radius: 100px;
  background: #12332f;
  color: #c7fff3;
  font-weight: 600;
  white-space: nowrap;
}
a.canvas-entry:hover { border-color: #8cead9; background: #1a4640; color: #edfffb; }
a.canvas-entry:focus-visible { outline: 2px solid #7bddcc; outline-offset: 3px; }
a.canvas-entry--compact { min-height: 34px; gap: 6px; padding-inline: 12px; font-size: 12px; }
@media (max-width: 640px) {
  a.canvas-entry { min-height: 36px; gap: 5px; padding-inline: 10px; }
  a.canvas-entry--compact { min-height: 34px; }
}
</style>
