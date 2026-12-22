import { SessionError } from './controlPlane'
import type { SessionAPI, SessionTokens, UserSession } from './controlPlane'
import type { SessionStore } from './sessionStore'

export type SessionState =
  | { state: 'disconnected'; message?: string }
  | { state: 'checking' }
  | { state: 'connected'; user: UserSession; warning?: string }
  | { state: 'unavailable'; message: string }

type Credentials = { accessToken: string; refreshToken?: string; expiresAt?: number }

const uuidPattern = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/

// One window's in-memory human session. Access and refresh credentials never
// reach persistent browser storage; the refresh credential is mirrored into the
// Windows Credential Manager through the injected store so a relaunch can
// restore the session without re-entering Firebase credentials.
export class HumanSession {
  private credentials: Credentials | null = null
  private state: SessionState = { state: 'disconnected' }
  private generation = 0
  private disposed = false
  private operatorOnly = false
  private pending: Promise<void> | null = null
  private timer: ReturnType<typeof setTimeout> | null = null

  constructor(
    private readonly api: SessionAPI,
    private readonly certificate: string,
    private readonly tenantID: string,
    private readonly onChange: (state: SessionState) => void,
    private readonly store?: SessionStore,
  ) {}

  get token(): string { return this.credentials?.accessToken ?? '' }

  private emit(state: SessionState) {
    this.state = state
    if (!this.disposed) this.onChange(state)
  }

  private clearTimer() {
    if (this.timer !== null) clearTimeout(this.timer)
    this.timer = null
  }

  private revoke(value: Credentials | null): Promise<void> {
    if (!value) return Promise.resolve()
    return value.refreshToken === undefined
      ? this.api.logout(value.accessToken)
      : this.api.logout(value.accessToken, value.refreshToken)
  }

  private persist(user: UserSession, refreshToken: string) {
    if (!this.store) return
    void this.store.save({
      tenant_id: user.tenantID,
      user_id: user.userID,
      refresh_token: refreshToken,
    }).catch(() => {})
  }

  private schedule() {
    this.clearTimer()
    if (!this.credentials?.refreshToken || this.credentials.expiresAt === undefined) return
    const remaining = this.credentials.expiresAt - Date.now()
    const delay = remaining > 120_000 ? remaining - 60_000 : Math.max(0, remaining / 2)
    this.timer = setTimeout(() => { void this.revalidate() }, Math.min(delay, 2_147_483_647))
  }

  private validateUser(user: UserSession) {
    if (user.tenantID !== this.tenantID) {
      throw new SessionError('This session belongs to a different tenant than the activated client.', true)
    }
    if (this.operatorOnly && user.role === 'admin') {
      throw new SessionError('Administrator sign-in requires MFA. Desktop administrator MFA is not available yet.', true)
    }
    if (this.state.state === 'connected' && user.userID !== this.state.user.userID) {
      throw new SessionError('Session renewal returned a different user. Sign in again.', true)
    }
  }

  async connect(load: () => Promise<SessionTokens | { accessToken: string }>, operatorOnly: boolean) {
    if (this.disposed) return
    const generation = ++this.generation
    this.pending = null
    this.clearTimer()
    const previous = this.credentials
    this.credentials = null
    void this.revoke(previous).catch(() => {})
    this.operatorOnly = operatorOnly
    this.emit({ state: 'checking' })
    let candidate: Credentials | null = null
    try {
      candidate = await load()
      if (this.disposed || generation !== this.generation) {
        await this.revoke(candidate).catch(() => {})
        return
      }
      this.credentials = candidate
      const user = await this.api.me(candidate.accessToken, this.certificate)
      if (this.disposed || generation !== this.generation) return
      this.validateUser(user)
      this.emit({ state: 'connected', user })
      this.schedule()
      if ('refreshToken' in candidate && candidate.refreshToken && candidate.expiresAt !== undefined) {
        this.persist(user, candidate.refreshToken)
      }
    } catch (error) {
      if (this.disposed || generation !== this.generation) return
      const message = error instanceof SessionError ? error.message : 'Could not establish the local session.'
      if (!(error instanceof SessionError) || error.rejected || !candidate) {
        this.credentials = null
        void this.revoke(candidate).catch(() => {})
        void this.store?.clear().catch(() => {})
        this.emit({ state: 'disconnected', message })
      } else {
        this.emit({ state: 'unavailable', message })
      }
    }
  }

  // Restores the stored refresh credential, rotating it exactly once. Restore
  // is single-flight at module scope so a development StrictMode remount cannot
  // consume the same single-use token twice and revoke the family.
  async restore(): Promise<void> {
    if (this.disposed || !this.store || this.credentials) return
    const generation = ++this.generation
    this.pending = null
    this.emit({ state: 'checking' })
    const result = await restoreStoredSession(this.store, this.api, this.certificate, this.tenantID)
    if (this.disposed || generation !== this.generation) return
    if (!result) {
      this.emit({ state: 'disconnected' })
      return
    }
    this.operatorOnly = false
    if (result.user.role === 'admin') {
      this.credentials = null
      void this.revoke(result.credentials).catch(() => {})
      void this.store.clear().catch(() => {})
      this.emit({ state: 'disconnected', message: 'Administrator sign-in requires MFA. Desktop administrator MFA is not available yet.' })
      return
    }
    this.credentials = result.credentials
    this.emit({ state: 'connected', user: result.user })
    this.schedule()
  }

  async revalidate(): Promise<void> {
    if (this.disposed || !this.credentials) return
    if (this.pending) return this.pending
    const generation = this.generation
    const task = this.check(generation)
    this.pending = task
    try {
      await task
    } finally {
      if (this.pending === task) this.pending = null
    }
  }

  private async check(generation: number) {
    let candidate = this.credentials!
    let rotated = false
    try {
      if (candidate.refreshToken && candidate.expiresAt !== undefined &&
        candidate.expiresAt - Date.now() <= 60_000) {
        // Never automatically retry a consumed refresh credential.
        rotated = true
        const replacement = await this.api.rotate(candidate.refreshToken, this.certificate)
        if (this.disposed || generation !== this.generation) {
          await this.revoke(replacement).catch(() => {})
          return
        }
        const previous = candidate
        candidate = replacement
        this.credentials = replacement
        // Retire only the superseded access token, not its refresh family.
        void this.api.logout(previous.accessToken).catch(() => {})
      }
      const user = await this.api.me(candidate.accessToken, this.certificate)
      if (this.disposed || generation !== this.generation) return
      this.validateUser(user)
      this.emit({ state: 'connected', user })
      this.schedule()
      if (rotated && candidate.refreshToken && candidate.expiresAt !== undefined) {
        this.persist(user, candidate.refreshToken)
      }
    } catch (error) {
      if (this.disposed || generation !== this.generation) return
      const rejected = rotated || !(error instanceof SessionError) || error.rejected
      const message = error instanceof SessionError ? error.message : 'Could not revalidate the local session.'
      if (rejected) {
        this.clearTimer()
        this.credentials = null
        void this.revoke(candidate).catch(() => {})
        void this.store?.clear().catch(() => {})
        this.emit({ state: 'disconnected', message })
      } else {
        this.emit(this.state.state === 'connected'
          ? { ...this.state, warning: 'The session could not be revalidated. The control plane may be unavailable.' }
          : { state: 'unavailable', message })
      }
    }
  }

  async signOut() {
    ++this.generation
    this.clearTimer()
    const previous = this.credentials
    this.credentials = null
    this.emit({ state: 'disconnected' })
    const generation = this.generation
    void this.store?.clear().catch(() => {})
    try {
      await this.revoke(previous)
    } catch {
      if (generation === this.generation) {
        this.emit({ state: 'disconnected', message: 'Signed out locally. Server-side session and refresh-family revocation could not be confirmed.' })
      }
    }
  }

  // Teardown is deliberately non-destructive: closing the window must not log
  // the user out or clear the persisted session. Explicit sign-out and server
  // rejection are the revocation paths.
  dispose() {
    this.disposed = true
    this.clearTimer()
  }
}

type Restored = { credentials: SessionTokens; user: UserSession }

let inflightRestore: Promise<Restored | null> | null = null

async function restoreStoredSession(
  store: SessionStore,
  api: SessionAPI,
  certificate: string,
  tenantID: string,
): Promise<Restored | null> {
  if (inflightRestore) return inflightRestore
  inflightRestore = doRestore(store, api, certificate, tenantID).finally(() => {
    inflightRestore = null
  })
  return inflightRestore
}

async function doRestore(
  store: SessionStore,
  api: SessionAPI,
  certificate: string,
  tenantID: string,
): Promise<Restored | null> {
  let stored
  try {
    stored = await store.load()
  } catch {
    return null
  }
  if (!stored) return null
  if (stored.tenant_id !== tenantID || !uuidPattern.test(stored.user_id)) {
    void store.clear().catch(() => {})
    return null
  }
  try {
    const credentials = await api.rotate(stored.refresh_token, certificate)
    const user = await api.me(credentials.accessToken, certificate)
    if (user.tenantID !== tenantID || user.userID !== stored.user_id) {
      void store.clear().catch(() => {})
      return null
    }
    void store.save({
      tenant_id: user.tenantID,
      user_id: user.userID,
      refresh_token: credentials.refreshToken,
    }).catch(() => {})
    return { credentials, user }
  } catch (error) {
    const rejected = error instanceof SessionError && error.rejected
    if (rejected) void store.clear().catch(() => {})
    return null
  }
}