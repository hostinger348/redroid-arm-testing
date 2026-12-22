import { useState } from 'react'
import type { FormEvent } from 'react'
import { ActivationError, clientProduct } from '../activation'
import type { ActivationResult } from '../activation'
import { formatTimestamp } from '../format'

type ActivationProps = {
  clientVersion: string
  initialMessage?: string
  activate: (key: string) => Promise<ActivationResult>
  onContinue: () => void
  machineKey?: string | null
}

export function Activation({ clientVersion, initialMessage, activate, onContinue, machineKey }: ActivationProps) {
  const [pending, setPending] = useState(false)
  const [activated, setActivated] = useState<ActivationResult | null>(null)
  const [error, setError] = useState<string | null>(initialMessage ?? null)
  const [copied, setCopied] = useState(false)

  async function copyMachineKey() {
    if (!machineKey) return
    try {
      await navigator.clipboard.writeText(machineKey)
      setCopied(true)
    } catch {
      const input = document.getElementById('machine-key') as HTMLInputElement | null
      input?.focus()
      input?.select()
    }
    window.setTimeout(() => setCopied(false), 2000)
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = event.currentTarget
    const key = String(new FormData(form).get('key') ?? '').trim()
    if (!key || pending) return
    setPending(true)
    setError(null)
    try {
      const result = await activate(key)
      form.reset()
      setActivated(result)
    } catch (cause) {
      setError(cause instanceof ActivationError ? cause.message : 'Activation could not be completed. Try again.')
    } finally {
      setPending(false)
    }
  }

  if (activated) {
    const { license } = activated
    return (
      <section className="panel">
        <p className="eyebrow">Control plane / Activation</p>
        <h1>Machine activated</h1>
        <p className="success" role="status">
          The control plane issued a signed activation certificate for this machine.
        </p>
        <dl>
          <dt>License</dt><dd className="mono">{license.id}</dd>
          <dt>Product</dt><dd>{license.product}</dd>
          <dt>Environment</dt><dd>{license.environment}</dd>
          <dt>Status</dt><dd>{license.status}</dd>
          <dt>Valid until</dt><dd>{formatTimestamp(license.expiresAt)}</dd>
          <dt>Machine</dt><dd className="mono">{license.machineID ?? 'Bound by the control plane'}</dd>
          <dt>Replacement</dt>
          <dd>{license.machineTransferred ? 'The one permitted transfer has been used.' : 'Available with owner approval.'}</dd>
        </dl>
        <div className="form-row">
          <button onClick={onContinue}>Continue to sign in</button>
        </div>
        <p className="muted">
          The certificate and machine identity are stored with Windows DPAPI. The next launch
          revalidates this entitlement online before the workspace opens.
        </p>
      </section>
    )
  }

  return (
    <section className="panel">
      <p className="eyebrow">Control plane / Activation</p>
      <h1>Activate this machine</h1>
      <p className="muted">
        Enter the client activation key supplied by the license owner. Activation binds this
        machine identity to the license. Only the owner can approve a replacement machine.
      </p>
      <form onSubmit={submit} autoComplete="off">
        <label htmlFor="activation-key">Client activation key</label>
        <div className="form-row">
          <input
            id="activation-key"
            name="key"
            type="password"
            required
            autoFocus
            maxLength={64}
            spellCheck={false}
            disabled={pending}
            aria-describedby="activation-help"
          />
          <button disabled={pending}>{pending ? 'Activating…' : 'Activate this machine'}</button>
        </div>
        <p className="muted" id="activation-help">
          Product: {clientProduct}. Client release: {clientVersion}. The key is sent only to the
          local control plane and is never stored by the desktop application.
        </p>
      </form>
      {error && <p className="error" role="alert">{error}</p>}
      <div className="machine-identity">
        <p className="eyebrow">Machine identity</p>
        <label htmlFor="machine-key">Machine public key</label>
        <div className="form-row">
          <input
            id="machine-key"
            readOnly
            value={machineKey ?? ''}
            placeholder={machineKey === null ? 'Loading machine identity…' : 'Unavailable'}
            aria-describedby="machine-key-help"
          />
          {machineKey && (
            <button className="secondary" type="button" onClick={() => void copyMachineKey()}>
              {copied ? 'Copied' : 'Copy'}
            </button>
          )}
        </div>
        <p className="muted" id="machine-key-help">
          Send this public key to the license owner to issue your client activation key for this machine.
          The private key never leaves this device.
        </p>
      </div>
      <p className="muted">
        The client targets the control plane endpoint configured on the sign-in screen
        (default http://127.0.0.1:8080 for a self-hosted control plane). An unreachable
        control plane is reported separately from an invalid key.
      </p>
    </section>
  )
}
