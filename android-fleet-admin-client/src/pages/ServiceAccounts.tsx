import { useCallback, useEffect, useMemo, useState } from 'react'
import { ServiceAccountError, serviceAccountsAPI, serviceScopes } from '../serviceAccounts'
import type { CreateServiceAccountInput, CreatedServiceAccount, ServiceAccount } from '../serviceAccounts'
import { formatTimestamp } from '../format'

function SecretNotice({ created, onDismiss }: { created: CreatedServiceAccount; onDismiss: () => void }) {
  return (
    <section className="panel" role="status">
      <p className="eyebrow">Control plane / Administration / Service accounts</p>
      <h1>One-time API key for “{created.serviceAccount.name}”</h1>
      <p className="error">Copy this key now. It is shown exactly once and cannot be retrieved again.</p>
      <p className="mono break-all">{created.key}</p>
      <dl>
        <dt>Key id</dt><dd className="mono">{created.keyMetadata.id}</dd>
        <dt>Expires</dt><dd>{formatTimestamp(created.keyMetadata.expiresAt)}</dd>
      </dl>
      <button className="secondary" onClick={onDismiss}>Done</button>
    </section>
  )
}

export function ServiceAccounts({ token, adminCertificate }: { token: string; adminCertificate: string }) {
  const api = useMemo(() => serviceAccountsAPI(undefined, () => adminCertificate), [adminCertificate])
  const [accounts, setAccounts] = useState<ServiceAccount[]>([])
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [name, setName] = useState('')
  const [description, setDescription] = useState('')
  const [rateLimit, setRateLimit] = useState('')
  const [scopes, setScopes] = useState<string[]>(['device:read'])
  const [secret, setSecret] = useState<CreatedServiceAccount | null>(null)

  const refresh = useCallback(async () => {
    try {
      setAccounts(await api.list(token))
      setError(null)
    } catch (cause) {
      setError(cause instanceof ServiceAccountError ? cause.message : 'Could not load service accounts.')
    }
  }, [api, token])

  useEffect(() => {
    void refresh()
  }, [refresh])

  function toggleScope(scope: string) {
    setScopes(current =>
      current.includes(scope) ? current.filter(item => item !== scope) : [...current, scope],
    )
  }

  async function create() {
    if (name.trim() === '' || scopes.length === 0) return
    setBusy(true)
    setError(null)
    try {
      const input: CreateServiceAccountInput = { name: name.trim(), scopes }
      if (description.trim() !== '') input.description = description.trim()
      if (rateLimit.trim() !== '') input.rateLimitPerMinute = Number(rateLimit)
      setSecret(await api.create(token, input))
      setName('')
      setDescription('')
      setRateLimit('')
      setScopes(['device:read'])
      await refresh()
    } catch (cause) {
      setError(cause instanceof ServiceAccountError ? cause.message : 'The service account could not be created.')
    } finally {
      setBusy(false)
    }
  }

  async function rotate(id: string) {
    setBusy(true)
    setError(null)
    try {
      setSecret(await api.rotate(token, id))
      await refresh()
    } catch (cause) {
      setError(cause instanceof ServiceAccountError ? cause.message : 'The key could not be rotated.')
    } finally {
      setBusy(false)
    }
  }

  async function revoke(account: ServiceAccount) {
    if (!window.confirm(`Revoke the service account “${account.name}”? Every key stops working immediately.`)) return
    setBusy(true)
    setError(null)
    try {
      await api.revoke(token, account.id)
      await refresh()
    } catch (cause) {
      setError(cause instanceof ServiceAccountError ? cause.message : 'The service account could not be revoked.')
    } finally {
      setBusy(false)
    }
  }

  if (secret) {
    return <SecretNotice created={secret} onDismiss={() => setSecret(null)} />
  }

  return (
    <>
      <h2>Service accounts</h2>
      {error && <p className="error" role="alert">{error}</p>}

      <div className="form-row">
        <input aria-label="Service account name" value={name} onChange={event => setName(event.target.value)} placeholder="Name" />
        <input aria-label="Description" value={description} onChange={event => setDescription(event.target.value)} placeholder="Description (optional)" />
        <input aria-label="Rate limit per minute" value={rateLimit} onChange={event => setRateLimit(event.target.value)} placeholder="Rate limit (optional)" inputMode="numeric" />
        <button disabled={busy || name.trim() === '' || scopes.length === 0} onClick={() => void create()}>
          {busy ? 'Creating…' : 'Create service account'}
        </button>
      </div>

      <fieldset>
        <legend>Scopes</legend>
        {serviceScopes.map(scope => (
          <label key={scope} className="inline">
            <input type="checkbox" checked={scopes.includes(scope)} onChange={() => toggleScope(scope)} />
            {scope}
          </label>
        ))}
      </fieldset>

      {accounts.length === 0 ? (
        <p className="muted">No service accounts yet.</p>
      ) : (
        <table>
          <thead>
            <tr><th>Name</th><th>Scopes</th><th>Status</th><th>Rate limit</th><th>Created</th><th /></tr>
          </thead>
          <tbody>
            {accounts.map(account => (
              <tr key={account.id}>
                <td>{account.name}</td>
                <td><span className="mono">{account.scopes.join(', ')}</span></td>
                <td>{account.status}</td>
                <td>{account.rateLimitPerMinute}</td>
                <td>{formatTimestamp(account.createdAt)}</td>
                <td>
                  <button className="secondary" disabled={busy} onClick={() => void rotate(account.id)}>Rotate</button>{' '}
                  <button className="secondary" disabled={busy} onClick={() => void revoke(account)}>Revoke</button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </>
  )
}