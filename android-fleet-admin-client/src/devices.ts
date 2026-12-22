import { fetch as nativeFetch } from '@tauri-apps/plugin-http'

import { controlPlaneOrigin } from './endpoint'

// The control plane owns the device state machine. These are the exact state
// values it returns from /v1/devices and /v1/devices/{id}/state.
export type DeviceState =
  | 'provisioning'
  | 'stopped'
  | 'starting'
  | 'running'
  | 'stopping'
  | 'failed'
  | 'destroyed'

export type Device = {
  id: string
  tenantID: string
  name: string
  state: DeviceState
  androidVersion?: number
  executionBackend: string
  identity: Record<string, unknown>
  purpose?: string
  capabilities?: string[]
  createdAt: string
  updatedAt: string
  destroyedAt?: string
}

export type DeviceHealth = {
  status: 'ok' | 'degraded'
  total: number
  states: Partial<Record<DeviceState, number>>
}

export type Lease = {
  id: string
  workerID?: string
  state: string
  startsAt: string
  expiresAt: string
}

export type DeviceActionResult = {
  device: Device
  lease: Lease
}

export type DeviceStateSnapshot = {
  deviceID: string
  state: DeviceState
  updatedAt: string
  destroyedAt?: string
}

export type Availability = {
  available: boolean
  reason: string
}

export type DeviceObservability = {
  deviceID: string
  lease?: {
    workerID?: string
    state: string
    startsAt: string
    expiresAt: string
  }
  telemetry: Availability
  logs: Availability
  backup: Availability
}

export type CreateDeviceInput = {
  name: string
  androidVersion?: number
  executionBackend?: 'redroid-arm' | 'docker-android'
  purpose?: string
  capabilities?: string[]
}

export type DeviceErrorCode =
  | 'network'
  | 'unauthenticated'
  | 'forbidden'
  | 'activation_required'
  | 'not_found'
  | 'invalid_request'
  | 'name_taken'
  | 'state_conflict'
  | 'worker_unavailable'
  | 'backend_unavailable'
  | 'invalid_response'
  | 'http_error'

const messages: Record<DeviceErrorCode, string> = {
  network: `Could not reach the control plane at ${controlPlaneOrigin()}.`,
  unauthenticated: 'This session is no longer authorized. Sign in again.',
  forbidden: 'This role is not allowed to manage devices.',
  activation_required: 'Client activation is no longer valid for this session. Revalidate activation before continuing.',
  not_found: 'That device no longer exists.',
  invalid_request: 'The request was rejected by the control plane.',
  name_taken: 'A device with this name already exists.',
  state_conflict: 'The device is in a state that cannot make that change.',
  worker_unavailable: 'No worker has spare capacity. Retry when a worker is online.',
  backend_unavailable: 'The local control plane is unavailable. Start it and retry.',
  invalid_response: 'The control plane returned an unexpected device response.',
  http_error: 'The device request was rejected by the control plane.',
}

const deviceStates = new Set<DeviceState>([
  'provisioning', 'stopped', 'starting', 'running', 'stopping', 'failed', 'destroyed',
])

const uuidPattern = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/

export class DeviceError extends Error {
  constructor(
    readonly code: DeviceErrorCode,
    message = messages[code],
    readonly status?: number,
  ) {
    super(message)
    this.name = 'DeviceError'
  }
}

export type DeviceTransport = typeof nativeFetch

function record(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

function timestamp(value: unknown): string | null {
  return typeof value === 'string' && !Number.isNaN(Date.parse(value)) ? value : null
}

function deviceState(value: unknown): value is DeviceState {
  return typeof value === 'string' && deviceStates.has(value as DeviceState)
}

function integer(value: unknown): value is number {
  return typeof value === 'number' && Number.isInteger(value)
}

export function parseDevice(value: unknown): Device {
  if (!record(value) ||
    typeof value.id !== 'string' || !uuidPattern.test(value.id) ||
    typeof value.tenant_id !== 'string' || !uuidPattern.test(value.tenant_id) ||
    typeof value.name !== 'string' || value.name.trim() === '' ||
    !deviceState(value.state) ||
    typeof value.execution_backend !== 'string' || value.execution_backend === '' ||
    !record(value.identity) ||
    !timestamp(value.created_at) || !timestamp(value.updated_at)) {
    throw new DeviceError('invalid_response')
  }
  if (value.android_version !== undefined && !integer(value.android_version)) {
    throw new DeviceError('invalid_response')
  }
  if (value.destroyed_at !== undefined && !timestamp(value.destroyed_at)) {
    throw new DeviceError('invalid_response')
  }
  if (value.purpose !== undefined && typeof value.purpose !== 'string' || value.capabilities !== undefined && (!Array.isArray(value.capabilities) || !value.capabilities.every(capability => typeof capability === 'string'))) {
    throw new DeviceError('invalid_response')
  }
  return {
    id: value.id,
    tenantID: value.tenant_id,
    name: value.name,
    state: value.state,
    androidVersion: value.android_version as number | undefined,
    executionBackend: value.execution_backend,
    identity: value.identity,
    ...(typeof value.purpose === 'string' ? { purpose: value.purpose } : {}),
    ...(Array.isArray(value.capabilities) ? { capabilities: value.capabilities as string[] } : {}),
    createdAt: value.created_at as string,
    updatedAt: value.updated_at as string,
    destroyedAt: value.destroyed_at as string | undefined,
  }
}

export function parseDeviceList(value: unknown): Device[] {
  if (!record(value) || !Array.isArray(value.devices)) {
    throw new DeviceError('invalid_response')
  }
  return value.devices.map(parseDevice)
}

export function parseDeviceEnvelope(value: unknown): Device {
  if (!record(value) || !('device' in value)) {
    throw new DeviceError('invalid_response')
  }
  return parseDevice(value.device)
}

export function parseDeviceActionResult(value: unknown): DeviceActionResult {
  if (!record(value) || !('device' in value) || !record(value.lease)) {
    throw new DeviceError('invalid_response')
  }
  const lease = value.lease
  if (typeof lease.id !== 'string' || !uuidPattern.test(lease.id) ||
    typeof lease.state !== 'string' || lease.state === '' ||
    !timestamp(lease.starts_at) || !timestamp(lease.expires_at)) {
    throw new DeviceError('invalid_response')
  }
  if (lease.worker_id !== undefined && typeof lease.worker_id !== 'string') {
    throw new DeviceError('invalid_response')
  }
  return {
    device: parseDevice(value.device),
    lease: {
      id: lease.id,
      workerID: lease.worker_id as string | undefined,
      state: lease.state,
      startsAt: lease.starts_at as string,
      expiresAt: lease.expires_at as string,
    },
  }
}

export function parseDeviceState(value: unknown): DeviceStateSnapshot {
  if (!record(value) ||
    typeof value.device_id !== 'string' || !uuidPattern.test(value.device_id) ||
    !deviceState(value.state) || !timestamp(value.updated_at)) {
    throw new DeviceError('invalid_response')
  }
  if (value.destroyed_at !== undefined && !timestamp(value.destroyed_at)) {
    throw new DeviceError('invalid_response')
  }
  return {
    deviceID: value.device_id,
    state: value.state,
    updatedAt: value.updated_at as string,
    destroyedAt: value.destroyed_at as string | undefined,
  }
}

export function parseObservability(value: unknown): DeviceObservability {
  if (!record(value) ||
    typeof value.device_id !== 'string' || !uuidPattern.test(value.device_id) ||
    !record(value.telemetry) || !record(value.logs) || !record(value.backup)) {
    throw new DeviceError('invalid_response')
  }
  const availability = (item: unknown): Availability => {
    if (!record(item) || typeof item.available !== 'boolean' || typeof item.reason !== 'string') {
      throw new DeviceError('invalid_response')
    }
    return { available: item.available as boolean, reason: item.reason as string }
  }
  let lease: DeviceObservability['lease']
  if (value.lease !== undefined) {
    if (!record(value.lease) ||
      typeof value.lease.state !== 'string' || value.lease.state === '' ||
      !timestamp(value.lease.starts_at) || !timestamp(value.lease.expires_at)) {
      throw new DeviceError('invalid_response')
    }
    if (value.lease.worker_id !== undefined && typeof value.lease.worker_id !== 'string') {
      throw new DeviceError('invalid_response')
    }
    lease = {
      workerID: value.lease.worker_id as string | undefined,
      state: value.lease.state as string,
      startsAt: value.lease.starts_at as string,
      expiresAt: value.lease.expires_at as string,
    }
  }
  return {
    deviceID: value.device_id as string,
    lease,
    telemetry: availability(value.telemetry),
    logs: availability(value.logs),
    backup: availability(value.backup),
  }
}

export function parseDeviceHealth(value: unknown): DeviceHealth {
  if (!record(value) ||
    (value.status !== 'ok' && value.status !== 'degraded') ||
    !integer(value.total) || !record(value.states)) {
    throw new DeviceError('invalid_response')
  }
  const states: Partial<Record<DeviceState, number>> = {}
  for (const [state, count] of Object.entries(value.states)) {
    if (!deviceState(state) || !integer(count)) throw new DeviceError('invalid_response')
    states[state as DeviceState] = count as number
  }
  return { status: value.status, total: value.total as number, states }
}

// The control plane error envelope is authoritative: it distinguishes a name
// conflict (409 `conflict`) from a lifecycle transition conflict (409
// `state_conflict`), and a missing worker (503 `worker_unavailable`) from a
// generic outage. Fall back to the HTTP status when the body is not JSON.
const codeByEnvelope: Record<string, DeviceErrorCode> = {
  activation_required: 'activation_required',
  unauthenticated: 'unauthenticated',
  forbidden: 'forbidden',
  not_found: 'not_found',
  conflict: 'name_taken',
  state_conflict: 'state_conflict',
  worker_unavailable: 'worker_unavailable',
  invalid_request: 'invalid_request',
  service_unavailable: 'backend_unavailable',
  internal: 'backend_unavailable',
}

const codeByStatus: Record<number, DeviceErrorCode> = {
  400: 'invalid_request',
  401: 'unauthenticated',
  403: 'forbidden',
  404: 'not_found',
  409: 'state_conflict',
}

async function responseError(response: Response): Promise<DeviceError> {
  try {
    const body: unknown = await response.json()
    if (record(body) && record(body.error) && typeof body.error.code === 'string') {
      const code = body.error.code
      if (Object.hasOwn(codeByEnvelope, code)) {
        return new DeviceError(codeByEnvelope[code], undefined, response.status)
      }
    }
  } catch {
    // A proxy or transport failure may return a non-JSON body. The HTTP status
    // remains the authoritative signal below.
  }
  const code = codeByStatus[response.status] ??
    (response.status >= 500 ? 'backend_unavailable' : 'http_error')
  return new DeviceError(code, undefined, response.status)
}

export function devicesAPI(transport: DeviceTransport = nativeFetch, certificate?: () => string): DevicesAPI {
  async function call(
    path: string,
    token: string,
    init: { method: string; body?: unknown },
  ): Promise<Response> {
    let response: Response
    try {
      response = await transport(`${controlPlaneOrigin()}${path}`, {
        method: init.method,
        headers: {
          Authorization: `Bearer ${token}`,
          Accept: 'application/json',
          ...(certificate ? { 'X-ZeloDroid-Activation': certificate() } : {}),
          ...(init.body === undefined ? {} : { 'Content-Type': 'application/json' }),
        },
        body: init.body === undefined ? undefined : JSON.stringify(init.body),
        cache: 'no-store',
        maxRedirections: 0,
        connectTimeout: 5000,
        signal: AbortSignal.timeout(8000),
      })
    } catch {
      throw new DeviceError('network')
    }
    if (!response.ok) throw await responseError(response)
    return response
  }

  async function readJSON(response: Response): Promise<unknown> {
    try {
      return await response.json()
    } catch {
      throw new DeviceError('invalid_response')
    }
  }

  return {
    async list(token, options = {}) {
      const query = new URLSearchParams()
      if (options.state) query.set('state', options.state)
      if (options.limit !== undefined) query.set('limit', String(options.limit))
      const suffix = query.size > 0 ? `?${query.toString()}` : ''
      const response = await call(`/v1/devices${suffix}`, token, { method: 'GET' })
      return parseDeviceList(await readJSON(response))
    },

    async health(token) {
      const response = await call('/v1/health/devices', token, { method: 'GET' })
      return parseDeviceHealth(await readJSON(response))
    },

    async get(token, id) {
      const response = await call(`/v1/devices/${encodeURIComponent(id)}`, token, { method: 'GET' })
      return parseDeviceEnvelope(await readJSON(response))
    },

    async state(token, id) {
      const response = await call(`/v1/devices/${encodeURIComponent(id)}/state`, token, { method: 'GET' })
      return parseDeviceState(await readJSON(response))
    },

    async observability(token, id) {
      const response = await call(`/v1/devices/${encodeURIComponent(id)}/observability`, token, { method: 'GET' })
      return parseObservability(await readJSON(response))
    },

    async create(token, input) {
      const body: Record<string, unknown> = { name: input.name.trim() }
      if (input.androidVersion !== undefined) body.android_version = input.androidVersion
      if (input.executionBackend) body.execution_backend = input.executionBackend
      if (input.purpose) body.purpose = input.purpose
      if (input.capabilities?.length) body.capabilities = input.capabilities
      const response = await call('/v1/devices', token, { method: 'POST', body })
      return parseDeviceEnvelope(await readJSON(response))
    },

    async start(token, id) {
      const response = await call(`/v1/devices/${encodeURIComponent(id)}/start`, token, { method: 'POST' })
      return parseDeviceActionResult(await readJSON(response))
    },

    async stop(token, id) {
      const response = await call(`/v1/devices/${encodeURIComponent(id)}/stop`, token, { method: 'POST' })
      return parseDeviceEnvelope(await readJSON(response))
    },

    async restart(token, id) {
      const response = await call(`/v1/devices/${encodeURIComponent(id)}/restart`, token, { method: 'POST' })
      return parseDeviceActionResult(await readJSON(response))
    },

    async destroy(token, id) {
      const response = await call(`/v1/devices/${encodeURIComponent(id)}`, token, { method: 'DELETE' })
      return parseDeviceEnvelope(await readJSON(response))
    },
  }
}

export interface DevicesAPI {
  list(token: string, options?: { state?: DeviceState; limit?: number }): Promise<Device[]>
  health(token: string): Promise<DeviceHealth>
  get(token: string, id: string): Promise<Device>
  state(token: string, id: string): Promise<DeviceStateSnapshot>
  observability(token: string, id: string): Promise<DeviceObservability>
  create(token: string, input: CreateDeviceInput): Promise<Device>
  start(token: string, id: string): Promise<DeviceActionResult>
  stop(token: string, id: string): Promise<Device>
  restart(token: string, id: string): Promise<DeviceActionResult>
  destroy(token: string, id: string): Promise<Device>
}
