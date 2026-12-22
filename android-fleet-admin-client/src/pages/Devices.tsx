import { useCallback, useEffect, useRef, useState } from 'react'
import type { FormEvent } from 'react'
import { NavLink } from 'react-router-dom'
import { DeviceError } from '../devices'
import type { Device, DeviceHealth, DeviceState, DevicesAPI } from '../devices'
import { formatTimestamp } from '../format'
import { subscribeEventStream } from '../realtime'
import type { StreamStatus } from '../realtime'
import { StreamNotice } from '../components/StreamNotice'
import { ProviderSessions } from './Providers'

const states: DeviceState[] = ['provisioning', 'stopped', 'starting', 'running', 'stopping', 'failed', 'destroyed']

type DevicesProps = {
  token: string
  devices: DevicesAPI
  canWrite: boolean
  certificate?: string
}

function StateBadge({ state }: { state: DeviceState }) {
  return <span className={`badge badge-${state}`}>{state}</span>
}

export function Devices({ token, devices, canWrite, certificate }: DevicesProps) {
  const [list, setList] = useState<Device[] | null>(null)
  const [health, setHealth] = useState<DeviceHealth | null>(null)
  const [filter, setFilter] = useState<DeviceState | ''>('')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState<string | null>(null)
  const [creating, setCreating] = useState(false)
  const [streamStatus, setStreamStatus] = useState<StreamStatus>('connecting')
  const requestID = useRef(0)

  const refresh = useCallback(async () => {
    const id = ++requestID.current
    try {
      const [listResult, healthResult] = await Promise.all([
        devices.list(token, filter ? { state: filter } : {}),
        devices.health(token),
      ])
      if (id !== requestID.current) return
      setList(listResult)
      setHealth(healthResult)
      setError(null)
    } catch (cause) {
      if (id !== requestID.current) return
      setError(cause instanceof DeviceError ? cause.message : 'Could not load devices.')
    }
  }, [devices, token, filter])

  const refreshRef = useRef(refresh)

  useEffect(() => {
    refreshRef.current = refresh
  }, [refresh])

  useEffect(() => {
    void refresh()
    // Slow polling is only a fallback: live updates arrive over the event stream.
    const timer = window.setInterval(() => { void refresh() }, 30000)
    return () => window.clearInterval(timer)
  }, [refresh])

  useEffect(() => {
    let coalesce: number | null = null
    const stream = subscribeEventStream(token, event => {
      if (!event.type.startsWith('device.')) return
      if (coalesce) return
      coalesce = window.setTimeout(() => {
        coalesce = null
        void refreshRef.current()
      }, 200)
    }, status => {
      setStreamStatus(status)
      if (status === 'connected') void refreshRef.current()
    }, certificate)
    return () => {
      stream.close()
      if (coalesce) window.clearTimeout(coalesce)
    }
  }, [token, certificate])

  async function run(id: string, invoke: () => Promise<unknown>) {
    setBusy(id)
    setError(null)
    try {
      await invoke()
      await refresh()
    } catch (cause) {
      setError(cause instanceof DeviceError ? cause.message : 'The device action could not be completed.')
    } finally {
      setBusy(null)
    }
  }

  async function submitCreate(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = event.currentTarget
    const name = String(new FormData(form).get('name') ?? '').trim()
    if (!name) return
    const backend = String(new FormData(form).get('backend') ?? '') as '' | 'redroid-arm' | 'docker-android'
    const versionRaw = String(new FormData(form).get('version') ?? '').trim()
    const purpose = String(new FormData(form).get('purpose') ?? '')
    const capabilities = new FormData(form).getAll('capabilities').map(String)
    setCreating(true)
    setError(null)
    try {
      await devices.create(token, {
        name,
        executionBackend: backend || undefined,
        androidVersion: versionRaw ? Number(versionRaw) : undefined,
        ...(purpose ? { purpose } : {}),
        ...(capabilities.length ? { capabilities } : {}),
      })
      form.reset()
      await refresh()
    } catch (cause) {
      setError(cause instanceof DeviceError ? cause.message : 'The device could not be created.')
    } finally {
      setCreating(false)
    }
  }

  const visible = list ?? []
  const canStart = (device: Device) => canWrite && device.state === 'stopped'
  const canStop = (device: Device) => canWrite && device.state === 'running'

  return (
    <section className="panel panel-wide">
      <p className="eyebrow">Control plane / Devices</p>
      <h1>Devices</h1>

      {health && (
        <p className="muted">
          {health.total} Android profile{health.total === 1 ? '' : 's'}
          {health.status === 'degraded' && <span className="error"> — one or more have failed</span>}.
        </p>
      )}
      <StreamNotice status={streamStatus} />
      {certificate && <ProviderSessions token={token} certificate={certificate} devices={visible} canWrite={canWrite} />}

      <div className="form-row toolbar">
        <label className="inline" htmlFor="state-filter">State</label>
        <select
          id="state-filter"
          value={filter}
          onChange={event => setFilter(event.target.value as DeviceState | '')}
        >
          <option value="">All</option>
          {states.map(state => <option key={state} value={state}>{state}</option>)}
        </select>
      </div>

      {error && <p className="error" role="alert">{error}</p>}

      {list === null && !error ? (
        <p role="status">Loading devices…</p>
      ) : list === null ? (
        <div className="form-row">
          <button className="secondary" onClick={() => void refresh()} disabled={busy !== null}>Retry</button>
        </div>
      ) : (
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th>Name</th>
                <th>State</th>
                <th>Android</th>
                <th>Backend</th>
                <th>Updated</th>
                {canWrite && <th>Actions</th>}
              </tr>
            </thead>
            <tbody>
              {visible.map(device => (
                <tr key={device.id}>
                  <td><NavLink to={`/devices/${device.id}`}>{device.name}</NavLink></td>
                  <td><StateBadge state={device.state} /></td>
                  <td>{device.androidVersion ?? '—'}</td>
                  <td>{device.executionBackend}</td>
                  <td>{formatTimestamp(device.updatedAt)}</td>
                  {canWrite && (
                    <td>
                      <div className="actions">
                        {canStart(device) && (
                          <button className="secondary" onClick={() => void run(device.id, () => devices.start(token, device.id))} disabled={busy === device.id}>
                            {busy === device.id ? 'Starting…' : 'Start'}
                          </button>
                        )}
                        {canStop(device) && (
                          <button className="secondary" onClick={() => void run(device.id, () => devices.stop(token, device.id))} disabled={busy === device.id}>
                            {busy === device.id ? 'Stopping…' : 'Stop'}
                          </button>
                        )}
                      </div>
                    </td>
                  )}
                </tr>
              ))}
              {visible.length === 0 && (
                <tr><td colSpan={canWrite ? 6 : 5} className="muted">No devices match this view.</td></tr>
              )}
            </tbody>
          </table>
        </div>
      )}

      {canWrite && (
        <form className="create-form" onSubmit={submitCreate} autoComplete="off">
          <p className="eyebrow">Create device</p>
          <div className="form-row">
            <label className="inline" htmlFor="device-name">Name</label>
            <input id="device-name" name="name" required maxLength={120} placeholder="Pixel 11" />
            <label className="inline" htmlFor="device-version">Android</label>
            <input id="device-version" name="version" type="number" min={8} max={16} placeholder="14" className="narrow" />
            <label className="inline" htmlFor="device-backend">Backend</label>
            <select id="device-backend" name="backend" defaultValue="redroid-arm">
              <option value="redroid-arm">redroid-arm</option>
              <option value="docker-android">docker-android</option>
            </select>
            <label className="inline" htmlFor="device-purpose">Purpose</label>
            <select id="device-purpose" name="purpose" defaultValue="">
              <option value="">General (default)</option><option value="app_testing">App testing</option><option value="account_management">Account management</option>
            </select>
            <label className="inline"><input type="checkbox" name="capabilities" value="app_testing"/> App testing</label>
            <label className="inline"><input type="checkbox" name="capabilities" value="account_management"/> Account management</label>
            <button disabled={creating}>{creating ? 'Creating…' : 'Create'}</button>
          </div>
          <p className="muted">
            A created device starts stopped. Start requires an online worker with spare capacity.
          </p>
        </form>
      )}
    </section>
  )
}
