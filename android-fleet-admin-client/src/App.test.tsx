// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import type { Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import App from './App'
import type { AppServices } from './App'
import { ActivationError } from './activation'
import type { License, StoredActivation } from './activation'
import { SessionError } from './controlPlane'

vi.mock('./realtime', () => ({
  subscribeEventStream: vi.fn(() => ({ close: vi.fn() })),
}))

const license: License = {
  id: 'license-1', tenantID: 'tenant-1', product: 'zelodroid-client',
  environment: 'staging', status: 'issued', revision: 1,
  expiresAt: '2027-01-01T00:00:00Z', machineTransferred: false,
}
const stored: StoredActivation = { certificate: 'protected.certificate.test', license }
const user = { userID: 'user-1', email: '', displayName: 'Operator', tenantID: 'tenant-1', role: 'viewer' as const, scopes: ['device:read'] }

describe('desktop activation/session gate', () => {
  let container: HTMLDivElement
  let root: Root
  let services: AppServices

  beforeEach(() => {
    vi.useFakeTimers()
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    window.location.hash = '#/workspace'
    container = document.createElement('div')
    document.body.append(container)
    root = createRoot(container)
    services = {
      api: { me: vi.fn().mockResolvedValue(user), logout: vi.fn().mockResolvedValue(undefined), exchange: vi.fn(), rotate: vi.fn() },
      firebase: { configured: true, signIn: vi.fn().mockResolvedValue('firebase-id-token') },
      activation: { verify: vi.fn().mockResolvedValue(license), activate: vi.fn() },
      identity: { publicKey: vi.fn(), prove: vi.fn() },
      store: { load: vi.fn().mockResolvedValue(stored), save: vi.fn().mockResolvedValue(undefined), clear: vi.fn() },
      sessionStore: { load: vi.fn().mockResolvedValue(null), save: vi.fn().mockResolvedValue(undefined), clear: vi.fn().mockResolvedValue(undefined) },
      adminStore: { load: vi.fn().mockResolvedValue(null), save: vi.fn().mockResolvedValue(undefined), clear: vi.fn().mockResolvedValue(undefined) },
      adminActivation: { activate: vi.fn(), verify: vi.fn() },
      devices: { list: vi.fn().mockResolvedValue([]), health: vi.fn().mockResolvedValue({ status: 'ok', total: 0, states: {} }), get: vi.fn(), state: vi.fn(), create: vi.fn(), start: vi.fn(), stop: vi.fn(), restart: vi.fn(), destroy: vi.fn(), observability: vi.fn() },
    }
  })

  afterEach(async () => {
    await act(async () => root.unmount())
    container.remove()
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  async function mountAndSignIn() {
    await act(async () => root.render(<App services={services} />))
    const input = container.querySelector<HTMLInputElement>('#token')!
    input.value = 'user-token'
    await act(async () => {
      container.querySelector('#development-sign-in')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    })
  }

  it('validates sign-in with the protected activation certificate', async () => {
    await mountAndSignIn()
    expect(services.api.me).toHaveBeenCalledWith('user-token', stored.certificate)
    expect(container.textContent).toContain('Operator session')
  })

  it('keeps a successful periodic activation check from discarding the session', async () => {
    await mountAndSignIn()
    await act(async () => { await vi.advanceTimersByTimeAsync(60_000) })
    expect(services.activation.verify).toHaveBeenCalledTimes(2)
    expect(container.textContent).toContain('Operator session')
    expect(services.api.logout).not.toHaveBeenCalled()
  })

  it('locks and revokes the local session after a periodic license revocation', async () => {
    await mountAndSignIn()
    vi.mocked(services.activation.verify).mockRejectedValueOnce(new ActivationError('license_revoked', undefined, 403))
    await act(async () => { await vi.advanceTimersByTimeAsync(60_000) })
    expect(container.textContent).toContain('Activation blocked')
    expect(container.textContent).not.toContain('Operator session')
    expect(services.api.logout).toHaveBeenCalledWith('user-token')
    expect(services.store.clear).not.toHaveBeenCalled()
  })

  it('fails closed on periodic entitlement outage without deleting saved state', async () => {
    await mountAndSignIn()
    vi.mocked(services.activation.verify).mockRejectedValueOnce(new ActivationError('network'))
    await act(async () => { await vi.advanceTimersByTimeAsync(60_000) })
    expect(container.textContent).toContain('Activation could not be checked')
    expect(container.textContent).not.toContain('Operator session')
    expect(services.store.clear).not.toHaveBeenCalled()
    expect(services.api.logout).toHaveBeenCalledWith('user-token')
  })

  it('does not overlap a slow periodic proof request', async () => {
    await mountAndSignIn()
    let finish!: (value: License) => void
    vi.mocked(services.activation.verify).mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    await act(async () => { await vi.advanceTimersByTimeAsync(120_000) })
    expect(services.activation.verify).toHaveBeenCalledTimes(2)
    await act(async () => { finish(license) })
    expect(container.textContent).toContain('Operator session')
  })

  it('never mounts device routes without device:read scope', async () => {
    vi.mocked(services.api.me).mockResolvedValue({ ...user, scopes: [] })
    window.location.hash = '#/devices/device-1'
    await mountAndSignIn()
    expect(container.textContent).toContain('Operator session')
    expect(services.devices.get).not.toHaveBeenCalled()
    expect(services.devices.list).not.toHaveBeenCalled()
  })

  it('does not open the workspace when certificate/customer validation is rejected', async () => {
    vi.mocked(services.api.me).mockRejectedValue(new SessionError('Activation does not belong to this customer.', true))
    await mountAndSignIn()
    expect(container.textContent).toContain('Activation does not belong to this customer.')
    expect(container.textContent).not.toContain('Operator session')
  })

  it('clears the old user context if protected activation switches tenants', async () => {
    await mountAndSignIn()
    const replacement = { ...license, tenantID: 'tenant-2', id: 'license-2' }
    vi.mocked(services.store.load).mockResolvedValue({ certificate: 'another.protected.certificate', license: replacement })
    vi.mocked(services.activation.verify).mockResolvedValue(replacement)
    await act(async () => { await vi.advanceTimersByTimeAsync(60_000) })
    expect(container.textContent).toContain('Sign in to the workspace')
    expect(container.textContent).not.toContain('Operator session')
    expect(services.api.logout).toHaveBeenCalledWith('user-token')
  })

  it('signs an operator in through Firebase and the activated tenant bridge', async () => {
    const persist = vi.spyOn(Storage.prototype, 'setItem')
    const tokens = { accessToken: 'new-access', refreshToken: 'new-refresh', expiresAt: Date.now() + 900_000 }
    vi.mocked(services.api.exchange).mockResolvedValue(tokens)
    await act(async () => root.render(<App services={services} />))
    container.querySelector<HTMLInputElement>('#email')!.value = 'operator@example.test'
    const password = container.querySelector<HTMLInputElement>('#password')!
    password.value = 'not-a-real-password'
    await act(async () => {
      container.querySelector('#password-sign-in')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    })
    expect(services.firebase.signIn).toHaveBeenCalledWith('operator@example.test', 'not-a-real-password')
    expect(services.api.exchange).toHaveBeenCalledWith('firebase-id-token', license.tenantID, stored.certificate, undefined)
    expect(services.api.me).toHaveBeenCalledWith('new-access', stored.certificate)
    expect(container.textContent).toContain('Operator session')
    expect(password.value).toBe('')
    expect(persist).not.toHaveBeenCalled()
    persist.mockRestore()
  })
})
