import { controlPlaneOrigin } from '../endpoint'
import { useCallback, useEffect, useState } from 'react'
import { fetch as nativeFetch } from '@tauri-apps/plugin-http'
import type { DeviceState } from '../devices'
import { formatTimestamp } from '../format'

type Snapshot = { id: string; state: string; created_at: string; expires_at?: string; size_bytes: number }
type Props = { id: string; token: string; certificate: string; state: DeviceState; canWrite: boolean }

export function ProfileSnapshots({ id, token, certificate, state, canWrite }: Props) {
  const [open, setOpen] = useState(false)
  const [items, setItems] = useState<Snapshot[]>([])
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const request = useCallback(async (suffix = '', method = 'GET') => {
    const response = await nativeFetch(`${controlPlaneOrigin()}/v1/devices/${encodeURIComponent(id)}/snapshots${suffix}`, {
      method, headers: { Authorization: `Bearer ${token}`, 'X-ZeloDroid-Activation': certificate },
      maxRedirections: 0, connectTimeout: 5000, cache: 'no-store', signal: AbortSignal.timeout(30_000),
    })
    if (!response.ok) {
      const payload = await response.json()
      throw new Error(payload?.error?.message ?? `Snapshot request failed (${response.status}).`)
    }
    return response.json()
  }, [id, token, certificate])
  const refresh = useCallback(async () => {
    const result = await request() as { backups: Snapshot[] }
    setItems(result.backups.filter(snapshot => snapshot.state !== 'deleted'))
  }, [request])
  useEffect(() => {
    if (!open) return
    const load = () => void refresh().catch(cause => setError(String(cause.message ?? cause)))
    load()
    const timer = window.setInterval(load, 3000)
    return () => clearInterval(timer)
  }, [open, refresh])
  async function action(suffix: string, method: string) {
    setBusy(true); setError('')
    try { await request(suffix, method); await refresh() }
    catch (cause) { setError(String((cause as Error).message ?? cause)) }
    finally { setBusy(false) }
  }
  return <section className="panel">
    <button className="secondary" onClick={() => setOpen(!open)}>{open ? 'Hide snapshots' : 'Snapshots'}</button>
    {open && <>
      {error && <p role="alert" className="error">{error}</p>}
      {canWrite && <button disabled={busy || state !== 'running'} onClick={() => void action('', 'POST')}>Create snapshot</button>}
      <div className="table-wrap"><table><thead><tr><th>Created</th><th>State</th><th>Size</th><th>Expires</th><th>Actions</th></tr></thead><tbody>
        {items.map(snapshot => <tr key={snapshot.id}><td>{formatTimestamp(snapshot.created_at)}</td><td>{snapshot.state}</td><td>{Math.round(snapshot.size_bytes / 1024 / 1024)} MB</td><td>{snapshot.expires_at ? formatTimestamp(snapshot.expires_at) : '—'}</td><td>
          {canWrite && <button className="secondary" disabled={busy || state !== 'stopped' || snapshot.state !== 'completed'} onClick={() => { if (window.confirm('Restore this snapshot and replace the stopped profile state?')) void action(`/${snapshot.id}/restore`, 'POST') }}>Restore</button>}
          {canWrite && <button className="secondary" disabled={busy || !['completed', 'failed'].includes(snapshot.state)} onClick={() => { if (window.confirm('Delete this snapshot and its stored copies?')) void action(`/${snapshot.id}`, 'DELETE') }}>Delete</button>}
        </td></tr>)}
      </tbody></table></div>
      {!items.length && <p className="muted">No snapshots available.</p>}
    </>}
  </section>
}
