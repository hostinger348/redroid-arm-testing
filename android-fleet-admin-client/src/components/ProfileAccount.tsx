import { controlPlaneOrigin } from '../endpoint'
import { useEffect, useState } from 'react'
import { fetch as nativeFetch } from '@tauri-apps/plugin-http'

type Binding = { account_id: string; account_label: string; bound_at: string }
type Props = { id: string; token: string; certificate: string; canWrite: boolean }

export function ProfileAccount({ id, token, certificate, canWrite }: Props) {
  const [binding, setBinding] = useState<Binding | null>(null)
  const [account, setAccount] = useState('')
  const [label, setLabel] = useState('')
  const [shared, setShared] = useState(false)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  async function call(method = 'GET', body?: unknown) {
    const response = await nativeFetch(`${controlPlaneOrigin()}/v1/devices/${encodeURIComponent(id)}/account`, {
      method, headers: { Authorization: `Bearer ${token}`, 'X-ZeloDroid-Activation': certificate, ...(body === undefined ? {} : { 'Content-Type': 'application/json' }) },
      body: body === undefined ? undefined : JSON.stringify(body), cache: 'no-store', maxRedirections: 0, signal: AbortSignal.timeout(8000),
    })
    const value = await response.json()
    if (!response.ok) throw new Error(value?.error?.message ?? 'Account request failed.')
    return value as { binding?: Binding }
  }
  useEffect(() => {
    let cancelled = false
    void call().then(value => { if (!cancelled) setBinding(value.binding ?? null) }).catch(cause => { if (!cancelled) setError(String(cause.message ?? cause)) })
    return () => { cancelled = true }
  }, [id, token, certificate])
  async function mutate(method: 'POST' | 'DELETE') {
    setBusy(true); setError('')
    try {
      await call(method, method === 'POST' ? { account_id: account, account_label: label, confirm_shared: shared } : undefined)
      setBinding((await call()).binding ?? null)
    } catch (cause) { setError(String((cause as Error).message ?? cause)) }
    finally { setBusy(false) }
  }
  return <section>
    <h2>Account binding</h2>
    {error && <p className="error" role="alert">{error}</p>}
    {binding ? <div className="form-row toolbar"><span>{binding.account_label} ({binding.account_id})</span>{canWrite && <button className="secondary" disabled={busy} onClick={() => void mutate('DELETE')}>Unbind</button>}</div>
      : <><p className="muted">No account bound.</p>{canWrite && <div className="form-row toolbar">
        <input aria-label="Account ID" placeholder="Account ID" value={account} onChange={event => setAccount(event.target.value)} />
        <input aria-label="Account label" placeholder="Label" value={label} onChange={event => setLabel(event.target.value)} />
        <label className="inline"><input type="checkbox" checked={shared} onChange={event => setShared(event.target.checked)}/> Confirm shared binding</label>
        <button disabled={busy || !account.trim()} onClick={() => void mutate('POST')}>Bind account</button>
      </div>}</>}
  </section>
}
