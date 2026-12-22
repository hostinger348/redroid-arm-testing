import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { HumanSession } from './humanSession'
import type { SessionState } from './humanSession'
import { SessionError } from './controlPlane'
import type { SessionAPI, SessionTokens, UserSession } from './controlPlane'
import type { SessionStore, StoredSession } from './sessionStore'

const user: UserSession = { userID: 'u1', tenantID: 't1', role: 'viewer', scopes: ['device:read'], email: '', displayName: '' }
const tokens = (): SessionTokens => ({ accessToken: 'a1', refreshToken: 'r1', expiresAt: Date.now() + 900_000 })

describe('HumanSession', () => {
  let api: SessionAPI
  let states: SessionState[]
  let session: HumanSession

  beforeEach(() => {
    vi.useFakeTimers()
    api = {
      me: vi.fn().mockResolvedValue(user), exchange: vi.fn(), rotate: vi.fn(),
      logout: vi.fn().mockResolvedValue(undefined),
    }
    states = []
    session = new HumanSession(api, 'certificate', 't1', state => states.push(state))
  })
  afterEach(() => {
    session.dispose()
    vi.useRealTimers()
  })

  it('validates a credential before exposing a connected user', async () => {
    await session.connect(async () => tokens(), true)
    expect(api.me).toHaveBeenCalledWith('a1', 'certificate')
    expect(states.at(-1)).toEqual({ state: 'connected', user })
  })

  it('rotates once before expiry and validates the replacement with activation', async () => {
    await session.connect(async () => tokens(), true)
    vi.mocked(api.rotate).mockImplementation(async () => ({ ...tokens(), accessToken: 'a2', refreshToken: 'r2' }))
    await vi.advanceTimersByTimeAsync(840_000)
    expect(api.rotate).toHaveBeenCalledExactlyOnceWith('r1', 'certificate')
    expect(session.token).toBe('a2')
    expect(api.me).toHaveBeenLastCalledWith('a2', 'certificate')
    expect(api.logout).toHaveBeenCalledWith('a1')
    expect(api.logout).not.toHaveBeenCalledWith('a1', 'r1')
    await session.signOut()
    expect(api.logout).toHaveBeenCalledWith('a2', 'r2')
  })

  it('serializes simultaneous timer and manual revalidation', async () => {
    await session.connect(async () => tokens(), true)
    let finish!: (value: SessionTokens) => void
    vi.mocked(api.rotate).mockReturnValue(new Promise(resolve => { finish = resolve }))
    await vi.advanceTimersByTimeAsync(840_000)
    const first = session.revalidate()
    const second = session.revalidate()
    expect(api.rotate).toHaveBeenCalledTimes(1)
    finish({ ...tokens(), accessToken: 'a2', refreshToken: 'r2' })
    await Promise.all([first, second])
    expect(session.token).toBe('a2')
  })

  it('does not retry a refresh credential after an uncertain rotation result', async () => {
    await session.connect(async () => tokens(), true)
    vi.mocked(api.rotate).mockRejectedValue(new SessionError('Rotation outcome unknown.'))
    await vi.advanceTimersByTimeAsync(840_000)
    await session.revalidate()
    expect(api.rotate).toHaveBeenCalledTimes(1)
    expect(session.token).toBe('')
    expect(states.at(-1)?.state).toBe('disconnected')
    expect(api.logout).toHaveBeenCalledWith('a1', 'r1')
  })

  it('cleans up a late sign-in result after sign-out', async () => {
    let finish!: (value: SessionTokens) => void
    const connect = session.connect(() => new Promise(resolve => { finish = resolve }), true)
    await session.signOut()
    finish(tokens())
    await connect
    expect(session.token).toBe('')
    expect(api.me).not.toHaveBeenCalled()
    expect(api.logout).toHaveBeenCalledWith('a1', 'r1')
    expect(states.at(-1)?.state).toBe('disconnected')
  })

  it('revokes a late rotated credential instead of resurrecting a signed-out session', async () => {
    await session.connect(async () => tokens(), true)
    let finish!: (value: SessionTokens) => void
    vi.mocked(api.rotate).mockReturnValue(new Promise(resolve => { finish = resolve }))
    await vi.advanceTimersByTimeAsync(840_000)
    await session.signOut()
    finish({ ...tokens(), accessToken: 'a2', refreshToken: 'r2' })
    await Promise.resolve()
    await Promise.resolve()
    expect(session.token).toBe('')
    expect(api.logout).toHaveBeenCalledWith('a2', 'r2')
    expect(states.at(-1)?.state).toBe('disconnected')
  })

  it('cleans up pending sign-in credentials when its window is disposed', async () => {
    let finish!: (value: SessionTokens) => void
    const connect = session.connect(() => new Promise(resolve => { finish = resolve }), true)
    session.dispose()
    const count = states.length
    finish(tokens())
    await connect
    expect(api.logout).toHaveBeenCalledWith('a1', 'r1')
    expect(states).toHaveLength(count)
  })

  it('blocks administrator password sign-in rather than pretending MFA succeeded', async () => {
    vi.mocked(api.me).mockResolvedValue({ ...user, role: 'admin' })
    await session.connect(async () => tokens(), true)
    expect(session.token).toBe('')
    expect(states.at(-1)).toMatchObject({ state: 'disconnected', message: expect.stringContaining('MFA') })
    expect(api.logout).toHaveBeenCalledWith('a1', 'r1')
  })

  it('blocks role promotion to administrator during an operator refresh', async () => {
    await session.connect(async () => tokens(), true)
    vi.mocked(api.me).mockResolvedValue({ ...user, role: 'admin' })
    await session.revalidate()
    expect(session.token).toBe('')
    expect(api.logout).toHaveBeenCalledWith('a1', 'r1')
  })

  it('denies a different tenant even if the response is otherwise well formed', async () => {
    vi.mocked(api.me).mockResolvedValue({ ...user, tenantID: 'other' })
    await session.connect(async () => tokens(), true)
    expect(states.at(-1)?.state).toBe('disconnected')
    expect(session.token).toBe('')
  })

  it('does not accept a different user during session revalidation', async () => {
    await session.connect(async () => tokens(), true)
    vi.mocked(api.me).mockResolvedValue({ ...user, userID: 'u2' })
    await session.revalidate()
    expect(session.token).toBe('')
  })

  it('preserves a validated workspace on a transient introspection failure', async () => {
    await session.connect(async () => tokens(), true)
    vi.mocked(api.me).mockRejectedValue(new SessionError('offline'))
    await session.revalidate()
    expect(session.token).toBe('a1')
    expect(states.at(-1)).toMatchObject({ state: 'connected', warning: expect.any(String) })
  })

  it('retains credentials for explicit retry when first introspection is unavailable', async () => {
    vi.mocked(api.me).mockRejectedValueOnce(new SessionError('offline'))
    await session.connect(async () => tokens(), true)
    expect(states.at(-1)?.state).toBe('unavailable')
    await session.revalidate()
    expect(states.at(-1)?.state).toBe('connected')
  })

  it('reports an unconfirmed logout without restoring local credentials', async () => {
    await session.connect(async () => tokens(), true)
    vi.mocked(api.logout).mockRejectedValue(new SessionError('offline'))
    await session.signOut()
    expect(session.token).toBe('')
    expect(states.at(-1)).toMatchObject({ state: 'disconnected', message: expect.stringContaining('could not be confirmed') })
  })
})

describe('HumanSession credential persistence and restore', () => {
  let api: SessionAPI
  let states: SessionState[]
  let store: SessionStore

  const tenantID = 'a02e6181-2da1-47c3-b98b-33926d24f982'
  const userID = '9a4af8d1-bd96-4ec7-b6ff-0a66f9634945'
  const storedUser: UserSession = { ...user, tenantID, userID }
  const stored = {
    tenant_id: tenantID,
    user_id: userID,
    refresh_token: 'frt_stored-refresh',
  }

  function makeSession(): HumanSession {
    return new HumanSession(api, 'certificate', tenantID, state => states.push(state), store)
  }

  beforeEach(() => {
    vi.useFakeTimers()
    api = {
      me: vi.fn().mockResolvedValue(storedUser), exchange: vi.fn(), rotate: vi.fn(),
      logout: vi.fn().mockResolvedValue(undefined),
    }
    states = []
    store = {
      load: vi.fn<() => Promise<StoredSession | null>>(async () => null),
      save: vi.fn<(value: StoredSession) => Promise<void>>(async () => {}),
      clear: vi.fn<() => Promise<void>>(async () => {}),
    }
  })
  afterEach(() => vi.useRealTimers())

  it('mirrors a successfully exchanged session into Credential Manager and clears it on sign-out', async () => {
    const session = makeSession()
    await session.connect(async () => tokens(), true)
    expect(store.save).toHaveBeenCalledWith({ tenant_id: tenantID, user_id: userID, refresh_token: 'r1' })
    await session.signOut()
    expect(store.clear).toHaveBeenCalled()
    session.dispose()
  })

  it('persists the rotated refresh credential after renewal', async () => {
    const session = makeSession()
    await session.connect(async () => tokens(), true)
    vi.mocked(store.save).mockClear()
    vi.mocked(api.rotate).mockImplementation(async () => ({ ...tokens(), accessToken: 'a2', refreshToken: 'r2' }))
    await vi.advanceTimersByTimeAsync(840_000)
    expect(store.save).toHaveBeenCalledWith({ tenant_id: tenantID, user_id: userID, refresh_token: 'r2' })
    session.dispose()
  })

  it('restores a stored session by rotating exactly once and re-persisting the replacement', async () => {
    vi.mocked(store.load).mockResolvedValueOnce(stored)
    vi.mocked(api.rotate).mockResolvedValue({ ...tokens(), accessToken: 'a2', refreshToken: 'r2' })
    const session = makeSession()
    await session.restore()
    expect(api.rotate).toHaveBeenCalledExactlyOnceWith(stored.refresh_token, 'certificate')
    expect(api.me).toHaveBeenCalledWith('a2', 'certificate')
    expect(session.token).toBe('a2')
    expect(store.save).toHaveBeenCalledWith({ tenant_id: tenantID, user_id: userID, refresh_token: 'r2' })
    expect(states.at(-1)?.state).toBe('connected')
    session.dispose()
  })

  it('never restores an administrator session from the credential store', async () => {
    vi.mocked(store.load).mockResolvedValueOnce(stored)
    vi.mocked(api.rotate).mockResolvedValue(tokens())
    vi.mocked(api.me).mockResolvedValue({ ...storedUser, role: 'admin' })
    const session = makeSession()
    await session.restore()
    expect(session.token).toBe('')
    expect(store.clear).toHaveBeenCalled()
    expect(api.logout).toHaveBeenCalledWith('a1', 'r1')
    expect(states.at(-1)).toMatchObject({ state: 'disconnected', message: expect.stringContaining('MFA') })
    session.dispose()
  })

  it('clears a stored credential when the control plane rejects it, and keeps it on an outage', async () => {
    vi.mocked(store.load).mockResolvedValueOnce(stored)
    vi.mocked(api.rotate).mockRejectedValueOnce(new SessionError('invalid', true))
    const session = makeSession()
    await session.restore()
    expect(store.clear).toHaveBeenCalled()
    expect(states.at(-1)?.state).toBe('disconnected')
    session.dispose()

    vi.mocked(store.clear).mockClear()
    vi.mocked(api.rotate).mockRejectedValueOnce(new SessionError('offline', false))
    const offline = makeSession()
    await offline.restore()
    expect(store.clear).not.toHaveBeenCalled()
    expect(states.at(-1)?.state).toBe('disconnected')
    offline.dispose()
  })

  it('drops a foreign-tenant credential before attempting rotation', async () => {
    vi.mocked(store.load).mockResolvedValueOnce({ ...stored, tenant_id: 'd1789b60-3f7b-4a1c-9e6d-8a4c2f5b1d0e' })
    const session = makeSession()
    await session.restore()
    expect(api.rotate).not.toHaveBeenCalled()
    expect(store.clear).toHaveBeenCalled()
    session.dispose()
  })

  it('does not rotate when no credential is stored', async () => {
    const session = makeSession()
    await session.restore()
    expect(api.rotate).not.toHaveBeenCalled()
    expect(states.at(-1)?.state).toBe('disconnected')
    session.dispose()
  })

  it('does not persist or rotate a development token path that has no refresh credential', async () => {
    const session = makeSession()
    await session.connect(async () => ({ accessToken: 'dev-access' }), false)
    expect(session.token).toBe('dev-access')
    expect(store.save).not.toHaveBeenCalled()
    session.dispose()
  })
})
