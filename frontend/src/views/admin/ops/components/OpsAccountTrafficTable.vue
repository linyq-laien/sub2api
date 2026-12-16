<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import type { OpsAccountTraffic, OpsTrafficScope } from '@/api/admin/ops'
import OpsAccountHealth from './OpsAccountHealth.vue'
import OpsTrafficHealthBadge from './OpsTrafficHealthBadge.vue'
import { formatCompactNumber } from '@/utils/format'
import { formatDateTime } from '../utils/opsFormatters'
import { gatewayCodes, percent, trafficHealth, type trafficSummary } from '../utils/accountTraffic'

const props = defineProps<{
  rows?: OpsAccountTraffic[] | null
  scope?: OpsTrafficScope | null
  platformLabel: string
  errorThreshold?: number | null
  summary: ReturnType<typeof trafficSummary> | null
  failed?: boolean
  focusCode: 502 | 503
  fullscreen?: boolean
}>()
const emit = defineEmits<{
  (e: 'retry'): void
  (e: 'openLog', id: number): void
}>()
const { t, locale } = useI18n()
const pausedCount = computed(() => props.scope?.platform === 'openai'
  ? props.summary?.paused ?? 0
  : props.rows?.filter(row => row.state !== 'enabled').length ?? 0)
const selectedId = ref<number | null>(null)
const selected = computed(() => props.rows?.find(row => row.account_id === selectedId.value))
watch(() => props.rows, rows => {
  if (rows && selectedId.value !== null && !selected.value) selectedId.value = null
})
const search = ref('')
const errorsOnly = ref(false)
const sort = ref<'502' | '503' | 'volume' | 'failure' | 'account'>(props.focusCode === 502 ? '502' : '503')
const page = ref(1)
const pageSize = 10
const total = (row: OpsAccountTraffic) => row.success + row.failed
const failureRate = (row: OpsAccountTraffic) => total(row) ? row.failed / total(row) : -1
const format = (n: number) => n.toLocaleString(locale.value)
const compact = (n: number) => formatCompactNumber(n, { allowBillions: false }).replace(/\.0(?=[KM]$)/, '')
const loadTone = (value: number, cap: number) => cap > 0 && value >= cap
  ? 'text-rose-600 dark:text-rose-400'
  : cap > 0 && value >= cap * 0.8 ? 'text-amber-700 dark:text-amber-400' : ''
const hasError = (row: OpsAccountTraffic, code: 502 | 503) => row[`final_${code}`] > 0 || row[`upstream_${code}`] > 0
const filtered = computed(() => {
  const q = search.value.trim().toLowerCase()
  const rows = (props.rows ?? []).filter(row =>
    (!errorsOnly.value || gatewayCodes.some(code => hasError(row, code))) &&
    (!q || row.account_name.toLowerCase().includes(q) || `#${row.account_id}`.includes(q))
  )
  return rows.sort((a, b) => {
    const key = sort.value
    const order = key === '502' || key === '503'
      ? b[`affected_${key}`] - a[`affected_${key}`] || b[`final_${key}`] - a[`final_${key}`]
      : key === 'volume' ? total(b) - total(a) : key === 'failure' ? failureRate(b) - failureRate(a) : 0
    return order || a.account_name.localeCompare(b.account_name) || a.account_id - b.account_id
  })
})
const pages = computed(() => Math.ceil(filtered.value.length / pageSize))
const visible = computed(() => filtered.value.slice((page.value - 1) * pageSize, page.value * pageSize))
watch([search, errorsOnly, sort], () => { page.value = 1 })
watch(pages, n => { page.value = Math.max(1, Math.min(n, page.value)) })
</script>

<template>
  <section class="min-w-0 text-sm tabular-nums text-gray-900 dark:text-gray-100" :aria-label="t('admin.ops.traffic.title')">
    <div v-if="failed" role="alert" class="flex items-center justify-center gap-3 py-12 text-gray-500">
      {{ t('admin.ops.traffic.unavailable') }}
      <button type="button" class="font-medium text-primary-600 hover:underline" @click="emit('retry')">{{ t('common.refresh') }}</button>
    </div>
    <div v-else-if="!rows || !summary" role="status" class="py-12 text-center text-gray-500">{{ t('admin.ops.loadingText') }}</div>
    <div v-else-if="!rows.length" class="py-12 text-center text-gray-500">{{ t('admin.ops.traffic.empty') }}</div>
    <OpsAccountHealth
      v-else-if="selected && scope"
      :account="selected" :accounts="rows" :scope="scope" :error-threshold="errorThreshold" :fullscreen="fullscreen"
      @select-account="selectedId = $event" @back="selectedId = null" @open-log="emit('openLog', $event)"
    />
    <template v-else>
      <div class="grid grid-cols-2 gap-4 rounded-2xl bg-gray-50 p-4 dark:bg-dark-900 md:grid-cols-5">
        <div>
          <div class="text-xs text-gray-500 dark:text-gray-400">{{ platformLabel }} · {{ t('admin.ops.traffic.total') }}</div>
          <div class="mt-1 text-2xl font-bold">{{ format(summary.total) }}</div>
        </div>
        <div>
          <div class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.ops.traffic.successRate') }}</div>
          <div class="mt-1 text-2xl font-bold">{{ percent(summary.success, summary.total) }}</div>
        </div>
        <div v-for="code in gatewayCodes" :key="code">
          <div class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.ops.traffic.final') }} {{ code }}</div>
          <div class="mt-1 flex flex-wrap items-baseline gap-x-2">
            <b class="text-2xl" :class="summary[code].final > 0 && (code === 502 ? 'text-amber-700 dark:text-amber-400' : 'text-rose-600 dark:text-rose-400')">{{ format(summary[code].final) }}</b>
            <span class="text-xs text-gray-500 dark:text-gray-400">{{ percent(summary[code].final, summary.total) }}</span>
          </div>
        </div>
        <div class="col-span-2 flex items-center gap-2 md:col-span-1 md:block">
          <div class="text-xs text-gray-500 dark:text-gray-400">{{ scope?.platform === 'openai' ? t('admin.ops.traffic.pausedNow') : t('admin.ops.traffic.state.disabled') }}</div>
          <div class="font-bold md:mt-1 md:text-2xl" :class="pausedCount > 0 && 'text-rose-600 dark:text-rose-400'">{{ pausedCount }} <span class="text-sm font-medium text-gray-500">/ {{ rows.length }}</span></div>
        </div>
      </div>

      <div class="my-4 flex flex-wrap items-center justify-between gap-3">
        <h2 class="flex items-center gap-2 font-semibold"><Icon name="users" size="sm" class="text-primary-600" />{{ t('admin.ops.traffic.title') }} <span class="text-xs text-gray-500">{{ filtered.length }} / {{ rows.length }}</span></h2>
        <div class="flex flex-wrap items-center gap-3 text-xs">
          <label class="flex cursor-pointer items-center gap-1.5"><input v-model="errorsOnly" type="checkbox" class="rounded border-gray-300 text-primary-600 focus:ring-primary-500" />{{ t('admin.ops.traffic.errorsOnly') }}</label>
          <input v-model="search" type="search" :aria-label="t('admin.ops.traffic.search')" :placeholder="t('admin.ops.traffic.search')" class="input h-8 w-40 max-w-full py-1 text-xs" />
          <select v-model="sort" :aria-label="t('admin.ops.traffic.sort')" class="input h-8 w-auto max-w-full py-1 text-xs">
            <option v-for="key in ['503', '502', 'volume', 'failure', 'account']" :key="key" :value="key">{{ t(`admin.ops.traffic.sortBy.${key}`) }}</option>
          </select>
        </div>
      </div>
      <table class="w-full text-left text-xs max-lg:block">
        <thead class="hidden bg-gray-50 text-gray-600 dark:bg-dark-900 dark:text-gray-300 lg:table-header-group">
          <tr>
            <th class="rounded-l-lg px-3 py-2.5">{{ t('admin.ops.traffic.account') }}</th>
            <th class="px-2">{{ t('admin.ops.traffic.live') }}</th>
            <th class="px-2 text-right">{{ t('admin.ops.traffic.volume') }}</th>
            <th class="px-2 text-right">{{ t('admin.ops.traffic.success') }}</th>
            <th class="px-2 text-right">{{ t('admin.ops.traffic.failed') }}</th>
            <th v-for="code in gatewayCodes" :key="code" class="px-3 text-right last:rounded-r-lg" :class="code === 502 ? 'text-amber-700 dark:text-amber-400' : 'text-rose-600 dark:text-rose-400'">{{ code }} · {{ t('admin.ops.traffic.finalRate') }}</th>
          </tr>
        </thead>
        <tbody class="block divide-y divide-gray-100 dark:divide-dark-700 lg:table-row-group">
          <tr v-for="row in visible" :key="row.account_id" :data-account-id="row.account_id" class="grid grid-cols-6 items-start gap-y-3 py-4 hover:bg-gray-50 dark:hover:bg-dark-900/60 lg:table-row">
            <td class="col-span-4 px-1 align-middle lg:px-3 lg:py-2.5">
              <button type="button" class="inline-flex max-w-full items-center gap-1 break-all text-left text-sm font-semibold text-primary-700 hover:underline dark:text-primary-400 lg:max-w-[15rem]"
                :data-testid="`account-health-${row.account_id}`" @click="selectedId = row.account_id">
                {{ row.account_name }} <Icon name="chevronRight" size="xs" class="shrink-0" />
              </button>
              <div class="mt-1 flex flex-wrap items-center gap-2 text-gray-500 dark:text-gray-400">
                #{{ row.account_id }}
                <OpsTrafficHealthBadge :level="trafficHealth(row, errorThreshold)" />
              </div>
            </td>
            <td class="col-span-2 px-1 text-right align-middle lg:px-2 lg:text-left">
              <div class="inline-flex items-center gap-1.5 font-medium" :class="row.state === 'paused_503' ? 'text-rose-600 dark:text-rose-400' : row.state !== 'enabled' ? 'text-amber-700 dark:text-amber-400' : 'text-gray-600 dark:text-gray-300'">
                <span class="h-1.5 w-1.5 rounded-full" :class="row.state === 'enabled' ? 'bg-emerald-500' : 'bg-current'"></span>
                {{ t(`admin.ops.traffic.state.${row.state}`) }}
              </div>
              <div class="mt-1 text-gray-500 dark:text-gray-400">
                <template v-if="row.pause_until">{{ t('admin.ops.traffic.until') }} {{ formatDateTime(row.pause_until).slice(0, 11) }}</template>
                <template v-else>{{ t('admin.ops.traffic.concurrency') }} {{ row.in_use ?? '—' }} / {{ row.concurrency }}</template>
              </div>
              <div v-if="row.active_sessions != null" class="mt-0.5 flex flex-wrap gap-x-3 text-gray-500 dark:text-gray-400 max-lg:justify-end">
                <span class="whitespace-nowrap">{{ t('admin.ops.traffic.sessions') }} <b class="font-medium" :class="loadTone(row.active_sessions, row.max_sessions)">{{ row.active_sessions }}<template v-if="row.max_sessions > 0"> / {{ row.max_sessions }}</template></b></span>
                <span v-if="row.input_tokens_10m != null" class="whitespace-nowrap">{{ t('admin.ops.traffic.inputTokens10m') }} <b class="font-medium" :class="loadTone(row.input_tokens_10m, row.input_token_limit)">{{ compact(row.input_tokens_10m) }}<template v-if="row.input_token_limit > 0"> / {{ compact(row.input_token_limit) }}</template></b></span>
              </div>
            </td>
            <td class="col-span-2 px-1 align-middle lg:px-2 lg:text-right">
              <div class="mb-1 text-gray-500 lg:hidden">{{ t('admin.ops.traffic.volume') }}</div>
              <b class="text-sm">{{ format(total(row)) }}</b>
              <div class="mt-2 h-1 w-16 overflow-hidden rounded-full bg-gray-100 dark:bg-dark-700 lg:ml-auto" :title="percent(total(row), summary.total)">
                <div class="h-full rounded-full bg-primary-500" :style="{ width: summary.total ? `${total(row) / summary.total * 100}%` : '0%' }"></div>
              </div>
            </td>
            <td v-for="key in ['success', 'failed'] as const" :key="key" class="col-span-2 px-1 text-right align-middle lg:px-2">
              <div class="mb-1 text-gray-500 lg:hidden">{{ t(`admin.ops.traffic.${key}`) }}</div>
              <div class="text-sm font-semibold">{{ format(row[key]) }}</div>
              <div class="mt-1 text-gray-500 dark:text-gray-400">{{ percent(row[key], total(row)) }}</div>
            </td>
            <td v-for="code in gatewayCodes" :key="code" class="col-span-3 px-1 text-right align-middle lg:px-3 lg:py-3" :class="sort === String(code) && 'bg-gray-50/80 dark:bg-dark-900/60'">
              <div class="mb-1 font-semibold lg:hidden">{{ code }} · {{ t('admin.ops.traffic.finalRate') }}</div>
              <div class="flex flex-wrap items-baseline justify-end gap-x-1.5" :class="row[`final_${code}`] > 0 && (code === 502 ? 'text-amber-700 dark:text-amber-400' : 'text-rose-600 dark:text-rose-400')">
                <b class="text-sm">{{ format(row[`final_${code}`]) }}</b>
                {{ percent(row[`final_${code}`], total(row)) }}
              </div>
              <div v-if="hasError(row, code)" class="mt-1 flex flex-wrap justify-end gap-x-1.5 text-gray-600 dark:text-gray-400">
                <span>{{ t('admin.ops.traffic.upstream') }} <b :class="row[`upstream_${code}`] > 0 && (code === 502 ? 'text-amber-700 dark:text-amber-400' : 'text-rose-600 dark:text-rose-400')">{{ format(row[`upstream_${code}`]) }}</b></span>
                <span>{{ t('admin.ops.traffic.affected') }} {{ format(row[`affected_${code}`]) }}</span>
              </div>
              <button v-if="!fullscreen && row[`last_${code}_id`]" type="button" class="mt-1 inline-flex items-center justify-end gap-0.5 text-primary-700 hover:underline dark:text-primary-400"
                :title="t('admin.ops.traffic.lastLog')" :aria-label="`${row.account_name} ${code} ${t('admin.ops.traffic.lastLog')}`" @click="emit('openLog', row[`last_${code}_id`]!)">
                {{ formatDateTime(row[`last_${code}_at`]!) }}<Icon name="chevronRight" size="xs" />
              </button>
            </td>
          </tr>
        </tbody>
      </table>
      <div v-if="!filtered.length" class="py-8 text-center text-gray-500">{{ t('admin.ops.traffic.noMatch') }}</div>
      <div v-if="pages > 1" class="mt-2 flex items-center justify-end gap-3 text-xs">
        <button type="button" class="btn btn-secondary btn-sm" :disabled="page === 1" @click="page--">{{ t('admin.ops.traffic.prev') }}</button>
        {{ page }} / {{ pages }}
        <button type="button" class="btn btn-secondary btn-sm" :disabled="page === pages" @click="page++">{{ t('admin.ops.traffic.next') }}</button>
      </div>
      <p class="mt-3 border-t border-gray-100 pt-3 text-xs leading-relaxed text-gray-500 dark:border-dark-700 dark:text-gray-400">
        {{ t('admin.ops.traffic.scope') }} <span v-if="!fullscreen">{{ t('admin.ops.traffic.lastLog') }}</span>
      </p>
    </template>
  </section>
</template>
