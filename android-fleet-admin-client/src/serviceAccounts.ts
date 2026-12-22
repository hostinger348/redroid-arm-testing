import { fetch as nativeFetch } from '@tauri-apps/plugin-http'

import { controlPlaneOrigin } from './endpoint'

// The five canonical authorization scopes the control plane accepts for a
// service account (Fleet Engineering Addendum Part 7.5).
export const serviceScopes = [
  'device:read',
  'device:write',
  'session:read',
  'session:run',
  'artifact:read',
] as const

export type ServiceAccount = {
  id: string
  tenantID: string
  name: string
  description: string
  scopes: string[]
  status: string
  rateLimitPerMinute: number
  createdBy?: string
  createdAt: string
  updatedAt: string
  lastUsedAt?: string
}

export type ServiceAccountKey = {
  id: string
  serviceAccountID: string
  createdAt: string
  expiresAt: string
  graceUntil?: string
  revokedAt?: string
  lastUsedAt?: string
}

export type CreatedServiceAccount = {
  serviceAccount: ServiceAccount
  key: string
  keyMetadata: ServiceAccountKey
}

export type CreateServiceAccountInput = {
  name: string
  description?: string
  scopes: string[]
  rateLimitPerMinute?: number
}

export type ServiceAccountErrorCode =
  | 'network'
  | 'unauthenticated'
  | 'forbidden'
  | 'admin_entitlement_required'
  | 'not_found'
  | 'invalid_request'
  | 'conflict'
  | 'state_conflict'
  | 'invalid_response'
  | 'http_error'

const messages: Record<ServiceAccountErrorCode, string> = {
  network: `Could not reach the control plane at ${controlPlaneOrigin()}.`,
  unauthenticated: 'This session is no longer authorized. Sign in again.',
  forbidden: 'This role is not allowed to manage service accounts.',
  admin_entitlement_required: 'The administrator console requires a current zelodroid-admin activation.',
  not_found: 'That service account no longer exists.',
  invalid_request: 'The request was rejected by the control plane.',
  conflict: 'A service account with this name already exists.',
  state_conflict: 'The service account is in a state that cannot make that change.',
  invalid_response: 'The control plane returned an unexpected service-account response.',
  http_error: 'The service-account request was rejected by the control plane.',
}

export class ServiceAccountError extends Error {
  constructor(
    readonly code: ServiceAccountErrorCode,
    message = messages[code],
    readonly status?: number,
  ) {
    super(message)
    this.name = 'ServiceAccountError'
  }
}

export type ServiceAccountTransport = typeof nativeFetch

function record(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

function timestamp(value: unknown): string | null {
  return typeof value === 'string' && !Number.isNaN(Date.parse(value)) ? value : null
}

function integer(value: unknown): value is number {
  return typeof value === 'number' && Number.isInteger(value)
}

const uuidPattern = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/

export function parseServiceAccount(value: unknown): ServiceAccount {
  if (!record(value) ||
    typeof value.id !== 'string' || !uuidPattern.test(value.id) ||
    typeof value.tenant_id !== 'string' || !uuidPattern.test(value.tenant_id) ||
    typeof value.name !== 'string' || value.name.trim() === '' ||
    typeof value.description !== 'string' ||
    !Array.isArray(value.scopes) || !value.scopes.every(scope => typeof scope === 'string') ||
    typeof value.status !== 'string' || value.status === '' ||
    !integer(value.rate_limit_per_minute) ||
    !timestamp(value.created_at) || !timestamp(value.updated_at)) {
    throw new ServiceAccountError('invalid_response')
  }
  if (value.created_by !== undefined &&
    (typeof value.created_by !== 'string' || !uuidPattern.test(value.created_by))) {
    throw new ServiceAccountError('invalid_response')
  }
  if (value.last_used_at !== undefined && !timestamp(value.last_used_at)) {
    throw new ServiceAccountError('invalid_response')
  }
  return {
    id: value.id,
    tenantID: value.tenant_id,
    name: value.name,
    description: value.description,
    scopes: value.scopes as string[],
    status: value.status,
    rateLimitPerMinute: value.rate_limit_per_minute,
    createdBy: value.created_by as string | undefined,
    createdAt: value.created_at as string,
    updatedAt: value.updated_at as string,
    lastUsedAt: value.last_used_at as string | undefined,
  }
}

function parseKey(value: unknown): ServiceAccountKey {
  if (!record(value) ||
    typeof value.id !== 'string' || !uuidPattern.test(value.id) ||
    typeof value.service_account_id !== 'string' || !uuidPattern.test(value.service_account_id) ||
    !timestamp(value.created_at) || !timestamp(value.expires_at)) {
    throw new ServiceAccountError('invalid_response')
  }
  return {
    id: value.id,
    serviceAccountID: value.service_account_id,
    createdAt: value.created_at as string,
    expiresAt: value.expires_at as string,
    graceUntil: value.grace_until as string | undefined,
    revokedAt: value.revoked_at as string | undefined,
    lastUsedAt: value.last_used_at as string | undefined,
  }
}

function parseCreated(value: unknown): CreatedServiceAccount {
  if (!record(value) ||
    typeof value.key !== 'string' || value.key === '' ||
    !record(value.service_account) || !record(value.key_metadata)) {
    throw new ServiceAccountError('invalid_response')
  }
  return {
    serviceAccount: parseServiceAccount(value.service_account),
    key: value.key,
    keyMetadata: parseKey(value.key_metadata),
  }
}

export function parseServiceAccountList(value: unknown): ServiceAccount[] {
  if (!record(value) || !Array.isArray(value.service_accounts)) {
    throw new ServiceAccountError('invalid_response')
  }
  return value.service_accounts.map(parseServiceAccount)
}

const codeByEnvelope: Record<string, ServiceAccountErrorCode> = {
  activation_required: 'admin_entitlement_required',
  admin_entitlement_required: 'admin_entitlement_required',
  unauthenticated: 'unauthenticated',
  forbidden: 'forbidden',
  not_found: 'not_found',
  conflict: 'conflict',
  state_conflict: 'state_conflict',
  invalid_request: 'invalid_request',
}

const codeByStatus: Record<number, ServiceAccountErrorCode> = {
  400: 'invalid_request',
  401: 'unauthenticated',
  403: 'admin_entitlement_required',
  404: 'not_found',
  409: 'conflict',
}

async function responseError(response: Response): Promise<ServiceAccountError> {
  try {
    const body: unknown = await response.json()
    if (record(body) && record(body.error) && typeof body.error.code === 'string' &&
      Object.hasOwn(codeByEnvelope, body.error.code)) {
      return new ServiceAccountError(codeByEnvelope[body.error.code], undefined, response.status)
    }
  } catch {
    // Non-JSON bodies fall through to the status-derived error below.
  }
  const code = codeByStatus[response.status] ??
    (response.status >= 500 ? 'http_error' : 'http_error')
  return new ServiceAccountError(code, undefined, response.status)
}

export interface ServiceAccountsAPI {
  list(token: string): Promise<ServiceAccount[]>
  create(token: string, input: CreateServiceAccountInput): Promise<CreatedServiceAccount>
  rotate(token: string, id: string): Promise<CreatedServiceAccount>
  revoke(token: string, id: string): Promise<ServiceAccount>
}

export function serviceAccountsAPI(
  transport: ServiceAccountTransport = nativeFetch,
  adminCertificate?: () => string,
): ServiceAccountsAPI {
  async function call(path: string, token: string, init: { method: string; body?: unknown }): Promise<Response> {
    let response: Response
    try {
      response = await transport(`${controlPlaneOrigin()}${path}`, {
        method: init.method,
        headers: {
          Authorization: `Bearer ${token}`,
          Accept: 'application/json',
          ...(adminCertificate ? { 'X-ZeloDroid-Admin-Activation': adminCertificate() } : {}),
          ...(init.body === undefined ? {} : { 'Content-Type': 'application/json' }),
        },
        body: init.body === undefined ? undefined : JSON.stringify(init.body),
        cache: 'no-store',
        maxRedirections: 0,
        connectTimeout: 5000,
        signal: AbortSignal.timeout(8000),
      })
    } catch {
      throw new ServiceAccountError('network')
    }
    if (!response.ok) throw await responseError(response)
    return response
  }

  async function readJSON(response: Response): Promise<unknown> {
    try {
      return await response.json()
    } catch {
      throw new ServiceAccountError('invalid_response')
    }
  }

  return {
    async list(token) {
      const response = await call('/v1/auth/service-accounts', token, { method: 'GET' })
      return parseServiceAccountList(await readJSON(response))
    },

    async create(token, input) {
      const body: Record<string, unknown> = { name: input.name.trim(), scopes: input.scopes }
      if (input.description !== undefined) body.description = input.description
      if (input.rateLimitPerMinute !== undefined) body.rate_limit_per_minute = input.rateLimitPerMinute
      const response = await call('/v1/auth/service-accounts', token, { method: 'POST', body })
      return parseCreated(await readJSON(response))
    },

    async rotate(token, id) {
      const response = await call(`/v1/auth/service-accounts/${encodeURIComponent(id)}/rotate`, token, { method: 'POST' })
      return parseCreated(await readJSON(response))
    },

    async revoke(token, id) {
      const response = await call(`/v1/auth/service-accounts/${encodeURIComponent(id)}`, token, { method: 'DELETE' })
      const body = await readJSON(response)
      if (!record(body) || !record(body.service_account) || body.revoked !== true) {
        throw new ServiceAccountError('invalid_response')
      }
      return parseServiceAccount(body.service_account)
    },
  }
}