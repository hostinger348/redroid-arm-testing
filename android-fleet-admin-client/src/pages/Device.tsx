import { useCallback, useEffect, useRef, useState } from 'react'
import { NavLink, useParams } from 'react-router-dom'
import { DeviceError } from '../devices'
import type { Availability, Device, DeviceObservability, DevicesAPI } from '../devices'
import { formatTimestamp } from '../format'
import { subscribeEventStream } from '../realtime'
import type { StreamStatus } from '../realtime'
import { StreamNotice } from '../components/StreamNotice'
import { ScreenViewer } from '../components/ScreenViewer'
import { ProfileAccount } from '../components/ProfileAccount'
import { ProfileApps } from '../components/ProfileApps'
import { ProfileSnapshots } from '../components/ProfileSnapshots'

type DeviceProps = {
  token: string
  devices: DevicesAPI
  canWrite: boolean
  certificate?: string
}

function StateBadge({ state }: { state: Device['state'] }) {
  return <span className={`badge badge-${state}`}>{state}</span>
}

function availabilityLabel(value: Availability): string {
  return value.available ? 'Available' : 'Unavailable — requires a connected worker (Phase 5).'
}

function elapsedLabel(nowMs: number, startsAt: string): string {
  const ms = nowMs - Date.parse(startsAt)
  if (!Number.isFinite(ms) || ms < 0) return 'unknown'
  const seconds = Math.floor(ms / 1000)
  const hours = Math.floor(seconds / 3600)
  const minutes = Math.floor((seconds % 3600) / 60)
  const rest = seconds % 60
  if (hours > 0) return `${hours}h ${minutes}m ${rest}s`
  if (minutes > 0) return `${minutes}m ${rest}s`
  return `${rest}s`
}

export function Device({ token, devices, canWrite, certificate }: DeviceProps) {
  const params = useParams<'id'>()
  const id = params.id ?? ''
  const [device, setDevice] = useState<Device | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState<string | null>(null)
  const [streamStatus, setStreamStatus] = useState<StreamStatus>('connecting')
  const [observability, setObservability] = useState<DeviceObservability | null>(null)
  const [nowMs, setNowMs] = useState(() => Date.now())
  const requestID = useRef(0)

  useEffect(() => {
    const timer = window.setInterval(() => { setNowMs(Date.now()) }, 1000)
    return () => window.clearInterval(timer)
  }, [])

  const refresh = useCallback(async () => {
    if (!id) return
    const current = ++requestID.current
    setError(null)
    try {
      const [item, obs] = await Promise.all([
        devices.get(token, id),
        devices.observability(token, id),
      ])
      if (current === requestID.current) {
        setDevice(item)
        setObservability(obs)
      }
    } catch (cause) {
      if (current === requestID.current) {
        setError(cause instanceof DeviceError ? cause.message : 'Could not load this device.')
      }
    }
  }, [devices, token, id])

  const refreshRef = useRef(refresh)

  useEffect(() => {
    refreshRef.current = refresh
  }, [refresh])

  useEffect(() => {
    setDevice(null)
    void refresh()
    const timer = window.setInterval(() => { void refresh() }, 30_000)
    return () => {
      window.clearInterval(timer)
      requestID.current += 1
    }
  }, [refresh])

  useEffect(() => {
    if (!id) return
    const stream = subscribeEventStream(token, event => {
      if (event.type.startsWith('device.') && event.payload.device_id === id) {
        void refreshRef.current()
      }
    }, status => {
      setStreamStatus(status)
      if (status === 'connected') void refreshRef.current()
    }, certificate)
    return () => {
      stream.close()
    }
  }, [token, id, certificate])

  async function run(action: string, invoke: () => Promise<Device>) {
    setBusy(action)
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

  async function destroy() {
    if (!window.confirm(`Destroy “${device?.name ?? 'this device'}”? This cannot be undone.`)) return
    await run('destroy', () => devices.destroy(token, id))
  }

  if (!id) {
    return (
      <section className="panel">
        <p className="eyebrow">Control plane / Devices</p>
        <h1>Device not found</h1>
        <p><NavLink to="/devices">Back to devices</NavLink></p>
      </section>
    )
  }

  return (
    <section className="panel panel-wide">
      <p className="eyebrow">Control plane / Devices</p>
      <h1>{device ? device.name : 'Device'}</h1>
      <StreamNotice status={streamStatus} />

      {error && <p className="error" role="alert">{error}</p>}

      {!device && !error && <p role="status">Loading device…</p>}

      {device && (
        <>
          <dl>
            <dt>Identifier</dt><dd className="mono">{device.id}</dd>
            <dt>State</dt><dd><StateBadge state={device.state} /></dd>
            <dt>Android version</dt><dd>{device.androidVersion ?? '—'}</dd>
            <dt>Execution backend</dt><dd>{device.executionBackend}</dd>
            {device.purpose && <><dt>Purpose</dt><dd>{device.purpose.replaceAll('_', ' ')}</dd></>}
            {device.capabilities && <><dt>Capabilities</dt><dd>{device.capabilities.join(', ') || '—'}</dd></>}
            <dt>Environment identity</dt>
            <dd className="mono">{JSON.stringify(device.identity)}</dd>
            <dt>Created</dt><dd>{formatTimestamp(device.createdAt)}</dd>
            <dt>Updated</dt><dd>{formatTimestamp(device.updatedAt)}</dd>
            {device.destroyedAt && <><dt>Destroyed</dt><dd>{formatTimestamp(device.destroyedAt)}</dd></>}
          </dl>

          <h2>Session</h2>
          <p>
            {observability?.lease
              ? <>Active since {formatTimestamp(observability.lease.startsAt)} — expires {formatTimestamp(observability.lease.expiresAt)} (elapsed {elapsedLabel(nowMs, observability.lease.startsAt)})</>
              : 'No active session.'}
          </p>
          <dl>
            <dt>Telemetry</dt><dd>{observability ? availabilityLabel(observability.telemetry) : 'Loading…'}</dd>
            <dt>Logs</dt><dd>{observability ? availabilityLabel(observability.logs) : 'Loading…'}</dd>
            <dt>Backup</dt><dd>{observability ? availabilityLabel(observability.backup) : 'Loading…'}</dd>
          </dl>

          {device.state === 'running' && (
            <ScreenViewer deviceID={id} token={token} certificate={certificate} />
          )}
          {certificate && device.state !== 'destroyed' && <ProfileAccount key={id} id={id} token={token} certificate={certificate} canWrite={canWrite} />}
          {certificate && device.state === 'running' && <ProfileApps key={id} id={id} token={token} certificate={certificate} />}
          {certificate && device.state !== 'destroyed' && <ProfileSnapshots key={`snapshots-${id}`} id={id} token={token} certificate={certificate} state={device.state} canWrite={canWrite} />}

          <div className="form-row">
            {canWrite && (
              <>
                <button
                  onClick={() => void run('start', () => devices.start(token, id).then(result => result.device))}
                  disabled={busy !== null || device.state !== 'stopped'}
                >
                  {busy === 'start' ? 'Starting…' : 'Start'}
                </button>
                <button
                  className="secondary"
                  onClick={() => void run('restart', () => devices.restart(token, id).then(result => result.device))}
                  disabled={busy !== null || !(device.state === 'running' || device.state === 'stopped' || device.state === 'failed')}
                >
                  {busy === 'restart' ? 'Restarting…' : 'Restart'}
                </button>
                <button
                  className="secondary"
                  onClick={() => void run('stop', () => devices.stop(token, id))}
                  disabled={busy !== null || !['running', 'failed', 'starting'].includes(device.state)}
                >
                  {busy === 'stop' ? 'Stopping…' : 'Stop'}
                </button>
                <button
                  className="secondary"
                  onClick={() => void destroy()}
                  disabled={busy !== null || !(device.state === 'stopped' || device.state === 'failed')}
                >
                  {busy === 'destroy' ? 'Destroying…' : 'Destroy'}
                </button>
              </>
            )}
            <NavLink className="secondary button-link" to="/devices">Back to devices</NavLink>
          </div>
          <p className="muted">
            Start and restart acquire an exclusive worker lease. If no worker has spare capacity, the
            control plane returns an error instead of silently starting.
          </p>
        </>
      )}
    </section>
  )
}
