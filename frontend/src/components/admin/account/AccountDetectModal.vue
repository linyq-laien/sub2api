<template>
  <BaseDialog
    :show="show"
    :title="t('admin.accounts.detectModal.title')"
    width="wide"
    :close-on-escape="!running"
    :show-close-button="!running"
    @close="handleClose"
  >
    <div class="space-y-5">
      <div class="flex flex-wrap items-center gap-2 text-sm">
        <span class="text-gray-500 dark:text-gray-400">{{ t('admin.accounts.detectModal.accountLabel') }}:</span>
        <span class="font-medium text-gray-900 dark:text-white">{{ account?.name }}</span>
        <span
          v-if="account?.platform"
          class="rounded-md bg-gray-100 px-2 py-0.5 text-xs text-gray-600 dark:bg-dark-700 dark:text-gray-300"
        >
          {{ account.platform }}
        </span>
      </div>
      <p class="-mt-3 text-xs text-gray-500 dark:text-gray-400">{{ t('admin.accounts.detectModal.subtitle') }}</p>

      <div v-if="options" class="space-y-1.5" data-test="credential-info">
        <label class="block text-sm font-medium text-gray-700 dark:text-gray-200">
          {{ t('admin.accounts.detectModal.credentialLabel') }}
        </label>
        <Select
          v-model="apiKeyId"
          :options="keySourceOptions"
          :disabled="running || loadingOptions || keySourceOptions.length === 0"
          :aria-label="t('admin.accounts.detectModal.credentialLabel')"
          data-test="credential-select"
        />
        <p class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.accounts.detectModal.credentialHint') }}</p>
      </div>

      <fieldset :disabled="running || loadingOptions" class="space-y-4">
        <div class="space-y-1.5">
          <label for="account-detect-model-input" class="block text-sm font-medium text-gray-700 dark:text-gray-200">
            {{ t('admin.accounts.detectModal.modelLabel') }}
          </label>
          <input
            id="account-detect-model-input"
            v-model="model"
            type="text"
            list="account-detect-model-options"
            :placeholder="t('admin.accounts.detectModal.modelPlaceholder')"
            class="input font-mono text-sm"
            data-test="model-input"
          />
          <datalist id="account-detect-model-options">
            <option v-for="m in options?.models || []" :key="m" :value="m" />
          </datalist>
          <p class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.accounts.detectModal.modelHint') }}</p>
        </div>

        <div class="space-y-1.5">
          <label class="block text-sm font-medium text-gray-700 dark:text-gray-200">
            {{ t('admin.accounts.detectModal.apiLabel') }}
          </label>
          <Select
            v-model="api"
            :options="apiOptions"
            :disabled="running || loadingOptions"
            :aria-label="t('admin.accounts.detectModal.apiLabel')"
            data-test="api-select"
          />
        </div>
      </fieldset>

      <div class="rounded-lg bg-amber-50 p-3 text-xs leading-relaxed text-amber-800 dark:bg-amber-900/20 dark:text-amber-300">
        <p>{{ t('admin.accounts.detectModal.costNotice') }}</p>
        <p class="mt-1">{{ t('admin.accounts.detectModal.disclaimer') }}</p>
      </div>

      <p v-if="loadError" role="alert" class="text-sm text-red-600 dark:text-red-400" data-test="load-error">
        {{ t('admin.accounts.detectModal.loadOptionsFailed') }}: {{ loadError }}
      </p>

      <p v-if="infoMessage" class="text-sm text-gray-600 dark:text-gray-300">{{ infoMessage }}</p>

      <div v-if="running" class="flex items-center gap-3 rounded-xl border border-primary-200 bg-primary-50 p-4 dark:border-primary-800 dark:bg-primary-900/20" data-test="running-panel">
        <svg class="h-5 w-5 animate-spin text-primary-600 dark:text-primary-400" fill="none" viewBox="0 0 24 24">
          <circle class="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" stroke-width="4"></circle>
          <path class="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4z"></path>
        </svg>
        <span class="text-sm text-primary-800 dark:text-primary-200">
          <strong class="mr-2">{{ t('admin.accounts.detectModal.running') }}</strong>
          {{ t('admin.accounts.detectModal.elapsed', { seconds: elapsedSeconds }) }}
        </span>
      </div>

      <div v-if="runError" role="alert" class="rounded-lg bg-red-50 p-3 text-sm text-red-700 dark:bg-red-900/20 dark:text-red-300" data-test="run-error">
        {{ runError }}
      </div>

      <div v-if="result" class="space-y-5" data-test="result-panel">
        <div
          v-if="verdict"
          :class="[
            'rounded-xl border p-4',
            verdict.kind === 'match' && 'border-green-200 bg-green-50 text-green-900 dark:border-green-800 dark:bg-green-900/20 dark:text-green-200',
            verdict.kind === 'family_match' && 'border-amber-200 bg-amber-50 text-amber-900 dark:border-amber-800 dark:bg-amber-900/20 dark:text-amber-200',
            verdict.kind === 'mismatch' && 'border-red-200 bg-red-50 text-red-900 dark:border-red-800 dark:bg-red-900/20 dark:text-red-200',
            (verdict.kind === 'unscorable' || verdict.kind === 'not_model') && 'border-gray-200 bg-gray-50 text-gray-800 dark:border-dark-600 dark:bg-dark-800 dark:text-gray-200',
          ]"
          data-test="verdict-banner"
        >
          <div class="flex flex-wrap items-center justify-between gap-2">
            <p class="font-semibold">{{ verdict.title }}</p>
            <span v-if="analysis" class="text-xs opacity-80">
              {{ decisionLabel(analysis.decision) }}<span v-if="analysis.probability != null"> · {{ formatPercent(analysis.probability) }}</span>
            </span>
          </div>
          <p class="mt-1 text-sm opacity-90">{{ verdict.description }}</p>
        </div>

        <div class="grid grid-cols-1 gap-3 sm:grid-cols-3">
          <div class="rounded-lg bg-gray-50 p-3 dark:bg-dark-800">
            <p class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.accounts.detectModal.requestedModelLabel') }}</p>
            <p class="mt-1 break-all font-mono text-sm font-medium text-gray-900 dark:text-white">{{ result.model }}</p>
          </div>
          <div class="rounded-lg bg-gray-50 p-3 dark:bg-dark-800">
            <p class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.accounts.detectModal.predictedLabel') }}</p>
            <p class="mt-1 break-all font-mono text-sm font-medium text-gray-900 dark:text-white">
              {{ analysis?.prediction_name || analysis?.prediction || '-' }}
            </p>
          </div>
          <div class="rounded-lg bg-gray-50 p-3 dark:bg-dark-800">
            <p class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.accounts.detectModal.responseModelLabel') }}</p>
            <p class="mt-1 break-all font-mono text-sm font-medium text-gray-900 dark:text-white" data-test="response-models">
              {{ responseModelsText }}
            </p>
          </div>
        </div>

        <div v-if="topCandidates.length === 0" class="rounded-lg border border-gray-200 p-3 text-sm text-gray-700 dark:border-dark-600 dark:text-gray-300" data-test="no-ranking">
          <p class="font-medium">{{ t('admin.accounts.detectModal.noResultTitle') }}</p>
          <p v-if="result.result.error" class="mt-1 text-red-600 dark:text-red-400">{{ result.result.error }}</p>
        </div>

        <div v-if="topCandidates.length > 0" class="space-y-2" data-test="candidates-table">
          <h4 class="text-sm font-semibold text-gray-800 dark:text-gray-100">
            {{ t('admin.accounts.detectModal.topCandidatesTitle', { count: topCandidates.length }) }}
          </h4>
          <div class="overflow-x-auto rounded-lg border border-gray-200 dark:border-dark-600">
            <table class="min-w-full divide-y divide-gray-200 text-sm dark:divide-dark-700">
              <thead class="bg-gray-50 dark:bg-dark-800">
                <tr>
                  <th class="px-3 py-2 text-left font-medium text-gray-500 dark:text-gray-400">{{ t('admin.accounts.detectModal.colModel') }}</th>
                  <th class="px-3 py-2 text-left font-medium text-gray-500 dark:text-gray-400">{{ t('admin.accounts.detectModal.colFamily') }}</th>
                  <th class="px-3 py-2 text-right font-medium text-gray-500 dark:text-gray-400">{{ t('admin.accounts.detectModal.colProbability') }}</th>
                  <th class="px-3 py-2 text-right font-medium text-gray-500 dark:text-gray-400">{{ t('admin.accounts.detectModal.colScore') }}</th>
                </tr>
              </thead>
              <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
                <tr v-for="candidate in topCandidates" :key="candidate.model" :class="sameModelId(result.model, candidate.model) && 'bg-green-50/60 dark:bg-green-900/10'">
                  <td class="px-3 py-2">
                    <div class="font-medium text-gray-900 dark:text-white">{{ candidate.display_name || candidate.model }}</div>
                    <div class="font-mono text-xs text-gray-500 dark:text-gray-400">{{ candidate.model }}</div>
                  </td>
                  <td class="px-3 py-2 text-gray-600 dark:text-gray-300">{{ candidate.family_name || candidate.family }}</td>
                  <td class="px-3 py-2 text-right font-mono">
                    {{ candidate.probability != null ? formatPercent(candidate.probability) : '-' }}
                  </td>
                  <td class="px-3 py-2 text-right font-mono">{{ candidate.score.toFixed(2) }}</td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>

        <div class="space-y-2" data-test="samples-panel">
          <h4 class="text-sm font-semibold text-gray-800 dark:text-gray-100">{{ t('admin.accounts.detectModal.samplesTitle') }}</h4>
          <div class="grid grid-cols-1 gap-3 md:grid-cols-3">
            <div
              v-for="(sample, index) in result.result.samples"
              :key="index"
              class="rounded-lg border border-gray-200 p-3 text-xs dark:border-dark-600"
            >
              <div class="flex items-center justify-between gap-2">
                <span class="font-medium text-gray-700 dark:text-gray-200">{{ t('admin.accounts.detectModal.sampleN', { index: index + 1 }) }}</span>
                <span :class="['rounded-full px-2 py-0.5 text-[11px] font-medium', sampleBadgeClass(sample.state)]">
                  {{ sampleStateLabel(sample.state) }}
                </span>
              </div>
              <dl class="mt-2 space-y-1 text-gray-600 dark:text-gray-300">
                <div class="flex justify-between gap-2">
                  <dt>{{ t('admin.accounts.detectModal.validNumbers') }}</dt>
                  <dd class="font-mono">{{ sample.count }} / {{ sample.expected_count }}</dd>
                </div>
                <div class="flex justify-between gap-2">
                  <dt>{{ t('admin.accounts.detectModal.firstByte') }}</dt>
                  <dd class="font-mono">{{ sample.first_byte_ms != null ? `${sample.first_byte_ms} ms` : '-' }}</dd>
                </div>
              </dl>
              <p v-if="sample.error" class="mt-2 break-words text-red-600 dark:text-red-400">{{ sample.error }}</p>
              <details v-if="sample.text" class="mt-2">
                <summary class="cursor-pointer text-gray-500 hover:text-gray-700 dark:text-gray-400">{{ t('admin.accounts.detectModal.viewRawNumbers') }}</summary>
                <p class="mt-1 break-all font-mono text-[11px] text-gray-500 dark:text-gray-400">{{ sample.text }}</p>
              </details>
            </div>
          </div>
        </div>

        <p class="text-xs text-gray-500 dark:text-gray-400">
          {{ t('admin.accounts.detectModal.metaDuration') }}: {{ (result.duration_ms / 1000).toFixed(1) }}{{ t('admin.accounts.detectModal.secondsUnit') }}
          · {{ t('admin.accounts.detectModal.metaUsedOutputs') }}: {{ analysis ? `${analysis.used_outputs}/3` : '-' }}
          · {{ t('admin.accounts.detectModal.metaBankBuiltAt') }}: {{ result.bank_built_at || '-' }}
          <span v-if="result.api_key_name"> · {{ result.api_key_name }}</span>
        </p>
      </div>
    </div>

    <template #footer>
      <button
        v-if="running"
        type="button"
        class="btn btn-secondary"
        data-test="cancel-button"
        @click="cancelRun"
      >
        {{ t('admin.accounts.detectModal.cancelRun') }}
      </button>
      <template v-else>
        <button type="button" class="btn btn-secondary" data-test="close-button" @click="handleClose">
          {{ t('common.close') }}
        </button>
        <button
          type="button"
          class="btn btn-primary"
          :disabled="loadingOptions || !model.trim()"
          data-test="start-button"
          @click="startDetect"
        >
          {{ result ? t('admin.accounts.detectModal.rerun') : t('admin.accounts.detectModal.start') }}
        </button>
      </template>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { accountsAPI } from '@/api/admin/accounts'
import type { AccountDetectApi, AccountDetectOptions, AccountDetectResponse } from '@/api/admin/accounts'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Select from '@/components/common/Select.vue'

const props = defineProps<{
  show: boolean
  account: { id: number; name: string; platform: string } | null
}>()
const emit = defineEmits<{
  close: []
}>()

const { t } = useI18n()

const options = ref<AccountDetectOptions | null>(null)
const loadingOptions = ref(false)
const loadError = ref('')
const model = ref('')
const api = ref<AccountDetectApi>('chat_completions')
const apiKeyId = ref<number | string | null>(null)
const running = ref(false)
const runError = ref('')
const infoMessage = ref('')
const result = ref<AccountDetectResponse | null>(null)
const elapsedSeconds = ref(0)

let optionsController: AbortController | null = null
let runController: AbortController | null = null
let elapsedTimer: ReturnType<typeof setInterval> | null = null

const keySourceOptions = computed(() =>
  (options.value?.api_keys || []).map((k) => ({
    value: k.id,
    label: `${k.name} (${k.hint})${k.group_name ? ` · ${k.group_name}` : ''}`
  }))
)

const apiOptions = computed(() => [
  { value: 'chat_completions', label: t('admin.accounts.detectModal.apiChatCompletions') },
  { value: 'responses', label: t('admin.accounts.detectModal.apiResponses') },
  { value: 'messages', label: t('admin.accounts.detectModal.apiMessages') },
  { value: 'gemini', label: t('admin.accounts.detectModal.apiGemini') }
])

const analysis = computed(() => result.value?.result.analysis ?? null)
const topCandidates = computed(() => (analysis.value?.results || []).slice(0, 5))

const responseModelsText = computed(() => {
  if (!result.value) return '-'
  const models = Array.from(
    new Set(
      result.value.result.samples
        .map((s) => s.response_model?.trim())
        .filter((m): m is string => Boolean(m))
    )
  )
  return models.length > 0 ? models.join(', ') : '-'
})

const normalizeModelId = (value: string | null | undefined): string => {
  const v = (value || '').trim().toLowerCase()
  return v.startsWith('models/') ? v.slice('models/'.length) : v
}

const stripGptPrefix = (value: string): string => (value.startsWith('gpt-') ? value.slice(4) : value)

const sameModelToken = (a: string | null | undefined, b: string | null | undefined): boolean => {
  const na = normalizeModelId(a)
  const nb = normalizeModelId(b)
  if (!na || !nb) return false
  if (na === nb || stripGptPrefix(na) === stripGptPrefix(nb)) return true
  const shortA = na.includes('/') ? na.slice(na.lastIndexOf('/') + 1) : na
  const shortB = nb.includes('/') ? nb.slice(nb.lastIndexOf('/') + 1) : nb
  return shortA === shortB || stripGptPrefix(shortA) === stripGptPrefix(shortB)
}

// Dubias bank entries may group variants under a slash label like "gpt-6-astra/6.1-sol".
const sameModelId = (requested: string | null | undefined, label: string | null | undefined): boolean => {
  const raw = (label || '').trim()
  if (!raw || !(requested || '').trim()) return false
  if (sameModelToken(requested, raw)) return true
  if (!raw.includes('/')) return false
  return raw.split('/').some((part) => sameModelToken(requested, part))
}

const verdict = computed(() => {
  if (!result.value || !analysis.value) return null
  const a = analysis.value
  if (a.decision === 'not_model') {
    return { kind: 'not_model', title: t('admin.accounts.detectModal.decisionNotModel'), description: a.evidence?.reason || '' }
  }
  if (a.decision === 'unscorable' || a.results.length === 0) {
    return { kind: 'unscorable', title: t('admin.accounts.detectModal.unscorableTitle'), description: a.evidence?.reason || '' }
  }

  const requested = result.value.model
  const topMatch = sameModelId(requested, a.prediction) || sameModelId(requested, a.prediction_name)
  if (topMatch) {
    return {
      kind: 'match',
      title: t('admin.accounts.detectModal.matchTitle'),
      description: t('admin.accounts.detectModal.matchDesc')
    }
  }

  const requestedCandidate = a.results.find((c) => sameModelId(requested, c.model) || sameModelId(requested, c.display_name))
  const sameFamily = Boolean(
    requestedCandidate && requestedCandidate.family && requestedCandidate.family === a.family_prediction
  )
  if (sameFamily) {
    return {
      kind: 'family_match',
      title: t('admin.accounts.detectModal.familyMatchTitle'),
      description: t('admin.accounts.detectModal.familyMatchDesc')
    }
  }

  return {
    kind: 'mismatch',
    title: t('admin.accounts.detectModal.mismatchTitle'),
    description: t('admin.accounts.detectModal.mismatchDesc')
  }
})

const formatPercent = (value: number) => `${(value * 100).toFixed(1)}%`

const decisionLabel = (decision: string) => {
  switch (decision) {
    case 'scored': return t('admin.accounts.detectModal.decisionScored')
    case 'partial': return t('admin.accounts.detectModal.decisionPartial')
    case 'not_model': return t('admin.accounts.detectModal.decisionNotModel')
    case 'unscorable': return t('admin.accounts.detectModal.decisionUnscorable')
    default: return decision
  }
}

const sampleStateLabel = (state: string) => {
  switch (state) {
    case 'complete': return t('admin.accounts.detectModal.sampleStateComplete')
    case 'truncated': return t('admin.accounts.detectModal.sampleStateTruncated')
    case 'failed': return t('admin.accounts.detectModal.sampleStateFailed')
    case 'cancelled': return t('admin.accounts.detectModal.sampleStateCancelled')
    default: return t('admin.accounts.detectModal.sampleStateOther')
  }
}

const sampleBadgeClass = (state: string) => {
  switch (state) {
    case 'complete': return 'bg-green-100 text-green-700 dark:bg-green-900/30 dark:text-green-300'
    case 'truncated': return 'bg-amber-100 text-amber-700 dark:bg-amber-900/30 dark:text-amber-300'
    case 'failed': return 'bg-red-100 text-red-700 dark:bg-red-900/30 dark:text-red-300'
    default: return 'bg-gray-100 text-gray-600 dark:bg-dark-700 dark:text-gray-300'
  }
}

const clearElapsedTimer = () => {
  if (elapsedTimer !== null) {
    clearInterval(elapsedTimer)
    elapsedTimer = null
  }
}

const abortRun = () => {
  runController?.abort()
  runController = null
  running.value = false
  clearElapsedTimer()
}

const resetState = () => {
  optionsController?.abort()
  optionsController = null
  abortRun()
  options.value = null
  loadError.value = ''
  runError.value = ''
  infoMessage.value = ''
  result.value = null
  model.value = ''
  apiKeyId.value = null
  elapsedSeconds.value = 0
}

const loadOptions = async (accountId: number) => {
  loadingOptions.value = true
  loadError.value = ''
  const controller = new AbortController()
  optionsController = controller
  try {
    const loaded = await accountsAPI.getDetectOptions(accountId, { signal: controller.signal })
    if (controller.signal.aborted || !props.show) return
    options.value = loaded
    model.value = loaded.default_model || loaded.models[0] || ''
    apiKeyId.value = loaded.api_key_id || loaded.api_keys?.[0]?.id || null
    const allowedApis = ['chat_completions', 'responses', 'messages', 'gemini']
    api.value = (allowedApis.includes(loaded.default_api) ? loaded.default_api : 'chat_completions') as AccountDetectApi
  } catch (err: any) {
    if (controller.signal.aborted || err?.code === 'ERR_CANCELED' || err?.name === 'CanceledError') return
    loadError.value = err?.response?.data?.message || err?.message || String(err)
  } finally {
    if (optionsController === controller) {
      loadingOptions.value = false
      optionsController = null
    }
  }
}

watch(
  () => [props.show, props.account?.id] as const,
  ([show, accountId]) => {
    resetState()
    if (show && accountId != null) {
      void loadOptions(accountId)
    }
  },
  { immediate: true }
)

const startDetect = async () => {
  if (!props.account || running.value || !model.value.trim()) return

  abortRun()
  runError.value = ''
  infoMessage.value = ''
  result.value = null
  running.value = true
  elapsedSeconds.value = 0
  const startedAt = Date.now()
  clearElapsedTimer()
  elapsedTimer = setInterval(() => {
    elapsedSeconds.value = Math.floor((Date.now() - startedAt) / 1000)
  }, 1000)

  const controller = new AbortController()
  runController = controller

  try {
    const payload: { model: string; api: string; api_key_id?: number } = {
      model: model.value.trim(),
      api: api.value
    }
    if (apiKeyId.value !== null && Number(apiKeyId.value) > 0) {
      payload.api_key_id = Number(apiKeyId.value)
    }
    const response = await accountsAPI.detectModel(
      props.account.id,
      payload,
      { signal: controller.signal }
    )
    if (controller.signal.aborted) return
    result.value = response
  } catch (err: any) {
    if (controller.signal.aborted || err?.code === 'ERR_CANCELED' || err?.name === 'CanceledError') return
    runError.value = err?.response?.data?.message || err?.message || String(err)
  } finally {
    if (runController === controller) {
      clearElapsedTimer()
      running.value = false
      runController = null
    }
  }
}

const cancelRun = () => {
  abortRun()
  infoMessage.value = t('admin.accounts.detectModal.cancelled')
}

const handleClose = () => {
  emit('close')
}

onUnmounted(() => {
  optionsController?.abort()
  abortRun()
})
</script>
