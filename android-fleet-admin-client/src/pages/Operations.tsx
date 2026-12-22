import { controlPlaneOrigin } from '../endpoint'
import { useCallback, useEffect, useState } from 'react'
import { fetch as nativeFetch } from '@tauri-apps/plugin-http'
import { formatTimestamp } from '../format'

type SLO = { indicator: string; dimension: string; value: number | null; target: number; samples: number; budget_remaining: number | null; status: string }
type Incident = { id: string; profile_id: string; egress_ip: string; detected_at: string; rollback_decision: string; rationale: string; postmortem: string | null; prevention: string | null; tenant_notified_at: string | null; resolved_at: string | null; regression_sessions: number; rollback_revision?: string | null; rollback_completed_at?: string | null }
type OperationsStatus = { slo: SLO[]; alerts: { indicator: string; dimension: string; opened_at: string }[]; incidents: Incident[]; deployment_frozen: boolean }

function unit(indicator: string) {
  if (indicator === 'api_latency_p99') return ' ms'
  if (indicator.endsWith('_boot_p95')) return ' s'
  return '%'
}

export function Operations({ token, adminCertificate }: { token: string; adminCertificate: string }) {
  const [status, setStatus] = useState<OperationsStatus | null>(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [editing, setEditing] = useState<Incident | null>(null)
  const [postmortem, setPostmortem] = useState('')
  const [prevention, setPrevention] = useState('')
  const [overlap, setOverlap] = useState('')
  const [notified, setNotified] = useState(false)

  const request = useCallback(async (path: string, body?: unknown) => {
    const response = await nativeFetch(`${controlPlaneOrigin()}/v1/operations/${path}`, {
      method: body === undefined ? 'GET' : 'POST',
      headers: { Authorization: `Bearer ${token}`, 'X-ZeloDroid-Admin-Activation': adminCertificate,
        ...(body === undefined ? {} : { 'Content-Type': 'application/json', 'Idempotency-Key': crypto.randomUUID() }) },
      body: body === undefined ? undefined : JSON.stringify(body),
      maxRedirections: 0, connectTimeout: 5000, cache: 'no-store', signal: AbortSignal.timeout(15_000),
    })
    if (!response.ok) throw new Error((await response.json())?.error?.message ?? `Operations request failed (${response.status})`)
    return response.json()
  }, [token, adminCertificate])

  const refresh = useCallback(async () => {
    try { setStatus(await request('status') as OperationsStatus); setError('') }
    catch (cause) { setError(cause instanceof Error ? cause.message : String(cause)) }
  }, [request])

  useEffect(() => {
    void refresh()
    const interval = setInterval(() => void refresh(), 30_000)
    return () => clearInterval(interval)
  }, [refresh])

  function edit(incident: Incident) {
    setEditing(incident); setPostmortem(incident.postmortem ?? ''); setPrevention(incident.prevention ?? ''); setOverlap(''); setNotified(Boolean(incident.tenant_notified_at))
  }

  async function save() {
    if (!editing) return
    setBusy(true)
    try {
      await request(`incidents/${encodeURIComponent(editing.id)}/triage`, { postmortem, prevention, tenant_notified: notified, ...(overlap === '' ? {} : { stack_overlap: overlap === 'yes' }) })
      setEditing(null); await refresh()
    } catch (cause) { setError(cause instanceof Error ? cause.message : String(cause)) }
    finally { setBusy(false) }
  }

  return <section className="panel">
    <div className="form-row toolbar"><h2>Fleet reliability</h2><button className="secondary" onClick={() => void refresh()}>Refresh</button></div>
    {error && <p role="alert">{error}</p>}
    {!status && !error && <p role="status">Loading operations status…</p>}
    {status && <>
      <p role="status">Release status: <strong>{status.deployment_frozen ? 'Frozen' : 'Open'}</strong> · {status.alerts.length} active SLO alerts</p>
      <div className="table-wrap"><table><thead><tr><th>Indicator</th><th>Measured</th><th>Target</th><th>Error budget remaining</th><th>Status</th></tr></thead><tbody>
        {status.slo.map(slo => <tr key={`${slo.indicator}-${slo.dimension}`}><td>{slo.indicator.replaceAll('_', ' ')}{slo.dimension && <small> · {slo.dimension}</small>}</td><td>{slo.value === null ? 'Insufficient data' : `${slo.value.toFixed(2)}${unit(slo.indicator)}`}</td><td>{slo.target}{unit(slo.indicator)}</td><td>{slo.budget_remaining === null ? '—' : `${(100 * slo.budget_remaining).toFixed(1)}%`}</td><td>{slo.status} ({slo.samples} samples)</td></tr>)}
      </tbody></table></div>
      <h3>P0 identity incidents</h3>
      {status.incidents.length === 0 && <p>No recorded incidents.</p>}
      {status.incidents.map(incident => <div className="panel" key={incident.id}>
        <p><strong>{incident.resolved_at ? 'Resolved' : 'Open P0'}</strong> · {formatTimestamp(incident.detected_at)}</p>
        <p>Profile {incident.profile_id} · Egress {incident.egress_ip}</p><p>Decision: {incident.rollback_decision.replaceAll('_', ' ')} — {incident.rationale}</p>
        {incident.rollback_decision === 'rollback' && <p>Rollback: {incident.rollback_completed_at ? `${incident.rollback_revision ?? ''} · ${formatTimestamp(incident.rollback_completed_at)}` : 'Completion pending'}</p>}
        <p>Tenant disclosure: {incident.tenant_notified_at ? formatTimestamp(incident.tenant_notified_at) : 'Pending (due within 24 hours)'} · Zero-leak regression sessions: {incident.regression_sessions}</p>
        {!incident.resolved_at && <button className="secondary" onClick={() => edit(incident)}>Record triage</button>}
      </div>)}
      {editing && <div className="panel">
        <h3>Incident triage</h3>
        {editing.rollback_decision === 'compare_pending' && <label>Deployment stack overlap <select value={overlap} onChange={event => setOverlap(event.target.value)}><option value="">Awaiting investigation</option><option value="yes">Confirmed overlap</option><option value="no">No overlap</option></select></label>}
        <label>Postmortem<textarea value={postmortem} onChange={event => setPostmortem(event.target.value)} /></label>
        <label>Prevention measure<textarea value={prevention} onChange={event => setPrevention(event.target.value)} /></label>
        <label><input type="checkbox" checked={notified} onChange={event => setNotified(event.target.checked)} /> Tenant notification completed</label>
        <div className="form-row toolbar"><button disabled={busy} onClick={() => void save()}>Save triage</button><button className="secondary" onClick={() => setEditing(null)}>Cancel</button></div>
      </div>}
    </>}
  </section>
}
