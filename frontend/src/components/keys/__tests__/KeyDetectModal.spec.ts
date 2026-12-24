import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { nextTick } from 'vue'

import type { ApiKey } from '@/types'
import type { KeyDetectResponse } from '@/api/keys'
import KeyDetectModal from '../KeyDetectModal.vue'

const { getDetectOptions, detect } = vi.hoisted(() => ({
  getDetectOptions: vi.fn(),
  detect: vi.fn(),
}))

vi.mock('@/api', () => ({
  keysAPI: {
    getDetectOptions,
    detect,
  },
}))

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) =>
      params ? `${key}(${JSON.stringify(params)})` : key,
  }),
}))

const createApiKey = (): ApiKey =>
  ({
    id: 42,
    name: 'my-test-key',
    key: 'sk-secret',
    user_id: 1,
    group_id: 3,
    status: 'active',
    group: { id: 3, name: 'OpenAI group', platform: 'openai' },
  }) as unknown as ApiKey

const makeResponse = (
  overrides: Partial<{
    model: string
    prediction: string
    predictionName: string
    familyPrediction: string
    decision: string
    candidateFamily: string
  }> = {}
): KeyDetectResponse => {
  const prediction = overrides.prediction ?? 'gpt-5'
  return {
    model: overrides.model ?? 'gpt-5',
    api: 'responses',
    duration_ms: 15200,
    bank_built_at: '2026-12-20T00:00:00Z',
    result: {
      challenges: [],
      samples: [
        { state: 'complete', text: '1 2 3', raw_text: '1 2 3', count: 300, expected_count: 300, first_byte_ms: 900, response_model: 'gpt-5-upstream', response_id: 'r1', error: null },
        { state: 'complete', text: '4 5 6', raw_text: '4 5 6', count: 305, expected_count: 305, first_byte_ms: 880, response_model: 'gpt-5-upstream', response_id: 'r2', error: null },
        { state: 'complete', text: '7 8 9', raw_text: '7 8 9', count: 310, expected_count: 310, first_byte_ms: 910, response_model: 'gpt-5-upstream', response_id: 'r3', error: null },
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
  const wrapper = mount(KeyDetectModal, {
    props: { show: true, apiKey: createApiKey() },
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

describe('KeyDetectModal', () => {
  beforeEach(() => {
    getDetectOptions.mockReset()
    detect.mockReset()
    getDetectOptions.mockResolvedValue({
      models: ['gpt-5', 'gpt-5-mini'],
      default_model: 'gpt-5',
      default_api: 'responses',
      platform: 'openai',
      apis: ['chat_completions', 'responses', 'messages', 'gemini'],
    })
  })

  it('loads model options on open and prefills default model and protocol', async () => {
    const wrapper = await mountModal()
    expect(getDetectOptions).toHaveBeenCalledWith(42, { signal: expect.any(AbortSignal) })
    expect((wrapper.get('[data-test="model-input"]').element as HTMLInputElement).value).toBe('gpt-5')
    expect(wrapper.get('select').element).toBeDefined()
    expect(wrapper.find('[data-test="start-button"]').exists()).toBe(true)
    wrapper.unmount()
  })

  it('runs detection and renders match verdict, candidates and samples', async () => {
    detect.mockResolvedValue(makeResponse())
    const wrapper = await mountModal()

    await wrapper.get('[data-test="start-button"]').trigger('click')
    await flushPromises()

    expect(detect).toHaveBeenCalledWith(
      42,
      { model: 'gpt-5', api: 'responses' },
      { signal: expect.any(AbortSignal) }
    )
    expect(wrapper.get('[data-test="verdict-banner"]').text()).toContain('keys.detectModal.matchTitle')
    expect(wrapper.get('[data-test="response-models"]').text()).toContain('gpt-5-upstream')
    expect(wrapper.find('[data-test="candidates-table"] tbody').findAll('tr')).toHaveLength(2)
    expect(wrapper.get('[data-test="samples-panel"]').text()).toContain('300 / 300')
    wrapper.unmount()
  })

  it('treats slash-separated variant cluster labels covering the target model as a match', async () => {
    detect.mockResolvedValue(
      makeResponse({ model: 'gpt-6.1-sol', prediction: 'gpt-6-astra', predictionName: 'gpt-6-astra/6.1-sol' })
    )
    const wrapper = await mountModal()
    await wrapper.get('[data-test="model-input"]').setValue('gpt-6.1-sol')

    await wrapper.get('[data-test="start-button"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-test="verdict-banner"]').text()).toContain('keys.detectModal.matchTitle')
    wrapper.unmount()
  })

  it('flags mismatch when top candidate family and model differ from target', async () => {
    detect.mockResolvedValue(
      makeResponse({ prediction: 'claude-sonnet-4-5', predictionName: 'Claude Sonnet 4.5', familyPrediction: 'claude' })
    )
    const wrapper = await mountModal()

    await wrapper.get('[data-test="start-button"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-test="verdict-banner"]').text()).toContain('keys.detectModal.mismatchTitle')
    wrapper.unmount()
  })

  it('renders upstream failure details when round is not scored', async () => {
    const failed = makeResponse({ decision: 'unscorable' })
    failed.result.error = 'No valid samples. This round cannot be scored.'
    failed.result.samples[0].state = 'failed'
    failed.result.samples[0].error = 'HTTP 403: model not allowed'
    detect.mockResolvedValue(failed)
    const wrapper = await mountModal()

    await wrapper.get('[data-test="start-button"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-test="no-ranking"]').text()).toContain('No valid samples')
    expect(wrapper.get('[data-test="samples-panel"]').text()).toContain('HTTP 403: model not allowed')
    wrapper.unmount()
  })

  it('aborts in-flight detection when cancel button is clicked', async () => {
    let capturedSignal: AbortSignal | undefined
    detect.mockImplementation((_id, _payload, opts: { signal: AbortSignal }) => {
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
    expect(wrapper.text()).toContain('keys.detectModal.cancelled')
    wrapper.unmount()
  })
})
