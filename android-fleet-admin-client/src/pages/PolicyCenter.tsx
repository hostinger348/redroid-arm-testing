import { controlPlaneOrigin } from '../endpoint'
import { useCallback, useEffect, useState } from 'react'
import { fetch as nativeFetch } from '@tauri-apps/plugin-http'
import { formatTimestamp } from '../format'

type Policy = { id: string; version: number; state: string; signature: string | null; document: { image_digest: string; android_version: number; browser_version: string; effective_from: string } }
type History = { id: number; policy_id: string; actor_id: string; action: string; created_at: string }
const nextAction: Record<string, string> = { draft: 'review', reviewed: 'sign', signed: 'stage', staging: 'canary', canary: 'publish' }

export function PolicyCenter({ token, adminCertificate }: { token: string; adminCertificate: string }) {
  const [policies, setPolicies] = useState<Policy[]>([])
  const [history, setHistory] = useState<History[]>([])
  const [image, setImage] = useState('')
  const [android, setAndroid] = useState('14')
  const [browser, setBrowser] = useState('')
  const [environment, setEnvironment] = useState('{}')
  const [network, setNetwork] = useState('{}')
  const [retention, setRetention] = useState('{}')
  const [evidence, setEvidence] = useState('{}')
  const [trial, setTrial] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [showDraft, setShowDraft] = useState(false)

  const request = useCallback(async (path = '', body?: unknown) => {
    const response = await nativeFetch(`${controlPlaneOrigin()}/v1/policies${path}`, {
      method: body === undefined ? 'GET' : 'POST',
      headers: { Authorization: `Bearer ${token}`, 'X-ZeloDroid-Admin-Activation': adminCertificate,
        ...(body === undefined ? {} : { 'Content-Type': 'application/json', 'Idempotency-Key': crypto.randomUUID() }) },
      body: body === undefined ? undefined : JSON.stringify(body),
      maxRedirections: 0, connectTimeout: 5000, cache: 'no-store', signal: AbortSignal.timeout(15_000),
    })
    if (!response.ok) throw new Error((await response.json())?.error?.message ?? `Policy request failed (${response.status})`)
    return response.json()
  }, [token, adminCertificate])

  const refresh = useCallback(async () => {
    try { const result = await request(); setPolicies(result.policies); setHistory(result.history); setError('') }
    catch (cause) { setError(cause instanceof Error ? cause.message : String(cause)) }
  }, [request])
  useEffect(() => { void refresh() }, [refresh])

  async function create() {
    setBusy(true)
    try {
      await request('', { target_platform: 'redroid-arm', image_digest: image.trim(), android_version: Number(android), browser_version: browser.trim(),
        environment_config: JSON.parse(environment), network_policy: JSON.parse(network), retention_policy: JSON.parse(retention), evidence_policy: JSON.parse(evidence), effective_from: new Date().toISOString() })
      setShowDraft(false); await refresh()
    } catch (cause) { setError(cause instanceof Error ? cause.message : String(cause)) }
    finally { setBusy(false) }
  }

  async function transition(id: string, action: string) {
    setBusy(true)
    try {
      await request(`/${encodeURIComponent(id)}/transition`, { action, ...(['stage', 'canary'].includes(action) ? { profile_id: trial.trim() } : {}) })
      setTrial(''); await refresh()
    } catch (cause) { setError(cause instanceof Error ? cause.message : String(cause)) }
    finally { setBusy(false) }
  }

  return <section className="panel">
    <div className="form-row toolbar"><h2>Policy Center</h2><button className="secondary" onClick={() => void refresh()}>Refresh policies</button><button disabled={busy} onClick={() => setShowDraft(!showDraft)}>{showDraft ? 'Cancel draft' : 'New policy'}</button></div>
    {error && <p role="alert" className="error">{error}</p>}
    {showDraft && <form onSubmit={event => { event.preventDefault(); void create() }}>
      <label>Image reference (digest pinned)<input required value={image} onChange={event => setImage(event.target.value)} placeholder="registry/image@sha256:…" /></label>
      <label>Android version<input required type="number" min={8} max={16} value={android} onChange={event => setAndroid(event.target.value)} /></label>
      <label>WebView version<input value={browser} onChange={event => setBrowser(event.target.value)} /></label>
      <label>Environment configuration<textarea value={environment} onChange={event => setEnvironment(event.target.value)} /></label>
      <label>Network and DNS policy<textarea value={network} onChange={event => setNetwork(event.target.value)} /></label>
      <label>Retention policy<textarea value={retention} onChange={event => setRetention(event.target.value)} /></label>
      <label>Evidence policy<textarea value={evidence} onChange={event => setEvidence(event.target.value)} /></label>
      <button disabled={busy}>Save draft</button>
    </form>}
    <label>Stopped staging or canary profile ID<input value={trial} onChange={event => setTrial(event.target.value)} placeholder="Profile UUID" /></label>
    <p className="muted">Start the selected profile after assigning each trial. Successful worker boot evidence is required before promotion.</p>
    <div className="table-wrap"><table><thead><tr><th>Version</th><th>Image</th><th>Android</th><th>Status</th><th>Actions</th></tr></thead><tbody>
      {policies.map(policy => <tr key={policy.id}><td>v{policy.version}<details><summary>Review configuration</summary><pre>{JSON.stringify(policy.document, null, 2)}</pre></details></td><td className="mono">{policy.document.image_digest}</td><td>{policy.document.android_version}</td><td>{policy.state}{policy.signature ? ' · signed' : ''}</td><td>
        {nextAction[policy.state] && <button disabled={busy || (['stage', 'canary'].includes(nextAction[policy.state]) && !trial.trim())} onClick={() => void transition(policy.id, nextAction[policy.state])}>{nextAction[policy.state]}</button>}
        {['staging', 'canary', 'active'].includes(policy.state) && <button className="secondary" disabled={busy} onClick={() => void transition(policy.id, 'rollback')}>Rollback</button>}
      </td></tr>)}
    </tbody></table></div>
    {!policies.length && <p className="muted">No environment policies published or drafted.</p>}
    <h3>Policy audit history</h3>
    <ul>{history.map(entry => <li key={entry.id}>{formatTimestamp(entry.created_at)} · {entry.action} · {entry.policy_id} · {entry.actor_id}</li>)}</ul>
  </section>
}
