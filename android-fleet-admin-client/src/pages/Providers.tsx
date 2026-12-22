import { controlPlaneOrigin } from '../endpoint'
import { useCallback, useEffect, useState } from 'react'
import { fetch as nativeFetch } from '@tauri-apps/plugin-http'
import { formatTimestamp } from '../format'
import type { Device } from '../devices'

type Connection = { repository: string; workflow: string; ref: string; enabled: boolean }
type ProviderSession = { id: string; profile_id: string; status: string; run_id: number | null; repository: string; accepted_at: string | null; warning_at: string | null; expires_at: string | null; usage_minutes: number; checkpoint_id: string | null; last_error: string | null; cancel_requested: boolean }

async function request(path: string, token: string, activationHeader: string, certificate: string, body?: unknown) {
  const response = await nativeFetch(`${controlPlaneOrigin()}/v1/${path}`, {
    method: body === undefined ? 'GET' : 'POST',
    headers: { Authorization: `Bearer ${token}`, [activationHeader]: certificate,
      ...(body === undefined ? {} : { 'Content-Type': 'application/json', 'Idempotency-Key': crypto.randomUUID() }) },
    body: body === undefined ? undefined : JSON.stringify(body), maxRedirections: 0, connectTimeout: 5000,
    cache: 'no-store', signal: AbortSignal.timeout(15_000),
  })
  if (!response.ok) throw new Error((await response.json())?.error?.message ?? `Provider request failed (${response.status})`)
  return response.json()
}

export function ProviderConfiguration({ token, adminCertificate }: { token: string; adminCertificate: string }) {
  const [connection, setConnection] = useState<Connection | null>(null)
  const [configured, setConfigured] = useState(false)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const refresh = useCallback(async () => {
    try { const result = await request('providers/github', token, 'X-ZeloDroid-Admin-Activation', adminCertificate); setConnection(result.connection); setConfigured(result.backend_configured); setError('') }
    catch (cause) { setError(cause instanceof Error ? cause.message : String(cause)) }
  }, [token, adminCertificate])
  useEffect(() => { void refresh() }, [refresh])
  async function save(enabled: boolean) {
    if (!connection) return
    setBusy(true)
    try { await request('providers/github', token, 'X-ZeloDroid-Admin-Activation', adminCertificate, { ...connection, enabled }); await refresh() }
    catch (cause) { setError(cause instanceof Error ? cause.message : String(cause)) }
    finally { setBusy(false) }
  }
  return <section className="panel">
    <div className="form-row toolbar"><h2>GitHub Actions provider</h2><button className="secondary" onClick={() => void refresh()}>Refresh provider</button></div>
    {error && <p role="alert" className="error">{error}</p>}
    {connection && <>
      <p>Backend {configured ? 'configured' : 'configuration required'} · {connection.enabled ? 'Enabled' : 'Disabled'}</p>
      <dl><dt>Repository</dt><dd>{connection.repository || 'Awaiting backend configuration'}</dd><dt>Workflow</dt><dd>{connection.workflow}</dd><dt>Ref</dt><dd>{connection.ref}</dd></dl>
      <button disabled={busy || (!connection.enabled && !configured)} onClick={() => void save(!connection.enabled)}>{connection.enabled ? 'Disable provider' : 'Enable provider'}</button>
    </>}
  </section>
}

export function ProviderSessions({ token, certificate, devices, canWrite }: { token: string; certificate: string; devices: Device[]; canWrite: boolean }) {
  const [sessions, setSessions] = useState<ProviderSession[]>([])
  const [profile, setProfile] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [expanded, setExpanded] = useState(false)
  const refresh = useCallback(async () => {
    try { const result = await request('provider-sessions', token, 'X-ZeloDroid-Activation', certificate); setSessions(result.sessions); setError('') }
    catch (cause) { setError(cause instanceof Error ? cause.message : String(cause)) }
  }, [token, certificate])
  useEffect(() => {
    if (!expanded) return
    void refresh(); const timer = window.setInterval(() => void refresh(), 5000); return () => window.clearInterval(timer)
  }, [refresh, expanded])
  async function action(path: string, body: unknown) {
    setBusy(true)
    try { await request(path, token, 'X-ZeloDroid-Activation', certificate, body); await refresh() }
    catch (cause) { setError(cause instanceof Error ? cause.message : String(cause)) }
    finally { setBusy(false) }
  }
  const active = (session: ProviderSession) => !['completed', 'failed'].includes(session.status)
  const eligible = devices.filter(device => device.state === 'stopped' && !sessions.some(session => session.profile_id === device.id && active(session)))
  return <section className="panel">
    <div className="form-row toolbar"><h2>Temporary GitHub sessions</h2><button className="secondary" onClick={() => setExpanded(!expanded)}>{expanded ? 'Hide sessions' : 'Manage sessions'}</button></div>
    {expanded && <>
      <p className="muted">Temporary sessions have a backend-controlled 15-minute lease, checkpoint and cleanup.</p>
      {error && <p role="alert" className="error">{error}</p>}
      {canWrite && <div className="form-row"><label>Stopped profile<select value={profile} onChange={event => setProfile(event.target.value)}><option value="">Select profile</option>{eligible.map(device => <option key={device.id} value={device.id}>{device.name}</option>)}</select></label><button disabled={busy || !eligible.some(device => device.id === profile)} onClick={() => void action('provider-sessions', { profile_id: profile })}>Allocate temporary session</button></div>}
      <div className="table-wrap"><table><thead><tr><th>Profile</th><th>Status</th><th>Run</th><th>Expires</th><th>Checkpoint</th><th>Minutes</th><th>Action</th></tr></thead><tbody>
        {sessions.map(session => <tr key={session.id}><td>{devices.find(device => device.id === session.profile_id)?.name ?? session.profile_id}</td><td>{session.status}{session.last_error && <small> · {session.last_error}</small>}</td><td>{session.run_id ?? 'Pending'}</td><td>{session.expires_at ? formatTimestamp(session.expires_at) : 'Awaiting runner'}</td><td>{session.checkpoint_id ?? 'Pending'}</td><td>{session.usage_minutes}</td><td>{canWrite && active(session) && <button className="secondary" disabled={busy || session.cancel_requested} onClick={() => void action(`provider-sessions/${session.id}/stop`, {})}>{session.cancel_requested ? 'Stop requested' : 'Checkpoint and stop'}</button>}</td></tr>)}
      </tbody></table></div>
    </>}
  </section>
}
