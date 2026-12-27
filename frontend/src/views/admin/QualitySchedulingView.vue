<template>
  <AppLayout>
    <div class="mx-auto max-w-[1440px] space-y-5">
      <header class="flex flex-wrap items-end justify-between gap-4">
        <div>
          <h1 class="text-2xl font-semibold tracking-tight text-gray-900 dark:text-gray-100">{{ t('nav.qualityScheduling') }}</h1>
          <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">{{ text.subtitle }}</p>
        </div>
        <button type="button" class="btn btn-secondary" :disabled="loading" @click="refresh()">{{ text.refresh }}</button>
      </header>
      <div v-if="error" role="alert" class="rounded-lg border border-red-300 bg-red-50 px-4 py-3 text-sm text-red-800 dark:border-red-900 dark:bg-red-950 dark:text-red-200">{{ error }}</div>
      <section v-if="typeof view?.enabled === 'boolean'" class="card flex flex-wrap items-center justify-between gap-4 border-l-4 px-4 py-4" :class="view.enabled ? 'border-l-emerald-500' : 'border-l-amber-500'" aria-labelledby="quality-master-title">
        <div class="min-w-0 flex-1 basis-64">
          <h2 id="quality-master-title" class="flex flex-wrap items-center gap-2 font-semibold text-gray-900 dark:text-gray-100">
            {{ text.master }} <span class="rounded-full px-2 py-0.5 text-xs font-medium" :class="badge(view.enabled ? 'enforce' : 'off')">{{ view.enabled ? text.masterOn : text.masterOff }}</span>
          </h2>
          <p id="quality-master-help" class="mt-1 text-sm text-gray-600 dark:text-gray-300">{{ view.enabled ? text.masterOnHelp : text.masterOffHelp }}</p>
        </div>
        <button type="button" class="btn shrink-0" :class="view.enabled ? 'btn-secondary' : 'btn-primary'" :aria-checked="view.enabled" :aria-label="text.master" aria-describedby="quality-master-help" role="switch" :disabled="loading || saving || masterSaving" @click="saveMaster(!view.enabled)">{{ masterSaving ? text.saving : view.enabled ? text.disableMaster : text.enableMaster }}</button>
      </section>
      <div class="card flex flex-wrap items-center gap-x-6 gap-y-2 px-4 py-3 text-sm text-gray-600 dark:text-gray-300">
        <span>{{ text.evaluated }} <strong class="ml-1 font-mono font-medium">{{ formatTime(view?.last_evaluation) }}</strong></span>
        <span v-if="view?.usage_unavailable" class="font-semibold text-amber-700 dark:text-amber-300">{{ text.usageDown }}</span>
        <span>{{ view?.upstream_configured ? text.upstreamOn : text.upstreamOff }}</span>
      </div>
      <div class="grid items-start gap-5 lg:grid-cols-[minmax(240px,1fr)_minmax(0,3fr)]">
        <aside class="card overflow-hidden" :aria-label="text.groups">
          <div class="space-y-2 border-b border-gray-100 p-4 dark:border-gray-800">
            <h2 class="font-semibold">{{ text.groups }} <span class="ml-1 text-xs text-gray-500">{{ groups.length }}</span></h2>
            <input v-model="search" type="search" :aria-label="text.search" :placeholder="text.search" class="input w-full" />
            <label class="flex items-center gap-2 text-sm text-gray-600 dark:text-gray-300"><input v-model="configuredOnly" type="checkbox" />{{ text.configured }}</label>
          </div>
          <ol class="max-h-[68vh] overflow-y-auto py-1">
            <li v-for="group in visibleGroups" :key="group.id">
              <button type="button" class="flex w-full items-start justify-between gap-3 border-l-2 px-4 py-2.5 text-left text-sm hover:bg-gray-50 dark:hover:bg-gray-800/60" :class="group.id === active ? 'border-primary-500 bg-primary-50 dark:bg-primary-900/20' : 'border-transparent'" :aria-current="group.id === active ? 'true' : undefined" @click="selectGroup(group.id)">
                <span class="min-w-0"><span class="block truncate font-medium">{{ group.name }}</span><span class="font-mono text-xs text-gray-500">#{{ group.id }} · {{ group.rate_multiplier }}×</span></span>
                <span class="whitespace-nowrap rounded px-2 py-0.5 text-xs" :class="badge(mode(group.id))">{{ label(mode(group.id)) }}<template v-if="pauses.get(group.id)"> · {{ pauses.get(group.id) }}</template></span>
              </button>
            </li>
          </ol>
          <p v-if="!visibleGroups.length" class="p-4 text-sm text-gray-500">{{ loading ? text.loading : text.empty }}</p>
        </aside>
        <section v-if="draft && selectedGroup" class="min-w-0 space-y-5" :aria-label="selectedGroup.name">
          <form class="card divide-y divide-gray-100 dark:divide-gray-800" @submit.prevent="save">
            <div class="flex flex-wrap items-center justify-between gap-3 p-4 md:p-5">
              <div><h2 class="text-lg font-semibold">{{ selectedGroup.name }}</h2><p class="mt-1 text-xs text-gray-500">{{ text.scope }}</p></div>
              <div class="flex items-center gap-2">
                <button v-if="dirty" type="button" class="btn btn-secondary" @click="reset()">{{ text.discard }}</button>
                <button type="submit" class="btn btn-primary" :disabled="saving || accountLoading || !accountsLoaded || !dirty">{{ saving ? text.saving : text.save }}</button>
              </div>
            </div>
            <div class="grid gap-4 p-4 md:grid-cols-2 md:p-5">
              <label class="space-y-1 text-sm"><span class="font-medium">{{ text.mode }}</span><select v-model="draft.mode" class="input w-full"><option v-for="m in modes" :key="m" :value="m">{{ label(m) }}</option></select></label>
              <label class="space-y-1 text-sm"><span class="font-medium">{{ text.continuation }}</span><select v-model="draft.continuation" class="input w-full"><option value="preserve">{{ text.preserve }}</option><option value="strict">{{ text.strict }}</option></select></label>
              <p class="text-xs leading-relaxed text-gray-500">{{ text.modeHelp }}</p>
              <p class="text-xs leading-relaxed text-gray-500">{{ text.continuationHelp }}</p>
              <label class="flex items-center gap-2 text-sm md:col-span-2"><input v-model="draft.use_upstream" type="checkbox" />{{ text.useUpstream }}</label>
            </div>
            <div class="grid gap-5 p-4 md:grid-cols-2 md:p-5">
              <div class="min-w-0 space-y-2">
                <h3 class="font-semibold">{{ text.monitored }}</h3>
                <input v-model="accountSearch" class="input w-full" type="search" :placeholder="text.accountSearch" :aria-label="text.accountSearch" />
                <div class="max-h-60 space-y-1 overflow-y-auto rounded-lg border border-gray-200 p-2 dark:border-gray-700">
                  <label v-for="item in availableToMonitor" :key="item.id" class="flex items-center gap-2 rounded px-2 py-1.5 text-sm hover:bg-gray-50 dark:hover:bg-gray-800">
                    <input v-model="draft.account_ids" type="checkbox" :value="item.id" /><span class="min-w-0 truncate">{{ item.name }}</span><span class="ml-auto whitespace-nowrap font-mono text-xs text-gray-500">{{ item.multiplier }}×</span>
                  </label>
                  <p v-if="!availableToMonitor.length" class="px-2 py-2 text-xs text-gray-500">{{ accountLoading ? text.loading : text.empty }}</p>
                </div>
              </div>
              <div class="min-w-0 space-y-2">
                <h3 class="font-semibold">{{ text.fallbacks }}</h3>
                <p class="text-xs text-gray-500">{{ text.fallbackHelp }}</p>
                <select v-model.number="addId" class="input w-full" :aria-label="text.addFallback" @change="addFallback">
                  <option :value="0">{{ text.addFallback }}</option><option v-for="item in availableToFallback" :key="item.id" :value="item.id">{{ item.name }} (#{{ item.id }}, {{ item.multiplier }}×)</option>
                </select>
                <ol class="space-y-1">
                  <li v-for="(id, idx) in draft.fallback_ids" :key="id" class="flex items-center gap-2 rounded border border-gray-100 px-2 py-1 text-sm dark:border-gray-700">
                    <span class="font-mono text-xs text-gray-500">{{ idx + 1 }}</span><span class="flex-1 truncate">{{ accountName(id) }}</span>
                    <button type="button" class="btn btn-secondary !p-1" :aria-label="text.up" :disabled="idx === 0" @click="move(idx, -1)">↑</button>
                    <button type="button" class="btn btn-secondary !p-1" :aria-label="text.down" :disabled="idx === draft.fallback_ids.length - 1" @click="move(idx, 1)">↓</button>
                    <button type="button" class="btn btn-secondary !p-1" :aria-label="text.remove" @click="draft.fallback_ids.splice(idx, 1)">×</button>
                  </li>
                </ol>
              </div>
              <div v-if="unbound.length" class="text-xs text-amber-700 dark:text-amber-300 md:col-span-2">{{ text.unbound }} <button v-for="id in unbound" :key="id" type="button" class="btn btn-secondary ml-1 !px-2 !py-1" @click="removeAccount(id)">#{{ id }} ×</button></div>
            </div>
            <details class="p-4 md:p-5">
              <summary class="cursor-pointer font-semibold">{{ text.thresholds }}</summary>
              <div class="mt-4 grid gap-3 sm:grid-cols-2 xl:grid-cols-3">
                <label v-for="rule in rules" :key="rule.key" class="space-y-1 text-sm">
                  <span>{{ zh ? rule.zh : rule.en }}</span><input v-model.number="draft.rules[rule.key]" type="number" required step="1" :min="rule.min" :max="rule.max" class="input w-full font-mono" />
                </label>
              </div>
            </details>
          </form>
          <section class="card overflow-hidden">
            <h3 class="px-4 pt-4 font-semibold">{{ text.status }}</h3>
            <div class="overflow-x-auto px-4 py-3">
              <table class="w-full text-left text-sm">
                <thead class="border-b border-gray-100 text-xs font-medium text-gray-500 dark:border-gray-800"><tr><th class="p-2">{{ text.account }}</th><th class="p-2">{{ text.state }}</th><th class="p-2">{{ text.samples }}</th><th class="p-2">{{ text.cache }}</th><th class="p-2">{{ text.upstream }}</th></tr></thead>
                <tbody class="divide-y divide-gray-100 dark:divide-gray-800">
                  <tr v-for="s in groupStates" :key="s.account_id">
                    <td class="p-2">{{ accountName(s.account_id) }}<div v-if="s.model" class="font-mono text-xs text-gray-500">{{ s.model }}</div></td>
                    <td class="p-2"><span class="whitespace-nowrap rounded px-2 py-0.5 text-xs" :class="badge(s.phase)">{{ label(s.phase) }}</span><div v-if="s.reason" class="mt-1 text-xs text-gray-500">{{ label(s.reason) }}</div></td>
                    <td class="whitespace-nowrap p-2 font-mono">{{ s.slow }} / {{ s.samples }}</td>
                    <td class="p-2 font-mono">{{ s.cache_percent == null ? '—' : `${s.cache_percent}%` }}</td>
                    <td class="whitespace-nowrap p-2">{{ label(s.upstream) }}<div class="font-mono text-xs text-gray-500">{{ formatTime(s.upstream_at) }}</div></td>
                  </tr>
                </tbody>
              </table>
              <p v-if="!groupStates.length" class="p-2 text-sm text-gray-500">{{ text.noStatus }}</p>
            </div>
          </section>
          <section class="card p-4">
            <h3 class="font-semibold">{{ text.events }}</h3>
            <ol class="mt-2 max-h-60 divide-y divide-gray-100 overflow-y-auto text-sm dark:divide-gray-800">
              <li v-for="(event, idx) in groupEvents" :key="idx" class="flex flex-wrap items-center gap-x-3 gap-y-1 py-2">
                <time class="whitespace-nowrap font-mono text-xs text-gray-500">{{ formatTime(event.at) }}</time><span class="font-medium">{{ label(event.kind) }}</span><span v-if="event.account_id">{{ accountName(event.account_id) }}</span><span v-if="event.reason" class="text-gray-500">{{ label(event.reason) }}</span>
              </li>
            </ol>
            <p v-if="!groupEvents.length" class="mt-2 text-sm text-gray-500">{{ text.noEvents }}</p>
          </section>
        </section>
      </div>
    </div>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import { apiClient } from '@/api/client'
import { getAllIncludingInactive } from '@/api/admin/groups'
import type { AdminGroup } from '@/types'

interface Rules {
  slow_ms: number; slow_consecutive: number; minimum_samples: number; slow_percent: number; recovery_ms: number;
  cache_minimum: number; cache_recovery: number; cache_minimum_input: number; cooldown_minutes: number; trial_spacing_seconds: number;
}
const modes = ['off', 'observe', 'enforce'] as const
type Mode = typeof modes[number]
interface Policy { group_id: number; revision: number; mode: Mode; continuation: 'preserve' | 'strict'; use_upstream?: boolean; account_ids: number[]; fallback_ids: number[]; rules: Rules }
interface AccountOption { id: number; name: string; multiplier: number }
interface State { group_id: number; account_id: number; phase: string; reason: string; model?: string; samples: number; slow: number; cache_percent?: number; upstream: string; upstream_at: string }
interface QualityEvent { group_id: number; account_id: number; at: string; kind: string; reason?: string }
interface QualityView { enabled?: boolean; policies: Policy[]; states: State[]; events: QualityEvent[]; defaults: Rules; upstream_configured: boolean; last_evaluation: string; usage_unavailable: boolean }
const { t, locale } = useI18n()
const zh = computed(() => locale.value.toLowerCase().startsWith('zh'))
const text = computed(() => zh.value ? {
  master: '全局质量调度', masterOn: '已启用', masterOff: '已关闭', enableMaster: '启用全局调度', disableMaster: '关闭全局调度', masterOnHelp: '各分组按已保存的模式运行；只有执行模式会改变调度。', masterOffHelp: '所有分组使用原调度。仍可保存阈值、监控账号及兜底顺序。', masterConfirm: '启用后，已保存为执行模式的分组将按质量规则调度。确定启用？', masterError: '未能切换全局质量调度，请刷新后重试。',
  subtitle: '仅在指定分组调节低成本账号，不改变账号关联。优先使用本站记录，上游只帮助恢复。', refresh: '刷新状态', evaluated: '最近评估', usageDown: '本站统计暂不可用，保留原状态', upstreamOn: '上游状态网关已配置 · API Key 精确匹配', upstreamOff: '未配置上游参照 · 本站规则仍有效',
  groups: '分组', search: '搜索分组名称或 ID', configured: '只看已启用策略', loading: '正在加载…', empty: '没有匹配项', scope: '适用于本组 OpenAI 协议文本请求；关闭或观察不改变调度。', discard: '放弃修改', save: '保存规则', saving: '正在保存…', mode: '运行模式', continuation: '续链例外', preserve: '保留经确认的原账号续链', strict: '严格停选，包括续链',
  modeHelp: '执行模式对新请求和已有会话粘性一视同仁；不打断已经发往上游的请求。', continuationHelp: '仅验证过归属的 previous_response_id 可例外。普通会话粘性不例外。', useUpstream: '允许上游近 5 分钟 / 1 小时状态触发小流量试探', monitored: '纳入质量监控的账号', accountSearch: '搜索账号名称或 ID', fallbacks: '按顺序使用的兜底账号', fallbackHelp: '普通账号都无法调度时才使用；不会被质量规则摘除，仍受常规可用性检查。', addFallback: '选择兜底账号…',
  up: '提前使用顺序', down: '推后使用顺序', remove: '移除兜底', unbound: '这些已配置账号不再属于当前可选范围，请移除后保存：', thresholds: '首字、缓存与恢复阈值', status: '账号质量状态', account: '账号', state: '状态', samples: '慢首字 / 样本', cache: '缓存命中', upstream: '上游参照', noStatus: '未评估到本站样本，或本组未启用策略。', events: '近期调度事件', noEvents: '暂无事件。', leave: '放弃本组未保存的修改？', loadFailed: '加载质量调度失败，请检查测试后端版本和管理员权限。', saveFailed: '保存失败。请检查阈值、账号归属，或刷新以获取他人保存的规则。', missingAccounts: '观察和执行模式都需要监控账号；只有执行模式必须配置兜底账号。',
} : {
  master: 'Global quality scheduling', masterOn: 'Enabled', masterOff: 'Disabled', enableMaster: 'Enable scheduling', disableMaster: 'Disable scheduling', masterOnHelp: 'Groups use their saved modes. Only Enforce changes routing.', masterOffHelp: 'All groups use standard routing. You can still save thresholds, monitored accounts, and fallback order.', masterConfirm: 'Groups saved in Enforce mode will apply their quality policies. Enable scheduling?', masterError: 'Could not change global quality scheduling. Refresh and retry.',
  subtitle: 'Adjust selected accounts per group without changing membership. Local usage drives decisions; upstream data helps recovery.', refresh: 'Refresh status', evaluated: 'Last evaluated', usageDown: 'Local usage unavailable; holding current decisions', upstreamOn: 'Upstream gateway configured · exact API key matching', upstreamOff: 'No upstream reference · local rules still work',
  groups: 'Groups', search: 'Search name or ID', configured: 'Active policies only', loading: 'Loading…', empty: 'No matches', scope: 'Applies to OpenAI-compatible text in this group. Off and Observe do not change routing.', discard: 'Discard changes', save: 'Save policy', saving: 'Saving…', mode: 'Mode', continuation: 'Continuation exception', preserve: 'Allow verified previous response owner', strict: 'Block even when continuing',
  modeHelp: 'Enforce applies to new and sticky sessions. An upstream request already in flight is not interrupted.', continuationHelp: 'Only a verified previous_response_id owner may be exempt. Session affinity alone never overrides the policy.', useUpstream: 'Allow upstream 5-minute / 1-hour signals to start a limited trial', monitored: 'Monitored accounts', accountSearch: 'Search account name or ID', fallbacks: 'Ordered fallbacks', fallbackHelp: 'Used only when ordinary candidates cannot route. Exempt from quality gating, not from standard eligibility checks.', addFallback: 'Choose a fallback…',
  up: 'Move fallback up', down: 'Move fallback down', remove: 'Remove fallback', unbound: 'Remove these no-longer-eligible accounts before saving:', thresholds: 'Latency, cache and recovery thresholds', status: 'Account health', account: 'Account', state: 'State', samples: 'Slow / measured', cache: 'Cache hit', upstream: 'Upstream', noStatus: 'No evaluated data or no active policy for this group.', events: 'Recent routing events', noEvents: 'No events yet.', leave: 'Discard unsaved changes for this group?', loadFailed: 'Could not load quality scheduling. Check the backend version and administrator access.', saveFailed: 'Could not save. Check thresholds and account membership, or refresh for a newer policy.', missingAccounts: 'Observe and Enforce require monitored accounts; only Enforce requires a fallback.',
})
const rules: {key: keyof Rules; zh: string; en: string; min: number; max: number}[] = [
  { key: 'slow_ms', zh: '慢首字 (ms)', en: 'Slow first token (ms)', min: 1000, max: 180000 },
  { key: 'slow_consecutive', zh: '连续慢首字次数', en: 'Consecutive slow samples', min: 2, max: 50 },
  { key: 'minimum_samples', zh: '最少样本数', en: 'Minimum samples', min: 3, max: 100 },
  { key: 'slow_percent', zh: '慢首字占比 (%)', en: 'Slow sample share (%)', min: 5, max: 100 },
  { key: 'recovery_ms', zh: '恢复首字上限 (ms)', en: 'Recovery first token (ms)', min: 500, max: 179999 },
  { key: 'cache_minimum', zh: '停选缓存率 (%)', en: 'Pause cache hit (%)', min: 0, max: 100 },
  { key: 'cache_recovery', zh: '恢复缓存率 (%)', en: 'Recovery cache hit (%)', min: 0, max: 100 },
  { key: 'cache_minimum_input', zh: '缓存最少输入 Token', en: 'Minimum cache input tokens', min: 1000, max: 100000000 },
  { key: 'cooldown_minutes', zh: '停选冷却 (分钟)', en: 'Cooldown (minutes)', min: 2, max: 180 },
  { key: 'trial_spacing_seconds', zh: '组内试探间隔 (秒)', en: 'Group trial spacing (s)', min: 15, max: 300 },
]
const labels: Record<string, [string,string]> = {
  off: ['关闭', 'Off'], observe: ['观察', 'Observe'], enforce: ['执行', 'Enforce'], healthy: ['正常候选', 'Eligible'], paused: ['已停选', 'Paused'], trial: ['小流量试探', 'Trial'], slow: ['首字过慢', 'Slow first token'], cache: ['缓存下降', 'Low cache hit'],
  matched: ['精确关联', 'Exact match'], unmatched: ['未找到对应渠道', 'No match'], ambiguous: ['多个渠道匹配', 'Ambiguous match'], unsupported: ['该来源未接入网关', 'Provider not configured'], not_configured: ['未配置', 'Not configured'], unavailable: ['不可用 / 不适用', 'Unavailable / not applicable'], no_window: ['无匹配窗口', 'No matching window'],
  config: ['保存策略', 'Policy saved'], trial_local: ['本站信号启动试探', 'Local trial triggered'], trial_upstream: ['上游信号启动试探', 'Upstream trial triggered'], trial_dispatch: ['选中试探账号', 'Trial account selected'], trial_timeout: ['试探样本不足，重新停选', 'Trial timed out'], restored: ['恢复调度', 'Routing restored'], continuation: ['续链例外', 'Continuation exception'], continuation_paused: ['续链已阻止', 'Continuation blocked'], fallback: ['使用兜底', 'Fallback selected'],
}
function label(key: string) { return labels[key]?.[zh.value ? 0 : 1] ?? (key || '—') }
function badge(key: string) {
  if (key === 'paused') return 'bg-red-100 text-red-800 dark:bg-red-950 dark:text-red-200'
  if (key === 'trial' || key === 'observe') return 'bg-amber-100 text-amber-800 dark:bg-amber-950 dark:text-amber-200'
  if (key === 'healthy' || key === 'enforce') return 'bg-emerald-100 text-emerald-800 dark:bg-emerald-950 dark:text-emerald-200'
  return 'bg-gray-100 text-gray-600 dark:bg-gray-800 dark:text-gray-300'
}
const view = ref<QualityView>()
const groups = ref<AdminGroup[]>([]), accounts = ref<AccountOption[]>([])
const active = ref(0), addId = ref(0), search = ref(''), accountSearch = ref(''), configuredOnly = ref(false)
const draft = ref<Policy>(), baseline = ref(''), error = ref('')
const loading = ref(false), accountLoading = ref(false), accountsLoaded = ref(false), saving = ref(false), masterSaving = ref(false)
const dirty = computed(() => JSON.stringify(draft.value) !== baseline.value)
const policies = computed(() => new Map(view.value?.policies.map(p => [p.group_id, p])))
const mode = (id: number) => policies.value.get(id)?.mode ?? 'off'
const visibleGroups = computed(() => groups.value.filter(g => (!configuredOnly.value || mode(g.id) !== 'off') && `${g.name} #${g.id}`.toLowerCase().includes(search.value.trim().toLowerCase())))
const selectedGroup = computed(() => groups.value.find(g => g.id === active.value))
const groupStates = computed(() => view.value?.states.filter(s => s.group_id === active.value) ?? [])
const groupEvents = computed(() => (view.value?.events.filter(e => e.group_id === active.value) ?? []).reverse())
const pauses = computed(() => {
  const out = new Map<number, number>(); for (const s of view.value?.states ?? []) if (s.phase !== 'healthy') out.set(s.group_id, (out.get(s.group_id) ?? 0) + 1); return out
})
const availableToMonitor = computed(() => accounts.value.filter(a => !draft.value?.fallback_ids.includes(a.id) && `${a.name} #${a.id}`.toLowerCase().includes(accountSearch.value.trim().toLowerCase())))
const availableToFallback = computed(() => accounts.value.filter(a => !draft.value?.fallback_ids.includes(a.id) && !draft.value?.account_ids.includes(a.id)))
const unbound = computed(() => accountsLoaded.value && draft.value ? [...draft.value.account_ids, ...draft.value.fallback_ids].filter(id => !accounts.value.some(a => a.id === id)) : [])
function accountName(id: number) { return accounts.value.find(a => a.id === id)?.name ?? `#${id}` }
function formatTime(raw?: string) {
  if (!raw || raw.startsWith('0001-')) return '—'
  return new Date(raw).toLocaleString(locale.value, { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', second: '2-digit' })
}
function reset() {
  if (!view.value) return
  const existing = policies.value.get(active.value)
  draft.value = existing ? { ...existing, use_upstream: existing.use_upstream ?? true, rules: { ...existing.rules }, account_ids: [...(existing.account_ids ?? [])], fallback_ids: [...(existing.fallback_ids ?? [])] }
    : { group_id: active.value, revision: 0, mode: 'off', continuation: 'preserve', use_upstream: true, rules: { ...view.value.defaults }, account_ids: [], fallback_ids: [] }
  baseline.value = JSON.stringify(draft.value)
}
async function loadAccounts(id: number) {
  accountLoading.value = true; accountsLoaded.value = false; accounts.value = []
  try { const { data } = await apiClient.get<AccountOption[]>(`/admin/quality-scheduling/${id}/accounts`); if (id === active.value) { accounts.value = data; accountsLoaded.value = true } }
  catch { if (id === active.value) error.value = text.value.loadFailed }
  finally { if (id === active.value) accountLoading.value = false }
}
function selectGroup(id: number) {
  if (id === active.value || saving.value || (draft.value && dirty.value && !window.confirm(text.value.leave))) return
  active.value = id; accountSearch.value = ''; error.value = ''; reset(); void loadAccounts(id)
}
async function refresh(background = false) {
  if (loading.value || saving.value || masterSaving.value) return
  loading.value = true
  if (!background) error.value = ''
  try {
    const { data } = await apiClient.get<QualityView>('/admin/quality-scheduling'); view.value = data
    if (!active.value) {
      groups.value = await getAllIncludingInactive()
      const first = data.policies.find(p => p.mode !== 'off' && groups.value.some(g => g.id === p.group_id))?.group_id ?? groups.value[0]?.id
      if (first) selectGroup(first)
    } else if (!dirty.value) reset()
    if (!background && active.value && !accountLoading.value) void loadAccounts(active.value)
  } catch { if (!background) error.value = text.value.loadFailed }
  finally { loading.value = false }
}
function addFallback() { if (draft.value && addId.value > 0) draft.value.fallback_ids.push(addId.value); addId.value = 0 }
function removeAccount(id: number) { if (draft.value) { draft.value.account_ids = draft.value.account_ids.filter(i => i !== id); draft.value.fallback_ids = draft.value.fallback_ids.filter(i => i !== id) } }
function move(idx: number, offset: number) { const ids = draft.value?.fallback_ids; if (!ids || idx + offset < 0 || idx + offset >= ids.length) return; [ids[idx], ids[idx + offset]] = [ids[idx + offset], ids[idx]] }
async function saveMaster(enabled: boolean) {
  if (masterSaving.value || saving.value || loading.value || (enabled && !window.confirm(text.value.masterConfirm))) return
  masterSaving.value = true; error.value = ''
  try {
    const { data } = await apiClient.put<QualityView>('/admin/quality-scheduling/master', { enabled })
    view.value = data
  } catch { error.value = text.value.masterError }
  finally { masterSaving.value = false }
}
async function save() {
  if (!draft.value || !view.value || saving.value || masterSaving.value) return
  if (unbound.value.length) { error.value = text.value.unbound; return }
  if ((draft.value.mode !== 'off' && !draft.value.account_ids.length) || (draft.value.mode === 'enforce' && !draft.value.fallback_ids.length)) { error.value = text.value.missingAccounts; return }
  saving.value = true; error.value = ''
  try {
    const { data } = await apiClient.put<Policy>(`/admin/quality-scheduling/${active.value}`, draft.value)
    view.value.policies = [...view.value.policies.filter(p => p.group_id !== data.group_id), data]; reset()
  } catch { error.value = text.value.saveFailed }
  finally { saving.value = false }
  if (!error.value) void refresh(true)
}
let timer: number | undefined
onMounted(() => { void refresh(); timer = window.setInterval(() => void refresh(true), 30000) })
onUnmounted(() => window.clearInterval(timer))
</script>
