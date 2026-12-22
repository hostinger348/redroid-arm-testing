import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { HashRouter, Navigate, NavLink, Route, Routes } from 'react-router-dom'
import { ActivationError, activationAPI, adminProduct, verificationDisposition } from './activation'
import type { ActivationAPI, ActivationResult, License, MachineIdentity, StoredActivation } from './activation'
import { nativeActivationStore, nativeAdminActivationStore, nativeMachineIdentity } from './activationStore'
import type { ActivationStore } from './activationStore'
import { nativeSessionStore } from './sessionStore'
import type { SessionStore } from './sessionStore'
import { controlPlane } from './controlPlane'
import type { SessionAPI, UserSession } from './controlPlane'
import { firebaseAuth } from './firebaseAuth'
import type { FirebaseAuth } from './firebaseAuth'
import { HumanSession } from './humanSession'
import type { SessionState } from './humanSession'
import { devicesAPI } from './devices'
import type { DevicesAPI } from './devices'
import { formatTimestamp } from './format'
import { Activation } from './pages/Activation'
import { Administration } from './pages/Administration'
import { Device } from './pages/Device'
import { Apps } from './pages/Apps'
import { Workflows } from './pages/Workflows'
import { Devices } from './pages/Devices'
import { SignIn } from './pages/SignIn'
import { clientVersion } from './version'

type Gate =
  | { state: 'checking' }
  | { state: 'required'; message?: string }
  | { state: 'available'; license: License }
  | { state: 'blocked'; message: string }
  | { state: 'unavailable'; message: string }

export type AppServices = {
  api: SessionAPI
  firebase: FirebaseAuth
  activation: ActivationAPI
  identity: MachineIdentity
  store: ActivationStore
  sessionStore: SessionStore
  devices: DevicesAPI
  adminStore: ActivationStore
  adminActivation: ActivationAPI
}

const defaults: Omit<AppServices, 'devices'> = {
  api: controlPlane(),
  firebase: firebaseAuth(),
  activation: activationAPI(),
  identity: nativeMachineIdentity(),
  store: nativeActivationStore(),
  sessionStore: nativeSessionStore(),
  adminStore: nativeAdminActivationStore(),
  adminActivation: activationAPI(undefined, adminProduct),
}

function Header({ children }: { children?: ReactNode }) {
  return (
    <header>
      <div><span className="brand">ZeloDroid</span><span className="tag">Desktop development</span></div>
      {children}
    </header>
  )
}

function SessionDetails({ user }: { user: UserSession }) {
  return (
    <dl>
      <dt>Operator</dt><dd>{user.displayName || user.email || user.userID}</dd>
      <dt>Tenant</dt><dd className="mono">{user.tenantID}</dd>
      <dt>Role</dt><dd>{user.role}</dd>
      <dt>Effective scopes</dt><dd>{user.scopes.join(', ') || 'None'}</dd>
    </dl>
  )
}

function LicenseDetails({ license }: { license: License }) {
  return (
    <dl>
      <dt>Client license</dt><dd className="mono">{license.id}</dd>
      <dt>License status</dt><dd>{license.status} · valid until {formatTimestamp(license.expiresAt)}</dd>
      <dt>Machine</dt><dd className="mono">{license.machineID ?? 'Bound by the control plane'}</dd>
    </dl>
  )
}

function GateProblem({ title, message, busy, retry, reset }: {
  title: string
  message: string
  busy: boolean
  retry: () => void
  reset: () => void
}) {
  return (
    <section className="panel">
      <p className="eyebrow">Control plane / Activation</p>
      <h1>{title}</h1>
      <p className="error" role="alert">{message}</p>
      <div className="form-row">
        <button onClick={retry} disabled={busy}>{busy ? 'Checking…' : 'Retry activation check'}</button>
        <button className="secondary" onClick={reset}>Use another activation key</button>
      </div>
      <p className="muted">
        The workspace stays locked until the local control plane confirms the current entitlement.
      </p>
    </section>
  )
}

function SessionShell({ api, firebase, license, devices, certificate, store, identity, adminStore, adminActivation, onRegisterRevoke }: { api: SessionAPI; firebase: FirebaseAuth; license: License; devices: DevicesAPI; certificate: string; store: SessionStore; identity: MachineIdentity; adminStore: ActivationStore; adminActivation: ActivationAPI; onRegisterRevoke: (fn: (() => void) | null) => void }) {
  const [access, setAccess] = useState<SessionState>({ state: 'disconnected' })
  const [refreshing, setRefreshing] = useState(false)
  const session = useRef<HumanSession | null>(null)

  function connect(value: string) {
    // Existing token-paste entry is exposed only in development builds.
    if (import.meta.env.DEV && value) void session.current?.connect(async () => ({ accessToken: value }), false)
  }

  function signIn(email: string, password: string, mfaCode?: string) {
    void session.current?.connect(async () => {
      const idToken = await firebase.signIn(email, password)
      return api.exchange(idToken, license.tenantID, certificate, mfaCode)
    }, true)
  }

  const refresh = useCallback(async (interactive = false) => {
    if (interactive) setRefreshing(true)
    try {
      await session.current?.revalidate()
    } finally {
      if (interactive) setRefreshing(false)
    }
  }, [])

  async function signOut() {
    setRefreshing(false)
    await session.current?.signOut()
  }

  useEffect(() => {
    if (access.state !== 'connected') return
    const timer = window.setInterval(() => { void refresh() }, 60_000)
    return () => window.clearInterval(timer)
  }, [access.state, refresh])

  useEffect(() => {
    const current = new HumanSession(api, certificate, license.tenantID, setAccess, store)
    session.current = current
    setAccess({ state: 'disconnected' })
    setRefreshing(false)
    onRegisterRevoke(() => { void current.signOut() })
    // Restore the stored session once per mount. Restore is single-flight at
    // module scope, so a development StrictMode remount cannot consume the
    // same single-use refresh token twice.
    void current.restore()
    return () => {
      current.dispose()
      onRegisterRevoke(null)
      if (session.current === current) session.current = null
    }
  }, [api, certificate, license.tenantID, store, onRegisterRevoke])

  return (
    <>
      <Header>
        {access.state === 'connected' && (
          <nav aria-label="Desktop navigation">
            <NavLink to="/workspace">Workspace</NavLink>
            {access.user.scopes.includes('device:read') && <NavLink to="/devices">Devices</NavLink>}
            {access.user.scopes.includes('device:read') && <NavLink to="/apps">Apps</NavLink>}
            {access.user.scopes.includes('session:read') && <NavLink to="/workflows">Workflows</NavLink>}
            {access.user.role === 'admin' && <NavLink to="/administration">Administration</NavLink>}
          </nav>
        )}
      </Header>
      <main>
        {access.state === 'connected' ? (
          <Routes>
            <Route path="/workspace" element={
              <section className="panel">
                <p className="eyebrow">Control plane / Workspace</p>
                <h1>Operator session</h1>
                <SessionDetails user={access.user} />
                <LicenseDetails license={license} />
                {access.warning && <p className="error" role="status">{access.warning}</p>}
                <div className="form-row">
                  <button onClick={() => void refresh(true)} disabled={refreshing}>
                    {refreshing ? 'Revalidating…' : 'Revalidate session'}
                  </button>
                  <button className="secondary" onClick={() => void signOut()}>Sign out</button>
                </div>
              </section>
            } />
            <Route path="/devices" element={access.user.scopes.includes('device:read') ?
              <Devices
                token={session.current?.token ?? ''}
                devices={devices}
                canWrite={access.user.scopes.includes('device:write')}
                certificate={certificate}
              />
            : <Navigate to="/workspace" replace />} />
            <Route path="/devices/:id" element={access.user.scopes.includes('device:read') ?
              <Device
                token={session.current?.token ?? ''}
                devices={devices}
                canWrite={access.user.scopes.includes('device:write')}
                certificate={certificate}
              />
            : <Navigate to="/workspace" replace />} />
            <Route path="/apps" element={access.user.scopes.includes('device:read') ?
              <Apps token={session.current?.token ?? ''} certificate={certificate} devices={devices} canWrite={access.user.scopes.includes('device:write')} />
            : <Navigate to="/workspace" replace />} />
            <Route path="/workflows" element={access.user.scopes.includes('session:read') ?
              <Workflows token={session.current?.token ?? ''} certificate={certificate} devices={devices} canRun={access.user.scopes.includes('session:run')} />
            : <Navigate to="/workspace" replace />} />
            <Route path="/administration" element={access.user.role === 'admin' ? (
              <Administration token={session.current?.token ?? ''} identity={identity} adminStore={adminStore} adminActivation={adminActivation} />
            ) : <Navigate to="/workspace" replace />} />
            <Route path="*" element={<Navigate to="/workspace" replace />} />
          </Routes>
        ) : access.state === 'unavailable' ? (
          <section className="panel">
            <p className="eyebrow">Control plane / Sign in</p>
            <h1>Session not validated</h1>
            <p className="error" role="alert">{access.message}</p>
            <div className="form-row">
              <button onClick={() => void refresh(true)} disabled={refreshing}>
                {refreshing ? 'Revalidating…' : 'Retry validation'}
              </button>
              <button className="secondary" onClick={() => void signOut()}>Clear session</button>
            </div>
          </section>
        ) : (
          <SignIn
            connect={value => void connect(value)}
            signIn={signIn}
            configured={firebase.configured}
            checking={access.state === 'checking'}
            message={access.state === 'disconnected' ? access.message : undefined}
          />
        )}
      </main>
    </>
  )
}

export default function App({ services }: { services?: Partial<AppServices> } = {}) {
  const api = services?.api ?? defaults.api
  const firebase = services?.firebase ?? defaults.firebase
  const activation = services?.activation ?? defaults.activation
  const identity = services?.identity ?? defaults.identity
  const store = services?.store ?? defaults.store
  const sessionStore = services?.sessionStore ?? defaults.sessionStore
  const adminStore = services?.adminStore ?? defaults.adminStore
  const adminActivation = services?.adminActivation ?? defaults.adminActivation
  const activeCertificate = useRef('')
  const nativeDevices = useMemo(() => devicesAPI(undefined, () => activeCertificate.current), [])
  const devices = services?.devices ?? nativeDevices
  const [gate, setGate] = useState<Gate>({ state: 'checking' })
  const [retrying, setRetrying] = useState(false)
  const [machineKey, setMachineKey] = useState<string | null>(null)
  const pending = useRef<StoredActivation | null>(null)
  const started = useRef(false)
  const activationRequest = useRef(0)
  const revokeSession = useRef<(() => void) | null>(null)
  const activeLicenseKey = useRef<string | null>(null)

  const registerRevoke = useCallback((fn: (() => void) | null) => {
    revokeSession.current = fn
  }, [])

  const verificationInFlight = useRef(false)
  const checkActivation = useCallback(async (background = false) => {
    if (verificationInFlight.current) return
    verificationInFlight.current = true
    const id = ++activationRequest.current
    try {
      const update = (next: Gate) => {
        if (id === activationRequest.current) setGate(next)
      }
      // When a previously opened workspace loses its entitlement — or is bound
      // to a different license, customer or revision — the active human session
      // must be revoked and its stored credential cleared, not merely hidden.
      const lockWorkspace = (next: Gate) => {
        if (id !== activationRequest.current) return
        revokeSession.current?.()
        setGate(next)
      }
      if (!background) setGate({ state: 'checking' })
      let stored: StoredActivation | null
      try {
        stored = await store.load()
      } catch (error) {
        const failure = error instanceof ActivationError ? error : new ActivationError('secure_storage_unavailable')
        if (failure.code === 'secure_storage_unavailable') {
          update({ state: 'unavailable', message: failure.message })
          return
        }
        try {
          await store.clear()
        } catch (clearError) {
          const clearFailure = clearError instanceof ActivationError
            ? clearError
            : new ActivationError('secure_storage_unavailable')
          update({ state: 'unavailable', message: clearFailure.message })
          return
        }
        update({ state: 'required', message: failure.message })
        return
      }
      if (!stored) {
        update({ state: 'required' })
        return
      }
      try {
        const license = await activation.verify(stored, identity)
        if (id !== activationRequest.current) return
        activeCertificate.current = stored.certificate
        await store.save({ certificate: stored.certificate, license }).catch(() => {})
        const key = `${license.tenantID}:${license.id}:${license.revision}`
        if (activeLicenseKey.current && activeLicenseKey.current !== key) {
          revokeSession.current?.()
        }
        activeLicenseKey.current = key
        update({ state: 'available', license })
      } catch (error) {
        const failure = error instanceof ActivationError ? error : new ActivationError('invalid_response')
        if (verificationDisposition(failure.code) === 'blocked') {
          lockWorkspace({ state: 'blocked', message: failure.message })
          return
        }
        lockWorkspace({ state: 'unavailable', message: failure.message })
      }
    } finally {
      verificationInFlight.current = false
    }
  }, [activation, identity, store])

  useEffect(() => {
    if (started.current) return
    started.current = true
    void checkActivation()
  }, [checkActivation])

  useEffect(() => {
    if (gate.state !== 'available') return
    const timer = window.setInterval(() => { void checkActivation(true) }, 60_000)
    return () => window.clearInterval(timer)
  }, [gate.state, checkActivation])

  // Surface the machine public key on the activation screen so the owner can
  // issue a license bound to this exact machine identity.
  useEffect(() => {
    if (gate.state !== 'required') return
    let cancelled = false
    setMachineKey(null)
    identity.publicKey()
      .then(key => { if (!cancelled) setMachineKey(key) })
      .catch(() => { if (!cancelled) setMachineKey(null) })
    return () => { cancelled = true }
  }, [gate.state, identity])

  const activate = useCallback(async (key: string): Promise<ActivationResult> => {
    const result = await activation.activate(key, identity)
    const stored = { certificate: result.certificate, license: result.license }
    await store.save(stored)
    activeCertificate.current = stored.certificate
    pending.current = stored
    return result
  }, [activation, identity, store])

  const continueToSignIn = useCallback(() => {
    const stored = pending.current
    if (!stored) return
    pending.current = null
    setGate({ state: 'available', license: stored.license })
  }, [])

  const retry = useCallback(async () => {
    if (retrying) return
    setRetrying(true)
    try {
      await checkActivation()
    } finally {
      setRetrying(false)
    }
  }, [checkActivation, retrying])

  const startOver = useCallback(async () => {
    activationRequest.current += 1
    activeCertificate.current = ''
    try {
      await store.clear()
    } catch (error) {
      const failure = error instanceof ActivationError ? error : new ActivationError('secure_storage_unavailable')
      setGate({ state: 'unavailable', message: failure.message })
      return
    }
    pending.current = null
    setGate({ state: 'required' })
  }, [store])

  if (gate.state !== 'available') {
    return (
      <HashRouter>
        <Header />
        <main>
          {gate.state === 'checking' && (
            <section className="panel">
              <p className="eyebrow">Control plane / Activation</p>
              <h1>Checking this machine</h1>
              <p role="status">Revalidating the stored activation certificate with the local control plane…</p>
              <p className="muted">The workspace opens only after the current entitlement is confirmed.</p>
            </section>
          )}
          {gate.state === 'required' && (
            <Activation
              clientVersion={clientVersion}
              initialMessage={gate.message}
              activate={activate}
              onContinue={continueToSignIn}
              machineKey={machineKey}
            />
          )}
          {gate.state === 'blocked' && (
            <GateProblem
              title="Activation blocked"
              message={gate.message}
              busy={retrying}
              retry={() => void retry()}
              reset={() => void startOver()}
            />
          )}
          {gate.state === 'unavailable' && (
            <GateProblem
              title="Activation could not be checked"
              message={gate.message}
              busy={retrying}
              retry={() => void retry()}
              reset={() => void startOver()}
            />
          )}
        </main>
      </HashRouter>
    )
  }

  return (
    <HashRouter>
      <SessionShell
        key={`${gate.license.tenantID}:${gate.license.id}:${gate.license.revision}`}
        api={api}
        firebase={firebase}
        license={gate.license}
        devices={devices}
        certificate={activeCertificate.current}
        store={sessionStore}
        identity={identity}
        adminStore={adminStore}
        adminActivation={adminActivation}
        onRegisterRevoke={registerRevoke}
      />
    </HashRouter>
  )
}
