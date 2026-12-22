import { useEffect, useMemo, useState } from 'react'
import { NavLink } from 'react-router-dom'
import { appsAPI, type InstalledApp } from '../apps'
import { subscribeEventStream } from '../realtime'

export function ProfileApps({ id, token, certificate }: { id: string; token: string; certificate: string }) {
  const api = useMemo(() => appsAPI(token, certificate), [token, certificate])
  const [apps, setApps] = useState<InstalledApp[]>([])
  const [error, setError] = useState('')
  useEffect(() => {
    let disposed = false
    const load = () => api.installed(id).then(items => { if (!disposed) { setApps(items); setError('') } }).catch(cause => { if (!disposed) setError(String(cause.message ?? cause)) })
    void load()
    const stream = subscribeEventStream(token, event => { if (event.type === 'device.apps.changed' && event.payload.device_id === id) void load() }, () => {}, certificate)
    return () => { disposed = true; stream.close() }
  }, [api, id, token, certificate])
  return <section>
    <h2>Installed apps</h2>
    {error && <p className="error" role="alert">{error}</p>}
    {apps.length ? <div className="table-wrap"><table>
      <thead><tr><th>Package</th><th>Version</th><th>Source</th></tr></thead>
      <tbody>{apps.map(app => <tr key={app.package_name}><td>{app.package_name}</td><td>{app.version ?? '—'}</td><td>{app.source.replaceAll('_', ' ')}</td></tr>)}</tbody>
    </table></div> : <p className="muted">No third-party packages listed.</p>}
    <p><NavLink className="secondary button-link" to={`/apps?profile=${encodeURIComponent(id)}`}>Manage apps</NavLink></p>
  </section>
}
