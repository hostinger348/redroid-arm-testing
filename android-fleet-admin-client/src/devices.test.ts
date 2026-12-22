import { describe, expect, it, vi } from 'vitest'
import {
  DeviceError,
  devicesAPI,
  parseDevice,
  parseDeviceActionResult,
  parseDeviceHealth,
  parseDeviceList,
  parseDeviceState,
  parseObservability,
} from './devices'
import type { DeviceTransport } from './devices'

const tenantID = 'a02e6181-2da1-47c3-b98b-33926d24f982'
const deviceID = 'e590f6c4-47b9-45ef-a4ff-27d63d2c1e6f'
const workerID = '89ba5e7b-1f2e-43e0-8c42-7f468bc7f9f0'
const token = 'access-token'

const device = {
  id: deviceID,
  tenant_id: tenantID,
  name: 'Pixel 11',
  state: 'stopped',
  android_version: 14,
  execution_backend: 'redroid-arm',
  identity: { model: 'Pixel 11' },
  created_at: '2026-12-12T00:00:00Z',
  updated_at: '2026-12-12T01:00:00Z',
}

function deviceTransport(responses: Array<() => Response | Promise<Response>>) {
  const calls: Array<{ url: string; init?: RequestInit }> = []
  const fn = vi.fn(async (url: string, init?: RequestInit) => {
    calls.push({ url, init })
    const next = responses.shift()
    if (!next) throw new Error('unexpected device request')
    return next()
  })
  return { transport: fn as unknown as DeviceTransport, calls }
}

describe('device parsing', () => {
  it('carries the latest activation credential in headers, never in the URL', async () => {
    const { transport, calls } = deviceTransport([
      () => Response.json({ devices: [] }),
      () => Response.json({ devices: [] }),
    ])
    let certificate = 'first-certificate'
    const api = devicesAPI(transport, () => certificate)
    await api.list(token)
    certificate = 'second-certificate'
    await api.list(token)
    expect(calls[0].init?.headers).toMatchObject({ 'X-ZeloDroid-Activation': 'first-certificate' })
    expect(calls[1].init?.headers).toMatchObject({ 'X-ZeloDroid-Activation': 'second-certificate' })
    expect(calls[1].url).not.toContain('certificate')
  })

  it('distinguishes an invalid entitlement from a role denial', async () => {
    const { transport } = deviceTransport([
      () => Response.json({ error: { code: 'activation_required' } }, { status: 403 }),
    ])
    await expect(devicesAPI(transport).list(token)).rejects.toMatchObject({ code: 'activation_required' })
  })
  it('accepts a canonical device record', () => {
    const parsed = parseDevice(device)
    expect(parsed).toEqual({
      id: deviceID,
      tenantID,
      name: 'Pixel 11',
      state: 'stopped',
      androidVersion: 14,
      executionBackend: 'redroid-arm',
      identity: { model: 'Pixel 11' },
      createdAt: device.created_at,
      updatedAt: device.updated_at,
      destroyedAt: undefined,
    })
  })

  it('accepts a device without an optional android version', () => {
    const { android_version: _dropped, ...withoutVersion } = device
    expect(parseDevice(withoutVersion).androidVersion).toBeUndefined()
  })

  it('rejects malformed device records', () => {
    for (const value of [
      null,
      {},
      { ...device, id: 'not-a-uuid' },
      { ...device, tenant_id: 'bad' },
      { ...device, state: 'hovering' },
      { ...device, execution_backend: '' },
      { ...device, identity: 'not-an-object' },
      { ...device, created_at: 'not-a-date' },
      { ...device, android_version: 'fourteen' },
      { ...device, destroyed_at: 'nope' },
    ]) {
      expect(() => parseDevice(value)).toThrow(DeviceError)
    }
  })

  it('parses the list, state, health and action envelopes', () => {
    expect(parseDeviceList({ devices: [device] })).toHaveLength(1)
    expect(() => parseDeviceList({ devices: 'nope' })).toThrow(DeviceError)

    const state = parseDeviceState({
      device_id: deviceID, state: 'running', updated_at: device.updated_at,
    })
    expect(state).toEqual({ deviceID, state: 'running', updatedAt: device.updated_at, destroyedAt: undefined })

    const health = parseDeviceHealth({
      status: 'degraded', total: 3, states: { running: 1, failed: 2 },
    })
    expect(health).toEqual({ status: 'degraded', total: 3, states: { running: 1, failed: 2 } })
    expect(() => parseDeviceHealth({ status: 'weird', total: 0, states: {} })).toThrow(DeviceError)

    const action = parseDeviceActionResult({
      device,
      lease: {
        id: '3f2f3a2e-1b1b-4c4c-8d8d-9e9e5f6a7b8c',
        tenant_id: tenantID,
        profile_id: deviceID,
        worker_id: workerID,
        state: 'active',
        starts_at: device.updated_at,
        expires_at: '2026-12-12T02:00:00Z',
      },
    })
    expect(action.device.id).toBe(deviceID)
    expect(action.lease).toMatchObject({ state: 'active', workerID })
  })
})

it('parses the truthful observability snapshot', () => {
    const withoutLease = parseObservability({
      device_id: deviceID,
      telemetry: { available: false, reason: 'worker_required' },
      logs: { available: false, reason: 'worker_required' },
      backup: { available: false, reason: 'worker_required' },
    })
    expect(withoutLease.lease).toBeUndefined()
    expect(withoutLease).toMatchObject({
      deviceID,
      telemetry: { available: false, reason: 'worker_required' },
      backup: { available: false, reason: 'worker_required' },
    })

    const withLease = parseObservability({
      device_id: deviceID,
      lease: { worker_id: workerID, state: 'active', starts_at: device.updated_at, expires_at: '2026-12-12T02:00:00Z' },
      telemetry: { available: false, reason: 'worker_required' },
      logs: { available: false, reason: 'worker_required' },
      backup: { available: false, reason: 'worker_required' },
    })
    expect(withLease.lease).toMatchObject({ workerID, state: 'active', startsAt: device.updated_at })

    for (const value of [
      null,
      {},
      { device_id: 'bad', telemetry: { available: false, reason: 'x' }, logs: { available: false, reason: 'x' }, backup: { available: false, reason: 'x' } },
      { device_id: deviceID, telemetry: { available: 'yes', reason: 'x' }, logs: { available: false, reason: 'x' }, backup: { available: false, reason: 'x' } },
      { device_id: deviceID, telemetry: { available: false, reason: 'x' }, logs: null, backup: { available: false, reason: 'x' } },
      { device_id: deviceID, telemetry: { available: false, reason: 'x' }, logs: { available: false, reason: 'x' }, backup: { available: false, reason: 'x' }, lease: { state: 'active', starts_at: 'bad', expires_at: '2026-12-12T02:00:00Z' } },
    ]) {
      expect(() => parseObservability(value)).toThrow(DeviceError)
    }
  })

describe('devicesAPI', () => {
  it('lists devices with the bearer token and optional state filter', async () => {
    const { transport, calls } = deviceTransport([
      () => Response.json({ devices: [device] }),
    ])
    const api = devicesAPI(transport)
    const result = await api.list(token, { state: 'stopped' })

    expect(result).toHaveLength(1)
    expect(result[0].name).toBe('Pixel 11')
    expect(calls).toHaveLength(1)
    expect(calls[0].url).toBe('http://127.0.0.1:8080/v1/devices?state=stopped')
    expect(calls[0].init).toMatchObject({
      method: 'GET',
      headers: { Authorization: 'Bearer access-token', Accept: 'application/json' },
    })
  })

  it('creates a device with the submitted name and execution backend', async () => {
    const { transport, calls } = deviceTransport([
      () => Response.json({ device }, { status: 201 }),
    ])
    await devicesAPI(transport).create(token, { name: '  Pixel 11  ', executionBackend: 'docker-android' })

    expect(calls[0].url).toBe('http://127.0.0.1:8080/v1/devices')
    expect(calls[0].init?.method).toBe('POST')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      name: 'Pixel 11',
      execution_backend: 'docker-android',
    })
  })

  it('fetches the observability snapshot with the bearer token', async () => {
    const { transport, calls } = deviceTransport([
      () => Response.json({
        device_id: deviceID,
        telemetry: { available: false, reason: 'worker_required' },
        logs: { available: false, reason: 'worker_required' },
        backup: { available: false, reason: 'worker_required' },
      }),
    ])
    const result = await devicesAPI(transport).observability(token, deviceID)
    expect(result.deviceID).toBe(deviceID)
    expect(result.telemetry.available).toBe(false)
    expect(calls[0].url).toBe(`http://127.0.0.1:8080/v1/devices/${deviceID}/observability`)
    expect(calls[0].init?.method).toBe('GET')
  })

  it('parses a start result with a lease', async () => {
    const { transport } = deviceTransport([
      () => Response.json({
        device: { ...device, state: 'running' },
        lease: {
          id: workerID, tenant_id: tenantID, profile_id: deviceID, worker_id: workerID,
          state: 'active', starts_at: device.updated_at, expires_at: device.updated_at,
        },
      }),
    ])
    const result = await devicesAPI(transport).start(token, deviceID)
    expect(result.device.state).toBe('running')
    expect(result.lease.workerID).toBe(workerID)
  })

  it.each([
    [404, 'not_found', 'not_found'],
    [409, 'state_conflict', 'state_conflict'],
    [409, 'conflict', 'name_taken'],
    [503, 'worker_unavailable', 'worker_unavailable'],
    [403, 'forbidden', 'forbidden'],
  ])('maps HTTP %i (%s) to the actionable device error', async (status, code, expected) => {
    const { transport } = deviceTransport([
      () => Response.json({ error: { code, message: 'detail', request_id: 'req' } }, { status }),
    ])
    await expect(devicesAPI(transport).start(token, deviceID)).rejects.toMatchObject({
      code: expected,
      status,
    })
  })

  it('maps a non-JSON error body to the status-derived error', async () => {
    const { transport } = deviceTransport([
      () => new Response('Service Unavailable', { status: 503 }),
    ])
    await expect(devicesAPI(transport).list(token)).rejects.toMatchObject({ code: 'backend_unavailable' })
  })

  it('separates an unreachable control plane from a rejected request', async () => {
    const offline = vi.fn().mockRejectedValue(new Error('connection refused')) as unknown as DeviceTransport
    await expect(devicesAPI(offline).list(token)).rejects.toMatchObject({ code: 'network' })
  })
})
