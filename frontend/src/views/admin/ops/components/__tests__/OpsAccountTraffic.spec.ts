import { describe, expect, it, vi } from 'vitest'
import type * as VueI18n from 'vue-i18n'
import { flushPromises, mount } from '@vue/test-utils'
import OpsDashboardHeader from '../OpsDashboardHeader.vue'
import { percent, trafficHealth, trafficSummary } from '../../utils/accountTraffic'
import type { OpsAccountTraffic, OpsDashboardOverview } from '@/api/admin/ops'

vi.mock('@/api', () => ({ adminAPI: { groups: { getAll: vi.fn().mockResolvedValue([]) } } }))
const getModels = vi.hoisted(() => vi.fn())
vi.mock('@/api/admin/ops', () => ({ opsAPI: { getAccountModelTraffic: getModels, getRealtimeTrafficSummary: vi.fn().mockResolvedValue({ enabled: true, summary: null }) } }))
vi.mock('@/stores', () => ({ useAdminSettingsStore: () => ({ opsRealtimeMonitoringEnabled: true }) }))
vi.mock('vue-i18n', async () => ({
  ...await vi.importActual<typeof VueI18n>('vue-i18n'),
  useI18n: () => ({ t: (key: string) => key, locale: { value: 'en' } })
}))

const idle: OpsAccountTraffic = {
  account_id: 1, account_name: 'idle', concurrency: 4, in_use: null, active_sessions: null, max_sessions: 0, input_tokens_10m: null, input_token_limit: 0, state: 'paused_503',
  success: 0, failed: 0, final_502: 0, final_503: 0,
  sla_failed: 0, avg_duration_ms: null, avg_ttft_ms: null, last_success_at: null, last_failure_at: null, last_failure_id: null,
  upstream_502: 0, upstream_503: 0, affected_502: 0, affected_503: 0
}
const rows: OpsAccountTraffic[] = [
  idle,
  { ...idle, account_id: 2, account_name: 'failover', state: 'enabled', success: 90, upstream_502: 7, affected_502: 3, last_502_at: '2026-01-01T01:00:00Z', last_502_id: 42 },
  { ...idle, account_id: 3, account_name: 'busy', state: 'enabled', success: 6, failed: 4, sla_failed: 3, final_502: 1, final_503: 2, upstream_503: 4, affected_503: 2 }
]
const scope = { group_id: 7, platform: 'openai', start_time: '2026-01-01T00:00:00Z', end_time: '2026-01-01T01:00:00Z' }
function mountHeader() {
  return mount(OpsDashboardHeader, {
    props: { accountTraffic: rows, trafficScope: scope, overview: {} as OpsDashboardOverview, platform: '', groupId: 7, timeRange: '1h', queryMode: 'auto', loading: false, lastUpdated: null },
    global: { stubs: { Select: true, HelpTooltip: true, BaseDialog: true, Icon: true } }
  })
}

describe('OpenAI account traffic', () => {
  it('uses final volume for percentages, not attempts or an unweighted average', () => {
    expect(trafficSummary(rows)).toEqual({
      total: 100, success: 96, paused: 1,
      502: { final: 1, upstream: 7, accounts: 2 }, 503: { final: 2, upstream: 4, accounts: 1 }
    })
    expect(percent(0, 0)).toBe('—')
    expect(percent(1, 50000)).toBe('<0.01%')
  })

  it('finds upstream-only failures and opens their log, preserving idle rows without a fake rate', async () => {
    const w = mountHeader()
    expect(w.get('[data-testid="openai-503"]').text()).toContain('2.00%')
    await w.get('[data-testid="openai-502"]').trigger('click')
    expect(w.get('tbody tr').attributes('data-account-id')).toBe('2')
    expect(w.get('[data-account-id="1"]').text()).not.toContain('%')
    expect(w.get('[data-account-id="3"]').text()).toContain('20.00%')
    await w.get('[data-account-id="2"] button[title]').trigger('click')
    expect(w.emitted('openTrafficLog')).toEqual([[42]])
    await w.get('input[type="checkbox"]').setValue(true)
    expect(w.find('[data-account-id="1"]').exists()).toBe(false)
    expect(w.find('[data-account-id="2"]').exists()).toBe(true)
    await w.get('select').setValue('503')
    expect(w.get('tbody tr').attributes('data-account-id')).toBe('3')
    await w.get('input[type="search"]').setValue('#2')
    expect(w.get('tbody tr').attributes('data-account-id')).toBe('2')
    await w.setProps({ platform: 'grok', accountTraffic: null })
    expect(w.find('[data-testid="openai-503"]').exists()).toBe(false)
    expect(w.find('tbody').exists()).toBe(false)
    w.unmount()
  })

  it('distinguishes retries, no samples, business limits and a configured error threshold', () => {
    expect(trafficHealth(rows[0], 5)).toBe('idle')
    expect(trafficHealth(rows[1], 5)).toBe('warning')
    expect(trafficHealth(rows[2], 5)).toBe('critical')
    expect(trafficHealth({ ...idle, failed: 2 }, 5)).toBe('limited')
    expect(trafficHealth({ ...idle, success: 95, failed: 10, sla_failed: 5 }, 5)).toBe('critical')
    expect(trafficHealth({ ...idle, success: 95, failed: 10, sla_failed: 5 }, 6)).toBe('warning')
  })

  it('keeps totals and error logs specific to one model, returning to the account without losing search', async () => {
    const w = mountHeader()
    getModels.mockResolvedValue([{ ...idle, model: 'model-a', success: 4, cooldown_until: '2026-01-02T01:00:00Z', upstream_503: 2, last_503_at: scope.start_time, last_503_id: 77 }, { ...idle, model: 'model-b', success: 86 }])
    await w.get('[data-testid="ops-view-accounts"]').trigger('click')
    await w.get('input[type="search"]').setValue('failover')
    await w.get('[data-testid="account-health-2"]').trigger('click')
    await flushPromises()
    expect(getModels).toHaveBeenCalledWith({ ...scope, account_id: 2 }, expect.objectContaining({ signal: expect.anything() }))
    expect(w.get('[data-testid="health-volume"]').text()).toBe('90')
    await w.get('[data-model="model-a"]').trigger('click')
    expect(w.get('[data-testid="health-volume"]').text()).toBe('4')
    expect(w.get('[data-testid="health-503"]').text()).toContain('2')
    expect(w.text()).toContain('accountHealth.cooldown')
    await w.get('.log-link').trigger('click')
    expect(w.emitted('openTrafficLog')).toEqual([[77]])
    await w.get('[data-model="model-b"]').trigger('click')
    expect(w.get('[data-testid="health-volume"]').text()).toBe('86')
    expect(w.find('.log-link').exists()).toBe(false)
    await w.get('[data-testid="account-health-detail"] button').trigger('click')
    expect(w.get('tbody tr').attributes('data-account-id')).toBe('2')
    w.unmount()
  })

  it('ignores a delayed result when switching accounts and refreshes the selected model', async () => {
    const w = mountHeader()
    const { promise, resolve: finish } = Promise.withResolvers<unknown[]>()
    getModels.mockReturnValueOnce(promise)
      .mockResolvedValueOnce([{ ...idle, model: 'current', success: 5 }])
      .mockResolvedValueOnce([{ ...idle, model: 'current', success: 9 }])
    await w.get('[data-testid="ops-view-accounts"]').trigger('click')
    await w.get('[data-testid="account-health-2"]').trigger('click')
    const selector = w.findAllComponents({ name: 'Select' }).find(c => c.attributes('data-testid') === 'health-account')!
    selector.vm.$emit('update:modelValue', 3)
    await flushPromises()
    finish([{ ...idle, model: 'obsolete', success: 50 }])
    await flushPromises()
    expect(w.find('[data-model="obsolete"]').exists()).toBe(false)
    await w.get('[data-model="current"]').trigger('click')
    expect(w.get('[data-testid="health-volume"]').text()).toBe('5')
    await w.setProps({ trafficScope: { ...scope, end_time: '2026-01-01T01:01:00Z' } })
    await flushPromises()
    expect(w.get('[data-testid="health-volume"]').text()).toBe('9')
    w.unmount()
  })

  it('does not show stale numbers on a failed query or conflate no data with no accounts', async () => {
    const w = mountHeader()
    await w.get('[data-testid="ops-view-accounts"]').trigger('click')
    await w.setProps({ trafficFailed: true, accountTraffic: null })
    expect(w.get('[role="alert"]').text()).toContain('traffic.unavailable')
    await w.setProps({ trafficFailed: false, accountTraffic: [] })
    expect(w.text()).toContain('traffic.empty')
    w.unmount()
  })
})
