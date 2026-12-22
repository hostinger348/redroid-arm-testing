import { useCallback, useEffect, useMemo, useState } from 'react'
import { appsAPI, type CatalogApp, type CustomApp, type InstalledApp } from '../apps'
import type { Device, DevicesAPI } from '../devices'
import { subscribeEventStream } from '../realtime'
import { useSearchParams } from 'react-router-dom'

type Props = { token: string; certificate: string; devices: DevicesAPI; canWrite: boolean }

export function Apps({ token, certificate, devices, canWrite }: Props) {
  const [params] = useSearchParams()
  const api = useMemo(() => appsAPI(token, certificate), [token, certificate])
  const [library, setLibrary] = useState<CustomApp[]>([])
  const [catalog, setCatalog] = useState<CatalogApp[]>([])
  const [category, setCategory] = useState('')
  const [profiles, setProfiles] = useState<Device[]>([])
  const [selected, setSelected] = useState(params.get('profile') ?? '')
  const [installed, setInstalled] = useState<InstalledApp[]>([])
  const [file, setFile] = useState<File | null>(null)
  const [preview, setPreview] = useState<Omit<CustomApp, 'id' | 'signature_mismatch'> | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const refresh = useCallback(async () => {
    const [apps, curated, running] = await Promise.all([api.library(), api.catalog(), devices.list(token, { state: 'running' })])
    setLibrary(apps)
    setCatalog(curated)
    setProfiles(running)
    setSelected(previous => running.some(device => device.id === previous) ? previous : running[0]?.id ?? '')
  }, [api, devices, token])
  const refreshInstalled = useCallback(async () => {
    if (selected) setInstalled(await api.installed(selected))
  }, [api, selected])

  useEffect(() => { void refresh().catch(cause => setError(String(cause.message ?? cause))) }, [refresh])
  useEffect(() => {
    let cancelled = false
    setInstalled([])
    const load = () => api.installed(selected).then(packages => {
      if (!cancelled) setInstalled(packages)
    }).catch(cause => { if (!cancelled) setError(String(cause.message ?? cause)) })
    if (!selected) return
    void load()
    const stream = subscribeEventStream(token, event => {
      if (event.type === 'device.apps.changed' && event.payload.device_id === selected) void load()
    }, () => {}, certificate)
    return () => { cancelled = true; stream.close() }
  }, [api, selected, token, certificate])

  async function run(action: () => Promise<void>) {
    setBusy(true)
    setError('')
    setNotice('')
    try { await action() } catch (cause) { setError(cause instanceof Error ? cause.message : 'App operation failed.') }
    finally { setBusy(false) }
  }

  return <section className="panel panel-wide">
    <p className="eyebrow">Control plane / Apps</p>
    <h1>Apps</h1>
    {error && <p className="error" role="alert">{error}</p>}
    {notice && <p className="success" role="status">{notice}</p>}
    <div className="form-row toolbar">
      <label className="inline" htmlFor="app-profile">Running profile</label>
      <select id="app-profile" value={selected} disabled={busy} onChange={event => setSelected(event.target.value)}>
        <option value="">Select a profile</option>
        {profiles.map(profile => <option key={profile.id} value={profile.id}>{profile.name}</option>)}
      </select>
      <button className="secondary" disabled={busy} onClick={() => void run(async () => { await refresh(); await refreshInstalled() })}>Refresh</button>
    </div>
    <h2>App catalog</h2>
    <div className="form-row toolbar">
      <label className="inline" htmlFor="catalog-category">Category</label>
      <select id="catalog-category" value={category} onChange={event => setCategory(event.target.value)}>
        <option value="">All categories</option>
        {[...new Set(catalog.map(app => app.category))].map(value => <option key={value} value={value}>{value.replaceAll('_', ' ')}</option>)}
      </select>
    </div>
    <div className="table-wrap"><table>
      <thead><tr><th>App</th><th>Version</th><th>Availability</th><th>Action</th></tr></thead>
      <tbody>{catalog.filter(app => !category || app.category === category).map(app => <tr key={app.app_id}>
        <td>{app.display_name}</td><td>{app.version ?? '—'}</td><td>{app.available ? 'Available' : 'APK pending'}</td>
        <td>{canWrite && <button disabled={!app.available || !selected || busy} onClick={() => void run(async () => {
          const command = await api.install(selected, app.app_id)
          await api.wait(selected, command.command_id)
          await refreshInstalled()
          setNotice(`${app.display_name} installed.`)
        })}>Install</button>}</td>
      </tr>)}</tbody>
    </table></div>
    <h2>Custom app library</h2>
    {canWrite && <div className="form-row toolbar">
      <label className="inline" htmlFor="apk-upload">Signed APK</label>
      <input id="apk-upload" type="file" accept=".apk,application/vnd.android.package-archive" disabled={busy} onChange={event => { setFile(event.target.files?.[0] ?? null); setPreview(null) }} />
      <button disabled={!file || busy} onClick={() => void run(async () => { if (file) setPreview(await api.preview(file)) })}>Preview APK</button>
      <button disabled={!file || !preview || busy} onClick={() => void run(async () => {
        if (!file) return
        const app = await api.upload(file)
        await refresh()
        setPreview(null)
        setNotice(`${app.display_name} ${app.version} uploaded and signature verified.`)
      })}>Upload</button>
    </div>}
    {preview && <dl><dt>Package</dt><dd>{preview.package_name}</dd><dt>Version</dt><dd>{preview.version}</dd><dt>Minimum SDK</dt><dd>{preview.min_android_sdk}</dd><dt>Signer SHA-256</dt><dd className="mono">{preview.signature_sha256}</dd><dt>File SHA-256</dt><dd className="mono">{preview.file_sha256}</dd></dl>}
    <div className="table-wrap"><table>
      <thead><tr><th>Application</th><th>Version</th><th>Size</th><th>Actions</th></tr></thead>
      <tbody>{library.map(app => <tr key={app.id}>
        <td><strong>{app.display_name}</strong><br/><small className="muted">{app.package_name}</small>{app.signature_mismatch && <p className="error">Multiple signing certificates for this version</p>}</td>
        <td>{app.version}</td><td>{(app.file_size_bytes / 1048576).toFixed(1)} MB</td>
        <td><div className="actions">
          {canWrite && <button disabled={!selected || busy} onClick={() => void run(async () => {
            const command = await api.install(selected, app.id)
            await api.wait(selected, command.command_id)
            await refreshInstalled()
            setNotice(`${app.display_name} installed.`)
          })}>Install</button>}
          {canWrite && <button className="secondary" disabled={busy} onClick={() => {
            if (window.confirm(`Remove ${app.display_name} ${app.version} from the custom library?`)) void run(async () => { await api.delete(app.id); await refresh() })
          }}>Remove</button>}
        </div></td>
      </tr>)}</tbody>
    </table>{!library.length && <p className="muted">No uploaded apps yet.</p>}</div>
    <h2>Installed apps</h2>
    {!selected ? <p className="muted">Select a running profile.</p> : <div className="table-wrap"><table>
      <thead><tr><th>Package</th><th>Version</th><th>Source</th><th>Installed</th><th>Action</th></tr></thead>
      <tbody>{installed.map(app => <tr key={app.package_name}><td>{app.package_name}</td><td>{app.version ?? '—'}</td><td>{app.source.replaceAll('_', ' ')}</td><td>{app.installed_at ? new Date(app.installed_at).toLocaleString() : '—'}</td><td>
        {canWrite && <button className="secondary" disabled={busy} onClick={() => {
          if (window.confirm(`Uninstall ${app.package_name} from the selected profile?`)) void run(async () => {
            const command = await api.uninstall(selected, app.package_name)
            await api.wait(selected, command.command_id)
            await refreshInstalled()
            setNotice(`${app.package_name} uninstalled.`)
          })
        }}>Uninstall</button>}
      </td></tr>)}</tbody>
    </table>{!installed.length && <p className="muted">No third-party packages listed.</p>}</div>}
  </section>
}
