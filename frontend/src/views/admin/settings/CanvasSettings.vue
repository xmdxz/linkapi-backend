<template>
  <section class="card" aria-labelledby="canvas-settings-title">
    <div class="flex items-center justify-between gap-4 border-b border-gray-100 px-6 py-4 dark:border-dark-700">
      <div>
        <h2 id="canvas-settings-title" class="text-lg font-semibold text-gray-900 dark:text-white">
          {{ label('无限画布', 'Infinite Canvas') }}
        </h2>
        <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">
          {{ label('接入本站登录与计费。用户可在画布内选择自己有权限的分组及可用模型。', 'Use site login and billing. Users select their authorized groups and compatible models in Canvas.') }}
        </p>
      </div>
      <Toggle v-model="draft.enabled" :disabled="!ready || saving" :aria-label="label('启用无限画布', 'Enable Infinite Canvas')" />
    </div>
    <div class="space-y-4 px-6 py-4">
      <div>
        <label for="canvas-origin" class="input-label">{{ label('独立画布域名（可选）', 'Standalone Canvas origin (optional)') }}</label>
        <input id="canvas-origin" v-model.trim="draft.origin" type="text" inputmode="url" class="input" placeholder="https://canvas.example.com" :disabled="!ready || saving" />
      </div>
      <p v-if="errorMessage" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ errorMessage }}</p>
      <div class="flex justify-end gap-2">
        <button v-if="!ready && errorMessage" type="button" class="btn btn-secondary" @click="load">{{ label('重试', 'Retry') }}</button>
        <button type="button" class="btn btn-primary" :disabled="!ready || saving" @click="save">
          {{ saving ? label('保存中…', 'Saving…') : label('保存画布设置', 'Save Canvas settings') }}
        </button>
      </div>
    </div>
  </section>
</template>

<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { apiClient } from '@/api/client'
import Toggle from '@/components/common/Toggle.vue'
import { isStepUpCancelled, type StepUpController } from '@/composables/useStepUp'
import { useAppStore } from '@/stores/app'

interface CanvasSettings {
  enabled: boolean
  origin: string
}

const props = defineProps<{ stepUp: StepUpController }>()
const { locale } = useI18n()
const appStore = useAppStore()
const path = '/admin/settings/canvas'
const ready = ref(false)
const saving = ref(false)
const errorMessage = ref('')
const draft = reactive<CanvasSettings>({ enabled: false, origin: '' })

function label(zh: string, en: string) {
  return locale.value.startsWith('zh') ? zh : en
}

async function load() {
  errorMessage.value = ''
  try {
    const { data } = await apiClient.get<CanvasSettings>(path)
    draft.enabled = data.enabled
    draft.origin = data.origin
    ready.value = true
  } catch (error) {
    errorMessage.value = (error as { message?: string })?.message || label('无法加载画布设置', 'Could not load Canvas settings')
  }
}

async function save() {
  if (!ready.value || saving.value) return
  saving.value = true
  errorMessage.value = ''
  const payload = { enabled: draft.enabled, origin: draft.origin }
  try {
    const { data } = await props.stepUp.run(() => apiClient.put<CanvasSettings>(path, payload))
    Object.assign(draft, data)
    appStore.showSuccess(label('画布设置已保存', 'Canvas settings saved'))
    void appStore.fetchPublicSettings(true)
  } catch (error) {
    if (!isStepUpCancelled(error)) {
      errorMessage.value = (error as { message?: string })?.message || label('无法保存画布设置', 'Could not save Canvas settings')
    }
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>
