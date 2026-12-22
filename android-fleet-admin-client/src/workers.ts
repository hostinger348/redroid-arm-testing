import { fetch as nativeFetch } from '@tauri-apps/plugin-http'

import { controlPlaneOrigin } from './endpoint'

export type WorkerEnrollment = {
  id: string
  name: string
  capacityProfiles: number
  expiresAt: string
  usedAt?: string
  workerID?: string
  workerStatus?: string
  workerLastHeartbeatAt?: string
  createdAt: string
}

export type CreatedEnrollment = {
  enrollment: WorkerEnrollment
  enrollmentCode: string
}

export type CreateEnrollmentInput = {
  name: string
  capacityProfiles?: number
}

export type WorkerEnrollmentErrorCode =
  | 'network'
  | 'unauthenticated'
  | 'admin_entitlement_required'
  | 'invalid_request'
  | 'conflict'
  | 'invalid_response'
  | 'http_error'

const messages: Record<WorkerEnrollmentErrorCode, string> = {
  network: `Could not reach the control plane at ${controlPlaneOrigin()}.`,
  unauthenticated: 'This session is no longer authorized. Sign in again.',
  admin_entitlement_required: 'The administrator console requires a current zelodroid-admin activation.',
  invalid_request: 'The enrollment request was rejected by the control plane.',
  conflict: 'A worker with this name already exists.',
  invalid_response: 'The control plane returned an unexpected worker-enrollment response.',
  http_error: 'The worker-enrollment request was rejected by the control plane.',
}

export class WorkerEnrollmentError extends Error {
  constructor(
    readonly code: WorkerEnrollmentErrorCode,
    message = messages[code],
    readonly status?: number,
  ) {
    super(message)
    this.name = 'WorkerEnrollmentError'
  }
}

export type WorkerTransport = typeof nativeFetch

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

export function parseWorkerEnrollment(value: unknown): WorkerEnrollment {
  if (!record(value) ||
    typeof value.id !== 'string' || !uuidPattern.test(value.id) ||
    typeof value.name !== 'string' || value.name.trim() === '' ||
    !integer(value.capacity_profiles) ||
    !timestamp(value.expires_at) || !timestamp(value.created_at)) {
    throw new WorkerEnrollmentError('invalid_response')
  }
  if (value.used_at !== undefined && !timestamp(value.used_at)) throw new WorkerEnrollmentError('invalid_response')
  if (value.worker_id !== undefined && (typeof value.worker_id !== 'string' || !uuidPattern.test(value.worker_id))) {
    throw new WorkerEnrollmentError('invalid_response')
  }
  if (value.worker_status !== undefined && typeof value.worker_status !== 'string') throw new WorkerEnrollmentError('invalid_response')
  if (value.worker_last_heartbeat_at !== undefined && !timestamp(value.worker_last_heartbeat_at)) {
    throw new WorkerEnrollmentError('invalid_response')
  }
  return {
    id: value.id,
    name: value.name,
    capacityProfiles: value.capacity_profiles,
    expiresAt: value.expires_at as string,
    usedAt: value.used_at as string | undefined,
    workerID: value.worker_id as string | undefined,
    workerStatus: value.worker_status as string | undefined,
    workerLastHeartbeatAt: value.worker_last_heartbeat_at as string | undefined,
    createdAt: value.created_at as string,
  }
}

export function parseEnrollmentList(value: unknown): WorkerEnrollment[] {
  if (!record(value) || !Array.isArray(value.enrollments)) {
    throw new WorkerEnrollmentError('invalid_response')
  }
  return value.enrollments.map(parseWorkerEnrollment)
}

export function parseCreatedEnrollment(value: unknown): CreatedEnrollment {
  if (!record(value) ||
    typeof value.enrollment_code !== 'string' || value.enrollment_code === '' ||
    !('enrollment' in value)) {
    throw new WorkerEnrollmentError('invalid_response')
  }
  return { enrollment: parseWorkerEnrollment(value.enrollment), enrollmentCode: value.enrollment_code }
}

const codeByEnvelope: Record<string, WorkerEnrollmentErrorCode> = {
  admin_entitlement_required: 'admin_entitlement_required',
  unauthenticated: 'unauthenticated',
  forbidden: 'admin_entitlement_required',
  conflict: 'conflict',
  invalid_request: 'invalid_request',
}

const codeByStatus: Record<number, WorkerEnrollmentErrorCode> = {
  400: 'invalid_request',
  401: 'unauthenticated',
  403: 'admin_entitlement_required',
  409: 'conflict',
}

async function responseError(response: Response): Promise<WorkerEnrollmentError> {
  try {
    const body: unknown = await response.json()
    if (record(body) && record(body.error) && typeof body.error.code === 'string' &&
      Object.hasOwn(codeByEnvelope, body.error.code)) {
      return new WorkerEnrollmentError(codeByEnvelope[body.error.code], undefined, response.status)
    }
  } catch {
    // A non-JSON body falls through to the status-derived code below.
  }
  const code = codeByStatus[response.status] ?? 'http_error'
  return new WorkerEnrollmentError(code, undefined, response.status)
}

export interface WorkersAPI {
  createEnrollment(token: string, input: CreateEnrollmentInput): Promise<CreatedEnrollment>
  listEnrollments(token: string): Promise<WorkerEnrollment[]>
}

export function workersAPI(
  transport: WorkerTransport = nativeFetch,
  adminCertificate?: () => string,
): WorkersAPI {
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
      throw new WorkerEnrollmentError('network')
    }
    if (!response.ok) throw await responseError(response)
    return response
  }

  async function readJSON(response: Response): Promise<unknown> {
    try {
      return await response.json()
    } catch {
      throw new WorkerEnrollmentError('invalid_response')
    }
  }

  return {
    async createEnrollment(token, input) {
      const body: Record<string, unknown> = { name: input.name.trim() }
      if (input.capacityProfiles !== undefined) body.capacity_profiles = input.capacityProfiles
      const response = await call('/v1/workers/enrollments', token, { method: 'POST', body })
      return parseCreatedEnrollment(await readJSON(response))
    },

    async listEnrollments(token) {
      const response = await call('/v1/workers/enrollments', token, { method: 'GET' })
      return parseEnrollmentList(await readJSON(response))
    },
  }
}