<template>
  <section class="card" aria-labelledby="canvas-settings-title">
    <div class="flex items-center justify-between gap-4 border-b border-gray-100 px-6 py-4 dark:border-dark-700">
      <div>
        <h2 id="canvas-settings-title" class="text-lg font-semibold text-gray-900 dark:text-white">
          {{ label('无限画布', 'Infinite Canvas') }}
        </h2>
        <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">
          {{ label('接入本站登录与计费。选中的分组自动开放其可用的生图和视频模型，无需逐个配置。', 'Use this site’s login and billing. Selected groups automatically expose their available image and video models.') }}
        </p>
      </div>
      <Toggle v-model="draft.enabled" :disabled="!ready || saving" :aria-label="label('启用无限画布', 'Enable Infinite Canvas')" />
    </div>
    <div class="space-y-4 px-6 py-4">
      <div>
        <label for="canvas-origin" class="input-label">{{ label('画布域名', 'Canvas origin') }}</label>
        <input id="canvas-origin" v-model.trim="draft.origin" type="text" inputmode="url" class="input" placeholder="https://canvas.example.com" :disabled="!ready || saving" />
      </div>
      <div>
        <label for="canvas-group" class="input-label">{{ label('允许的分组', 'Allowed groups') }}</label>
        <Select id="canvas-group" :model-value="null" :options="options" :disabled="!ready || saving || options.length === 0"
          :placeholder="label('添加分组', 'Add a group')" :aria-label="label('添加分组', 'Add a group')" @update:model-value="addGroup" />
        <ul v-if="draft.group_ids.length" class="mt-2 divide-y divide-gray-100 dark:divide-dark-700">
          <li v-for="id in draft.group_ids" :key="id" class="flex items-center justify-between gap-4 py-2 text-sm">
            <span>{{ groupNames.get(id) ?? `#${id} · ${label('分组不可用', 'Unavailable group')}` }}</span>
            <button type="button" class="btn btn-secondary btn-sm" :disabled="saving" @click="removeGroup(id)">{{ label('移除', 'Remove') }}</button>
          </li>
        </ul>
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
import { computed, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { apiClient } from '@/api/client'
import { getAll } from '@/api/admin/groups'
import Select from '@/components/common/Select.vue'
import Toggle from '@/components/common/Toggle.vue'
import { isStepUpCancelled, type StepUpController } from '@/composables/useStepUp'
import { useAppStore } from '@/stores/app'
import type { AdminGroup } from '@/types'

interface CanvasSettings {
  enabled: boolean
  origin: string
  group_ids: number[]
}

const props = defineProps<{ stepUp: StepUpController }>()
const { locale } = useI18n()
const appStore = useAppStore()
const path = '/admin/settings/canvas'
const ready = ref(false)
const saving = ref(false)
const errorMessage = ref('')
const groups = ref<AdminGroup[]>([])
const draft = reactive<CanvasSettings>({ enabled: false, origin: '', group_ids: [] })
const groupNames = computed(() => new Map(groups.value.map(group => [group.id, group.name])))
const options = computed(() => groups.value.filter(group => !draft.group_ids.includes(group.id))
  .map(group => ({ value: group.id, label: group.name })))

function label(zh: string, en: string) {
  return locale.value.startsWith('zh') ? zh : en
}

function addGroup(id: string | number | boolean | null) {
  if (typeof id === 'number' && !draft.group_ids.includes(id)) draft.group_ids.push(id)
}

function removeGroup(id: number) {
  draft.group_ids = draft.group_ids.filter(groupID => groupID !== id)
}

async function load() {
  errorMessage.value = ''
  try {
    const [{ data }, available] = await Promise.all([apiClient.get<CanvasSettings>(path), getAll('openai')])
    Object.assign(draft, data)
    groups.value = available.filter(group => group.status === 'active' && group.allow_image_generation)
    ready.value = true
  } catch (error) {
    errorMessage.value = (error as { message?: string })?.message || label('无法加载画布设置', 'Could not load Canvas settings')
  }
}

async function save() {
  if (!ready.value || saving.value) return
  saving.value = true
  errorMessage.value = ''
  const payload = { ...draft, group_ids: [...draft.group_ids] }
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
