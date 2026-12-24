import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { nextTick } from 'vue'

import type { AccountDetectResponse } from '@/api/admin/accounts'
import AccountDetectModal from '../AccountDetectModal.vue'

const { getDetectOptions, detectModel } = vi.hoisted(() => ({
  getDetectOptions: vi.fn(),
  detectModel: vi.fn(),
}))

vi.mock('@/api/admin/accounts', () => ({
  accountsAPI: {
    getDetectOptions,
    detectModel,
  },
}))

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) =>
      params ? `${key}(${JSON.stringify(params)})` : key,
  }),
}))

const createAccount = () => ({
  id: 42,
  name: 'target-account',
  platform: 'openai',
})

const makeResponse = (
  overrides: Partial<{
    model: string
    prediction: string
    predictionName: string
    familyPrediction: string
    decision: string
  }> = {}
): AccountDetectResponse => {
  const prediction = overrides.prediction ?? 'gpt-5'
  return {
    model: overrides.model ?? 'gpt-5',
    api: 'responses',
    api_key_name: 'admin-active-key',
    duration_ms: 15200,
    bank_built_at: '2026-12-20T00:00:00Z',
    result: {
      challenges: [],
      samples: [
        { state: 'complete', text: '1 2 3', raw_text: '1 2 3', count: 300, expected_count: 300, first_byte_ms: 900, response_model: 'gpt-5', response_id: 'r1', error: null },
        { state: 'complete', text: '4 5 6', raw_text: '4 5 6', count: 305, expected_count: 305, first_byte_ms: 880, response_model: 'gpt-5', response_id: 'r2', error: null },
        { state: 'complete', text: '7 8 9', raw_text: '7 8 9', count: 310, expected_count: 310, first_byte_ms: 910, response_model: 'gpt-5', response_id: 'r3', error: null },
      ],
      error: null,
      analysis:
        overrides.decision === 'unscorable'
          ? {
              decision: 'unscorable',
              prediction: '',
              prediction_name: 'Not scored',
              family_prediction: '',
              family_prediction_name: '',
              results: [],
              ranking_score: null,
              probability: null,
              probability_status: 'unavailable',
              probability_scope: null,
              used_outputs: 0,
              diagnostics: [],
              evidence: { insufficient: true, label: 'Not enough', reason: '0/3 valid', threshold: null, method: 'm' },
            }
          : {
              decision: overrides.decision ?? 'scored',
              prediction,
              prediction_name: overrides.predictionName ?? prediction,
              family_prediction: overrides.familyPrediction ?? 'gpt',
              family_prediction_name: 'GPT',
              results: [
                { model: prediction, display_name: overrides.predictionName ?? prediction, family: overrides.familyPrediction ?? 'gpt', family_name: 'GPT', score: 3.1, probability: 0.82 },
                { model: 'gpt-5', display_name: 'GPT-5', family: 'gpt', family_name: 'GPT', score: 1.2, probability: 0.1 },
              ],
              ranking_score: 3.1,
              probability: 0.82,
              probability_status: 'reference_calibrated',
              probability_scope: 'reference-closed-set',
              used_outputs: 3,
              diagnostics: [],
              evidence: { insufficient: false, label: 'Calibrated', reason: 'ok', threshold: null, method: 'm' },
            },
    },
  }
}

const mountModal = async () => {
  const wrapper = mount(AccountDetectModal, {
    props: { show: true, account: createAccount() },
    global: {
      stubs: {
        BaseDialog: {
          props: ['show'],
          template: '<div v-if="show"><slot /><slot name="footer" /></div>',
        },
        Select: {
          props: ['modelValue', 'options'],
          emits: ['update:modelValue'],
          template: '<select :value="modelValue" @change="$emit(\'update:modelValue\', $event.target.value)"><option v-for="o in options" :key="o.value" :value="o.value">{{ o.label }}</option></select>',
        },
      },
    },
  })
  await flushPromises()
  await nextTick()
  return wrapper
}

describe('AccountDetectModal', () => {
  beforeEach(() => {
    getDetectOptions.mockReset()
    detectModel.mockReset()
    getDetectOptions.mockResolvedValue({
      models: ['gpt-5', 'gpt-5-mini'],
      default_model: 'gpt-5',
      default_api: 'responses',
      platform: 'openai',
      apis: ['chat_completions', 'responses', 'messages', 'gemini'],
      api_key_id: 5,
      api_key_name: 'admin-active-key',
      api_key_hint: 'sk-123****abcd',
      api_keys: [
        { id: 5, name: 'admin-active-key', hint: 'sk-123****abcd' },
        { id: 6, name: 'other-admin-key', hint: 'sk-456****efgh', group_name: 'G2' },
      ],
    })
  })

  it('loads account options and shows masked admin credential selector without plaintext key', async () => {
    const wrapper = await mountModal()
    expect(getDetectOptions).toHaveBeenCalledWith(42, { signal: expect.any(AbortSignal) })
    expect((wrapper.get('[data-test="model-input"]').element as HTMLInputElement).value).toBe('gpt-5')
    const cred = wrapper.get('[data-test="credential-info"]').text()
    expect(cred).toContain('admin-active-key')
    expect(cred).toContain('sk-123****abcd')
    expect((wrapper.get('[data-test="credential-info"] select').element as HTMLSelectElement).value).toBe('5')
    expect(wrapper.text()).toContain('target-account')
    wrapper.unmount()
  })

  it('sends model, api and default auto-loaded api_key_id and renders match verdict', async () => {
    detectModel.mockResolvedValue(makeResponse())
    const wrapper = await mountModal()

    await wrapper.get('[data-test="start-button"]').trigger('click')
    await flushPromises()

    expect(detectModel).toHaveBeenCalledWith(
      42,
      { model: 'gpt-5', api: 'responses', api_key_id: 5 },
      { signal: expect.any(AbortSignal) }
    )
    expect(wrapper.get('[data-test="verdict-banner"]').text()).toContain('admin.accounts.detectModal.matchTitle')
    expect(wrapper.get('[data-test="response-models"]').text()).toContain('gpt-5')
    expect(wrapper.find('[data-test="candidates-table"] tbody').findAll('tr')).toHaveLength(2)
    wrapper.unmount()
  })

  it('allows switching to another selectable admin API key by id only', async () => {
    detectModel.mockResolvedValue(makeResponse())
    const wrapper = await mountModal()

    await wrapper.get('[data-test="credential-info"] select').setValue('6')
    await wrapper.get('[data-test="start-button"]').trigger('click')
    await flushPromises()

    expect(detectModel).toHaveBeenCalledWith(
      42,
      { model: 'gpt-5', api: 'responses', api_key_id: 6 },
      { signal: expect.any(AbortSignal) }
    )
    wrapper.unmount()
  })

  it('treats slash-separated variant cluster labels covering the target model as a match', async () => {
    detectModel.mockResolvedValue(
      makeResponse({ model: 'gpt-6.1-sol', prediction: 'gpt-6-astra', predictionName: 'gpt-6-astra/6.1-sol' })
    )
    const wrapper = await mountModal()
    await wrapper.get('[data-test="model-input"]').setValue('gpt-6.1-sol')

    await wrapper.get('[data-test="start-button"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-test="verdict-banner"]').text()).toContain('admin.accounts.detectModal.matchTitle')
    wrapper.unmount()
  })

  it('flags mismatch when top candidate family and model differ from target', async () => {
    detectModel.mockResolvedValue(
      makeResponse({ prediction: 'claude-sonnet-4-5', predictionName: 'Claude Sonnet 4.5', familyPrediction: 'claude' })
    )
    const wrapper = await mountModal()

    await wrapper.get('[data-test="start-button"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-test="verdict-banner"]').text()).toContain('admin.accounts.detectModal.mismatchTitle')
    wrapper.unmount()
  })

  it('renders load error message when options fail (e.g. no admin key)', async () => {
    getDetectOptions.mockRejectedValue({ response: { data: { message: 'no active API key found for an admin user' } } })
    const wrapper = await mountModal()

    expect(wrapper.get('[data-test="load-error"]').text()).toContain('no active API key found for an admin user')
    wrapper.unmount()
  })

  it('aborts in-flight detection when cancel button is clicked', async () => {
    let capturedSignal: AbortSignal | undefined
    detectModel.mockImplementation((_id, _payload, opts: { signal: AbortSignal }) => {
      capturedSignal = opts.signal
      return Promise.resolve({
        then: (_resolve: (value: never) => void, reject: (reason: unknown) => void) => {
          opts.signal.addEventListener('abort', () => reject({ code: 'ERR_CANCELED' }), { once: true })
        },
      } as PromiseLike<never>)
    })
    const wrapper = await mountModal()

    await wrapper.get('[data-test="start-button"]').trigger('click')
    await nextTick()
    expect(wrapper.find('[data-test="running-panel"]').exists()).toBe(true)

    await wrapper.get('[data-test="cancel-button"]').trigger('click')
    await flushPromises()

    expect(capturedSignal?.aborted).toBe(true)
    expect(wrapper.find('[data-test="running-panel"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('admin.accounts.detectModal.cancelled')
    wrapper.unmount()
  })
})
