import { useCallback, useEffect, useRef, useState } from 'react'
import { ActivationError, adminProduct } from '../activation'
import type { ActivationAPI, ActivationResult, MachineIdentity, StoredActivation } from '../activation'
import type { ActivationStore } from '../activationStore'
import { formatTimestamp } from '../format'
import { ServiceAccounts } from './ServiceAccounts'
import { WorkerEnroll } from './WorkerEnroll'
import { Operations } from './Operations'
import { PolicyCenter } from './PolicyCenter'
import { ProviderConfiguration } from './Providers'

type AdminGate =
  | { state: 'checking' }
  | { state: 'setup'; machineKey: string | null; message?: string }
  | { state: 'active'; stored: StoredActivation }

export function Administration({ token, identity, adminStore, adminActivation }: {
  token: string
  identity: MachineIdentity
  adminStore: ActivationStore
  adminActivation: ActivationAPI
}) {
  const [gate, setGate] = useState<AdminGate>({ state: 'checking' })
  const [busy, setBusy] = useState(false)
  const [key, setKey] = useState('')
  const requestID = useRef(0)

  const check = useCallback(async () => {
    const id = ++requestID.current
    setGate({ state: 'checking' })
    let stored: StoredActivation | null
    try {
      stored = await adminStore.load()
    } catch {
      setGate({ state: 'setup', machineKey: null, message: 'The protected administrator state could not be read. Restart and retry.' })
      return
    }
    if (!stored) {
      setGate({ state: 'setup', machineKey: null })
      return
    }
    try {
      await adminActivation.verify(stored, identity)
      if (id === requestID.current) setGate({ state: 'active', stored })
    } catch (error) {
      const failure = error instanceof ActivationError ? error : new ActivationError('invalid_response')
      setGate({ state: 'setup', machineKey: null, message: failure.message })
    }
  }, [adminActivation, adminStore, identity])

  useEffect(() => {
    void check()
  }, [check])

  // Surface the shared machine public key so the owner can issue an admin key
  // bound to this exact machine.
  useEffect(() => {
    if (gate.state !== 'setup') return
    let cancelled = false
    identity.publicKey().then(value => {
      if (!cancelled && gate.state === 'setup') setGate({ state: 'setup', machineKey: value, message: gate.message })
    }).catch(() => {
      if (!cancelled && gate.state === 'setup') setGate({ state: 'setup', machineKey: null, message: gate.message })
    })
    return () => { cancelled = true }
  }, [gate.state, identity])

  const activate = async (value: string): Promise<ActivationResult> => {
    setBusy(true)
    try {
      const result = await adminActivation.activate(value, identity)
      await adminStore.save({ certificate: result.certificate, license: result.license })
      setGate({ state: 'active', stored: { certificate: result.certificate, license: result.license } })
      return result
    } finally {
      setBusy(false)
    }
  }

  if (gate.state === 'checking') {
    return (
      <section className="panel">
        <p className="eyebrow">Control plane / Administration</p>
        <h1>Tenant administration</h1>
        <p role="status">Checking the administrator entitlement…</p>
      </section>
    )
  }

  if (gate.state === 'setup') {
    return (
      <section className="panel">
        <p className="eyebrow">Control plane / Administration</p>
        <h1>Administrator setup</h1>
        <p className="muted">
          The administrator console requires a separate <code>{adminProduct}</code>{' '}
          activation, distinct from the operator client activation.
        </p>
        {gate.machineKey && (
          <p className="muted">Machine public key (for the license owner): <span className="mono">{gate.machineKey}</span></p>
        )}
        {gate.message && <p className="error" role="alert">{gate.message}</p>}
        <div className="form-row">
          <input
            aria-label="Administrator activation key"
            value={key}
            onChange={event => setKey(event.target.value)}
            placeholder="zelodroid-admin activation key"
          />
          <button disabled={busy || key.trim() === ''} onClick={() => void activate(key)}>
            {busy ? 'Activating…' : 'Activate administrator'}
          </button>
        </div>
        <button className="secondary" onClick={() => void check()}>Re-check entitlement</button>
      </section>
    )
  }

  const { license } = gate.stored
  return (
    <section className="panel panel-wide">
      <p className="eyebrow">Control plane / Administration</p>
      <h1>Tenant administration</h1>
      <dl>
        <dt>Admin license</dt><dd className="mono">{license.id}</dd>
        <dt>License status</dt><dd>{license.status} · valid until {formatTimestamp(license.expiresAt)}</dd>
        <dt>Machine</dt><dd className="mono">{license.machineID ?? 'Bound by the control plane'}</dd>
      </dl>
      <p className="muted">
        Administrator entitlement confirmed ({adminProduct}). Service accounts
        worker enrollment and fleet reliability are managed below; licenses, policies, usage and
        audit screens remain unimplemented. Backend enforcement (separate
        entitlement + TOTP MFA) is live and verified.
      </p>

      <ServiceAccounts token={token} adminCertificate={gate.stored.certificate} />
      <WorkerEnroll token={token} adminCertificate={gate.stored.certificate} />
      <Operations token={token} adminCertificate={gate.stored.certificate} />
      <PolicyCenter token={token} adminCertificate={gate.stored.certificate} />
      <ProviderConfiguration token={token} adminCertificate={gate.stored.certificate} />
    </section>
  )
}
