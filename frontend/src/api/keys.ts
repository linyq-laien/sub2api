/**
 * API Keys management endpoints
 * Handles CRUD operations for user API keys
 */

import { apiClient } from './client'
import type { ApiKey, CreateApiKeyRequest, UpdateApiKeyRequest, PaginatedResponse } from '@/types'

/**
 * List all API keys for current user
 * @param page - Page number (default: 1)
 * @param pageSize - Items per page (default: 10)
 * @param filters - Optional filter parameters
 * @param options - Optional request options
 * @returns Paginated list of API keys
 */
export async function list(
  page: number = 1,
  pageSize: number = 10,
  filters?: {
    search?: string
    status?: string
    group_id?: number | string
    sort_by?: string
    sort_order?: 'asc' | 'desc'
  },
  options?: {
    signal?: AbortSignal
  }
): Promise<PaginatedResponse<ApiKey>> {
  const { data } = await apiClient.get<PaginatedResponse<ApiKey>>('/keys', {
    params: { page, page_size: pageSize, ...filters },
    signal: options?.signal
  })
  return data
}

/**
 * Get API key by ID
 * @param id - API key ID
 * @returns API key details
 */
export async function getById(id: number): Promise<ApiKey> {
  const { data } = await apiClient.get<ApiKey>(`/keys/${id}`)
  return data
}

/**
 * Create new API key
 * @param name - Key name
 * @param groupId - Optional group ID
 * @param customKey - Optional custom key value
 * @param ipWhitelist - Optional IP whitelist
 * @param ipBlacklist - Optional IP blacklist
 * @param quota - Optional quota limit in USD (0 = unlimited)
 * @param expiresInDays - Optional days until expiry (undefined = never expires)
 * @param rateLimitData - Optional rate limit fields
 * @returns Created API key
 */
export async function create(
  name: string,
  groupId?: number | null,
  customKey?: string,
  ipWhitelist?: string[],
  ipBlacklist?: string[],
  quota?: number,
  expiresInDays?: number,
  rateLimitData?: { rate_limit_5h?: number; rate_limit_1d?: number; rate_limit_7d?: number }
): Promise<ApiKey> {
  const payload: CreateApiKeyRequest = { name }
  if (groupId !== undefined) {
    payload.group_id = groupId
  }
  if (customKey) {
    payload.custom_key = customKey
  }
  if (ipWhitelist && ipWhitelist.length > 0) {
    payload.ip_whitelist = ipWhitelist
  }
  if (ipBlacklist && ipBlacklist.length > 0) {
    payload.ip_blacklist = ipBlacklist
  }
  if (quota !== undefined && quota > 0) {
    payload.quota = quota
  }
  if (expiresInDays !== undefined && expiresInDays > 0) {
    payload.expires_in_days = expiresInDays
  }
  if (rateLimitData?.rate_limit_5h && rateLimitData.rate_limit_5h > 0) {
    payload.rate_limit_5h = rateLimitData.rate_limit_5h
  }
  if (rateLimitData?.rate_limit_1d && rateLimitData.rate_limit_1d > 0) {
    payload.rate_limit_1d = rateLimitData.rate_limit_1d
  }
  if (rateLimitData?.rate_limit_7d && rateLimitData.rate_limit_7d > 0) {
    payload.rate_limit_7d = rateLimitData.rate_limit_7d
  }

  const { data } = await apiClient.post<ApiKey>('/keys', payload)
  return data
}

/**
 * Update API key
 * @param id - API key ID
 * @param updates - Fields to update
 * @returns Updated API key
 */
export async function update(id: number, updates: UpdateApiKeyRequest): Promise<ApiKey> {
  const { data } = await apiClient.put<ApiKey>(`/keys/${id}`, updates)
  return data
}

export interface BulkUpdateApiKeysResult {
  succeededIds: number[]
  failures: Array<{ id: number; error: unknown }>
}

/** Reuse per-key validation and permissions, with at most five requests in flight. */
export async function bulkUpdate(
  ids: number[],
  updates: UpdateApiKeyRequest
): Promise<BulkUpdateApiKeysResult> {
  const uniqueIds = [...new Set(ids)]
  const result: BulkUpdateApiKeysResult = { succeededIds: [], failures: [] }
  for (let offset = 0; offset < uniqueIds.length; offset += 5) {
    const batch = uniqueIds.slice(offset, offset + 5)
    const responses = await Promise.allSettled(batch.map((id) => update(id, updates)))
    responses.forEach((response, index) => {
      if (response.status === 'fulfilled') {
        result.succeededIds.push(batch[index])
      } else {
        result.failures.push({ id: batch[index], error: response.reason })
      }
    })
  }
  return result
}

/**
 * Delete API key
 * @param id - API key ID
 * @returns Success confirmation
 */
export async function deleteKey(id: number): Promise<{ message: string }> {
  const { data } = await apiClient.delete<{ message: string }>(`/keys/${id}`)
  return data
}

/**
 * Toggle API key status (active/inactive)
 * @param id - API key ID
 * @param status - New status
 * @returns Updated API key
 */
export async function toggleStatus(id: number, status: 'active' | 'inactive'): Promise<ApiKey> {
  return update(id, { status })
}

export type KeyDetectApi = 'chat_completions' | 'responses' | 'messages' | 'gemini'

export interface KeyDetectOptions {
  models: string[]
  default_model: string
  default_api: string
  platform: string
  apis: string[]
  warning?: string
}

export interface KeyDetectCandidate {
  model: string
  display_name: string
  family: string
  family_name: string
  score: number
  probability: number | null
}

export interface KeyDetectAnalysis {
  decision: string
  prediction: string
  prediction_name: string
  family_prediction: string
  family_prediction_name: string
  results: KeyDetectCandidate[]
  ranking_score: number | null
  probability: number | null
  probability_status: string
  probability_scope: string | null
  used_outputs: number
  diagnostics: Array<{
    index: number
    parsed_numbers: number
    minimum_numbers: number
    accepted: boolean
    raw_out_of_range_count: number
  }>
  evidence: {
    insufficient: boolean
    label: string
    reason: string
    threshold: number | null
    method: string
  }
}

export interface KeyDetectSample {
  state: string
  text: string
  raw_text: string
  count: number
  expected_count: number
  first_byte_ms: number | null
  response_model: string | null
  response_id: string | null
  error: string | null
}

export interface KeyDetectResponse {
  model: string
  api: string
  duration_ms: number
  bank_built_at: string
  result: {
    challenges: Array<{ id: string; expected_count: number; prompt: string }>
    samples: KeyDetectSample[]
    analysis: KeyDetectAnalysis | null
    error: string | null
  }
}

export async function getDetectOptions(
  id: number,
  options?: { signal?: AbortSignal }
): Promise<KeyDetectOptions> {
  const { data } = await apiClient.get<KeyDetectOptions>(`/keys/${id}/detect/options`, {
    signal: options?.signal
  })
  return data
}

export async function detect(
  id: number,
  payload: { model: string; api: string },
  options?: { signal?: AbortSignal }
): Promise<KeyDetectResponse> {
  const { data } = await apiClient.post<KeyDetectResponse>(`/keys/${id}/detect`, payload, {
    timeout: 360000,
    signal: options?.signal
  })
  return data
}

export const keysAPI = {
  list,
  getById,
  create,
  update,
  bulkUpdate,
  delete: deleteKey,
  toggleStatus,
  getDetectOptions,
  detect
}

export default keysAPI
