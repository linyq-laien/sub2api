<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { opsAPI } from '@/api/admin/ops'
import type { OpsAccountTraffic, OpsModelTraffic, OpsTrafficScope } from '@/api/admin/ops'
import Select from '@/components/common/Select.vue'
import Icon from '@/components/icons/Icon.vue'
import { formatDateTime } from '../utils/opsFormatters'
import { gatewayCodes, percent, trafficHealth } from '../utils/accountTraffic'
import OpsTrafficHealthBadge from './OpsTrafficHealthBadge.vue'

const props = defineProps<{
  account: OpsAccountTraffic
  accounts: OpsAccountTraffic[]
  scope: OpsTrafficScope
  errorThreshold?: number | null
  fullscreen?: boolean
}>()
const emit = defineEmits<{
  (e: 'selectAccount', accountId: number): void
  (e: 'back'): void
  (e: 'openLog', id: number): void
}>()
const { t, locale } = useI18n()
const number = (n: number) => n.toLocaleString(locale.value)
const duration = (ms: number | null) => ms == null ? '—' : `${number(ms)} ms`
const models = ref<OpsModelTraffic[]>([])
// null selects the whole account; '' is a real bucket for logs missing a model.
const model = ref<string | null>(null)
const loading = ref(false)
const failed = ref(false)
const reload = ref(0)
const currentModel = computed(() => models.value.find(item => item.model === model.value))
const metrics = computed(() => model.value === null ? props.account : currentModel.value)
const total = computed(() => metrics.value ? metrics.value.success + metrics.value.failed : 0)
const accounts = computed(() => props.accounts.map(a => ({ value: a.account_id, label: `${a.account_name} · #${a.account_id}` })))
const modelName = (name: string) => name || t('admin.ops.accountHealth.unknownModel')
const options = computed(() => [
  { value: null, label: t('admin.ops.accountHealth.allModels') },
  ...models.value.map(m => ({ value: m.model, label: modelName(m.model) }))
])
const selectedName = computed(() => model.value === null ? props.account.account_name : modelName(model.value))
const detailPanel = ref<HTMLElement | null>(null)
function selectModel(name: string) {
  model.value = name
  detailPanel.value?.scrollIntoView?.({ block: 'nearest' })
}
const level = computed(() => metrics.value && trafficHealth(metrics.value, props.errorThreshold))

watch([() => props.account.account_id, () => props.scope, reload], async ([id, scope], previous, onCleanup) => {
  const controller = new AbortController()
  onCleanup(() => controller.abort())
  if (previous[0] !== id) model.value = null
  models.value = []
  failed.value = false
  loading.value = true
  try {
    const data = await opsAPI.getAccountModelTraffic({ ...scope, account_id: id }, { signal: controller.signal })
    if (controller.signal.aborted) return
    models.value = data
    if (model.value !== null && !currentModel.value) model.value = null
  } catch {
    if (!controller.signal.aborted) failed.value = true
  } finally {
    if (!controller.signal.aborted) loading.value = false
  }
}, { immediate: true })
</script>

<template>
  <div class="space-y-4" data-testid="account-health-detail">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <button type="button" class="inline-flex items-center gap-1 text-sm font-medium text-primary-700 hover:underline dark:text-primary-300" @click="emit('back')">
        <Icon name="arrowLeft" size="sm" />{{ t('admin.ops.accountHealth.back') }}
      </button>
      <div class="grid w-full min-w-0 gap-2 sm:w-auto sm:grid-cols-2">
        <Select :model-value="account.account_id" :options="accounts" searchable :aria-label="t('admin.ops.traffic.account')"
          class="min-w-0 sm:w-60 lg:w-72" data-testid="health-account" @update:model-value="emit('selectAccount', Number($event))" />
        <Select v-model="model" :options="options" searchable :aria-label="t('admin.ops.accountHealth.model')"
          class="min-w-0 sm:w-60 lg:w-72" data-testid="health-model" :disabled="loading || failed" />
      </div>
    </div>
    <div ref="detailPanel" class="scroll-mt-24 rounded-2xl bg-gray-50 p-4 dark:bg-dark-900 sm:p-5">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div class="min-w-0 space-y-1.5">
          <div class="flex flex-wrap items-center gap-2">
            <h2 class="break-all text-lg font-bold" data-testid="health-name">{{ selectedName }}</h2>
            <OpsTrafficHealthBadge v-if="level" :level="level" />
          </div>
          <div class="break-words text-xs text-gray-500 dark:text-gray-400">
            {{ t('admin.ops.accountHealth.interval') }} {{ formatDateTime(scope.start_time) }} – {{ formatDateTime(scope.end_time) }}
          </div>
          <div v-if="currentModel?.mapped_model" class="break-all text-xs text-gray-600 dark:text-gray-300">
            {{ t('admin.ops.accountHealth.mapping') }} <b>{{ currentModel.mapped_model }}</b>
          </div>
        </div>
        <div class="space-y-1 text-xs sm:text-right">
          <div class="flex flex-wrap items-center gap-2 sm:justify-end">
            <span class="text-gray-500 dark:text-gray-400">{{ t('admin.ops.traffic.live') }}</span>
            <b :class="account.state === 'enabled' ? 'text-emerald-700 dark:text-emerald-400' : 'text-rose-600 dark:text-rose-400'">{{ t(`admin.ops.traffic.state.${account.state}`) }}</b>
            <span v-if="account.pause_until">{{ t('admin.ops.traffic.until') }} {{ formatDateTime(account.pause_until) }}</span>
            <span>{{ t('admin.ops.traffic.concurrency') }} {{ account.in_use ?? '—' }} / {{ account.concurrency }}</span>
          </div>
          <div v-if="currentModel?.cooldown_until || currentModel?.runtime_blocked" class="font-semibold text-amber-700 dark:text-amber-400">
            {{ t('admin.ops.accountHealth.cooldown') }}
            <span v-if="currentModel.cooldown_until">{{ t('admin.ops.traffic.until') }} {{ formatDateTime(currentModel.cooldown_until) }}</span>
          </div>
          <div v-else-if="currentModel && account.state !== 'enabled'" class="text-amber-700 dark:text-amber-400">{{ t('admin.ops.accountHealth.accountBlocked') }}</div>
        </div>
      </div>
      <template v-if="metrics">
        <dl class="mt-4 grid grid-cols-2 gap-x-3 gap-y-4 border-t border-gray-200 pt-4 text-xs text-gray-500 dark:border-dark-700 dark:text-gray-400 sm:grid-cols-3 xl:grid-cols-6">
          <div>
            <dt>{{ t('admin.ops.traffic.total') }}</dt>
            <dd class="metric" data-testid="health-volume">{{ number(total) }}</dd>
          </div>
          <div>
            <dt>{{ t('admin.ops.traffic.successRate') }}</dt>
            <dd class="metric">{{ percent(metrics.success, total) }}</dd>
            <dd>{{ t('admin.ops.traffic.success') }} {{ number(metrics.success) }} · {{ t('admin.ops.traffic.failed') }} {{ number(metrics.failed) }}</dd>
          </div>
          <div v-for="code in gatewayCodes" :key="code" :data-testid="`health-${code}`">
            <dt>{{ t('admin.ops.traffic.final') }} {{ code }}</dt>
            <dd class="metric">{{ number(metrics[`final_${code}`]) }} <span class="text-xs font-medium">{{ percent(metrics[`final_${code}`], total) }}</span></dd>
            <dd :class="metrics[`upstream_${code}`] > 0 && (code === 502 ? 'text-amber-700 dark:text-amber-400' : 'text-rose-600 dark:text-rose-400')">
              {{ t('admin.ops.traffic.upstream') }} {{ number(metrics[`upstream_${code}`]) }} · {{ t('admin.ops.traffic.affected') }} {{ number(metrics[`affected_${code}`]) }}
            </dd>
          </div>
          <div><dt>{{ t('admin.ops.avgTtft') }}</dt><dd class="metric">{{ duration(metrics.avg_ttft_ms) }}</dd></div>
          <div><dt>{{ t('admin.ops.avgLatency') }}</dt><dd class="metric">{{ duration(metrics.avg_duration_ms) }}</dd></div>
        </dl>
        <div class="mt-4 flex flex-wrap gap-x-5 gap-y-2 text-xs text-gray-600 dark:text-gray-300">
          <span>{{ t('admin.ops.lastSuccess') }} {{ metrics.last_success_at ? formatDateTime(metrics.last_success_at) : '—' }}</span>
          <button v-if="metrics.last_failure_id && metrics.last_failure_at" type="button" :disabled="fullscreen" class="log-link" @click="emit('openLog', metrics.last_failure_id)">
            {{ t('admin.ops.lastError') }} {{ formatDateTime(metrics.last_failure_at) }} <Icon v-if="!fullscreen" name="chevronRight" size="xs" />
          </button>
          <template v-for="code in gatewayCodes" :key="code">
            <button v-if="metrics[`last_${code}_id`]" class="log-link" type="button" :disabled="fullscreen" @click="emit('openLog', metrics[`last_${code}_id`]!)">
              {{ t('admin.ops.accountHealth.last') }} {{ code }} {{ formatDateTime(metrics[`last_${code}_at`]!) }} <Icon v-if="!fullscreen" name="chevronRight" size="xs" />
            </button>
          </template>
        </div>
      </template>
    </div>
    <div v-if="failed" role="alert" class="flex items-center justify-center gap-3 py-6 text-gray-500">
      {{ t('admin.ops.accountHealth.failed') }}
      <button class="text-primary-600 hover:underline" type="button" @click="reload++">{{ t('common.refresh') }}</button>
    </div>
    <div v-else-if="loading" role="status" class="py-6 text-center text-gray-500">{{ t('admin.ops.loadingText') }}</div>
    <template v-else>
      <div class="flex items-center justify-between gap-2">
        <h3 class="font-semibold">{{ t('admin.ops.accountHealth.models') }} · {{ models.length }}</h3>
        <button v-if="model !== null" type="button" class="text-xs font-medium text-primary-700 hover:underline dark:text-primary-300" @click="model = null">{{ t('admin.ops.accountHealth.showAccount') }}</button>
      </div>
      <div v-if="!models.length" class="py-4 text-center text-gray-500">{{ t('admin.ops.accountHealth.noModels') }}</div>
      <div v-else class="max-h-80 overflow-auto rounded-xl border border-gray-100 text-xs dark:border-dark-700">
        <div class="model-row sticky top-0 hidden bg-gray-50 font-medium text-gray-500 dark:bg-dark-900 dark:text-gray-400 md:grid">
          <span>{{ t('admin.ops.accountHealth.model') }}</span><span>{{ t('admin.ops.accountHealth.performance') }}</span>
          <span class="text-right">{{ t('admin.ops.traffic.total') }}</span><span class="text-right">{{ t('admin.ops.traffic.successRate') }}</span>
          <span v-for="code in gatewayCodes" :key="code" class="text-right">{{ code }} · {{ t('admin.ops.accountHealth.finalUpstream') }}</span>
        </div>
        <button v-for="m in models" :key="m.model" class="model-row grid w-full border-t border-gray-100 text-left hover:bg-gray-50 dark:border-dark-700 dark:hover:bg-dark-900"
          type="button" :aria-pressed="model === m.model" :data-model="m.model" @click="selectModel(m.model)">
          <span class="col-span-3 break-all font-semibold text-primary-700 dark:text-primary-300 md:col-span-1">{{ modelName(m.model) }}</span>
          <span class="flex flex-wrap items-center gap-1 max-md:justify-end"><OpsTrafficHealthBadge :level="trafficHealth(m, errorThreshold)" />
            <span v-if="m.cooldown_until || m.runtime_blocked" class="text-amber-700 dark:text-amber-400">{{ t('admin.ops.accountHealth.cooldown') }}</span>
          </span>
          <span class="md:text-right"><span class="mini-label">{{ t('admin.ops.traffic.total') }}</span>{{ number(m.success + m.failed) }}</span>
          <span class="text-right"><span class="mini-label">{{ t('admin.ops.traffic.successRate') }}</span>{{ percent(m.success, m.success + m.failed) }}</span>
          <span v-for="code in gatewayCodes" :key="code" class="text-right" :class="(m[`final_${code}`] > 0 || m[`upstream_${code}`] > 0) && (code === 502 ? 'text-amber-700 dark:text-amber-400' : 'text-rose-600 dark:text-rose-400')">
            <span class="mini-label">{{ code }}</span>{{ number(m[`final_${code}`]) }} / {{ number(m[`upstream_${code}`]) }}
          </span>
        </button>
      </div>
    </template>
    <p class="text-xs leading-relaxed text-gray-500 dark:text-gray-400">
      {{ t('admin.ops.accountHealth.help') }}
      <template v-if="errorThreshold != null">{{ t('admin.ops.accountHealth.threshold') }} {{ errorThreshold }}%.</template>
    </p>
  </div>
</template>

<style scoped>
.metric { @apply my-1 text-xl font-bold text-gray-900 dark:text-white; }
.log-link { @apply inline-flex items-center text-primary-700 enabled:hover:underline disabled:text-gray-500 dark:text-primary-300; }
.model-row { @apply grid-cols-4 items-center gap-2 px-3 py-3 md:grid-cols-[minmax(0,2fr)_1.3fr_0.8fr_0.85fr_1.25fr_1.25fr]; }
.model-row[aria-pressed='true'] { @apply bg-primary-50 dark:bg-primary-900/30; }
.mini-label { @apply mb-1 block text-gray-500 dark:text-gray-400 md:hidden; }
</style>
