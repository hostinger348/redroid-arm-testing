import { describe, expect, it, vi } from 'vitest'
import {
  WorkerEnrollmentError,
  parseCreatedEnrollment,
  parseEnrollmentList,
  parseWorkerEnrollment,
  workersAPI,
} from './workers'
import type { WorkerTransport } from './workers'

const tenant = 'a02e6181-2da1-47c3-b98b-33926d24f982'
const enrollmentID = 'e590f6c4-47b9-45ef-a4ff-27d63d2c1e6f'
const workerID = 'f47ac10b-58cc-4372-a567-0e02b2c3d479'
const token = 'access-token'

const enrollment = {
  id: enrollmentID,
  name: 'redroid-01',
  capacity_profiles: 2,
  expires_at: '2026-12-13T01:00:00Z',
  created_at: '2026-12-13T00:00:00Z',
}

describe('worker enrollment parsing', () => {
  it('accepts a canonical enrollment', () => {
    const parsed = parseWorkerEnrollment(enrollment)
    expect(parsed).toEqual({
      id: enrollmentID,
      name: 'redroid-01',
      capacityProfiles: 2,
      expiresAt: '2026-12-13T01:00:00Z',
      createdAt: '2026-12-13T00:00:00Z',
      usedAt: undefined,
      workerID: undefined,
      workerStatus: undefined,
      workerLastHeartbeatAt: undefined,
    })
  })

  it('accepts a consumed enrollment with worker status', () => {
    const consumed = {
      ...enrollment,
      used_at: '2026-12-13T00:30:00Z',
      worker_id: workerID,
      worker_status: 'online',
      worker_last_heartbeat_at: '2026-12-13T00:30:05Z',
    }
    const parsed = parseWorkerEnrollment(consumed)
    expect(parsed.workerStatus).toBe('online')
    expect(parsed.workerID).toBe(workerID)
  })

  it('rejects malformed enrollments', () => {
    for (const value of [
      null,
      {},
      { ...enrollment, id: 'not-a-uuid' },
      { ...enrollment, capacity_profiles: 'two' },
      { ...enrollment, expires_at: 'not-a-date' },
      { ...enrollment, worker_id: 'not-a-uuid' },
    ]) {
      expect(() => parseWorkerEnrollment(value)).toThrow(WorkerEnrollmentError)
    }
  })
})

describe('worker enrollment list parsing', () => {
  it('parses an enrollment array', () => {
    const list = parseEnrollmentList({ enrollments: [enrollment] })
    expect(list).toHaveLength(1)
    expect(list[0].name).toBe('redroid-01')
  })

  it('rejects a missing array', () => {
    expect(() => parseEnrollmentList({})).toThrow(WorkerEnrollmentError)
  })
})

describe('created enrollment parsing', () => {
  it('parses the one-time code response', () => {
    const created = parseCreatedEnrollment({ enrollment, enrollment_code: 'zwe_abc123' })
    expect(created.enrollmentCode).toBe('zwe_abc123')
    expect(created.enrollment.name).toBe('redroid-01')
  })

  it('rejects a missing code', () => {
    expect(() => parseCreatedEnrollment({ enrollment })).toThrow(WorkerEnrollmentError)
  })
})

function transportFor(responses: Array<() => Response | Promise<Response>>) {
  const calls: Array<{ url: string; init?: RequestInit }> = []
  const fn = vi.fn(async (url: string, init?: RequestInit) => {
    calls.push({ url, init })
    const next = responses.shift()
    if (!next) throw new Error('unexpected workers request')
    return next()
  })
  return { transport: fn as unknown as WorkerTransport, calls }
}

describe('workers API', () => {
  it('creates an enrollment with the admin activation header', async () => {
    const { transport, calls } = transportFor([
      () => new Response(JSON.stringify({ enrollment, enrollment_code: 'zwe_abc123' }), { status: 201 }),
    ])
    const api = workersAPI(transport, () => 'admin.certificate.test')
    const result = await api.createEnrollment(token, { name: 'redroid-01', capacityProfiles: 2 })

    expect(result.enrollmentCode).toBe('zwe_abc123')
    expect(calls).toHaveLength(1)
    expect(calls[0].url).toBe('http://127.0.0.1:8080/v1/workers/enrollments')
    const headers = calls[0].init?.headers as Record<string, string>
    expect(headers['X-ZeloDroid-Admin-Activation']).toBe('admin.certificate.test')
    expect(calls[0].init?.body).toBe(JSON.stringify({ name: 'redroid-01', capacity_profiles: 2 }))
  })

  it('maps an admin-entitlement rejection', async () => {
    const { transport } = transportFor([
      () => new Response(JSON.stringify({ error: { code: 'admin_entitlement_required' } }), { status: 403 }),
    ])
    const api = workersAPI(transport)
    await expect(api.listEnrollments(token)).rejects.toMatchObject({
      code: 'admin_entitlement_required',
    })
  })

  it('maps a network failure', async () => {
    const transport = vi.fn(async () => { throw new Error('offline') }) as unknown as WorkerTransport
    const api = workersAPI(transport)
    await expect(api.listEnrollments(token)).rejects.toMatchObject({ code: 'network' })
  })
})