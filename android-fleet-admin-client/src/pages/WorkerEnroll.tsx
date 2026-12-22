import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { WorkerEnrollmentError, workersAPI } from '../workers'
import type { CreatedEnrollment, WorkerEnrollment, WorkersAPI } from '../workers'
import { formatTimestamp } from '../format'

function EnrollmentSecret({ created, onDismiss }: { created: CreatedEnrollment; onDismiss: () => void }) {
  return (
    <section className="panel" role="status">
      <p className="eyebrow">Control plane / Administration / Workers</p>
      <h1>Enrollment code for “{created.enrollment.name}”</h1>
      <p className="error">
        Copy this code now. It is shown exactly once. Start the worker agent with{' '}
        <code>--enroll-code</code> and this code; it expires {formatTimestamp(created.enrollment.expiresAt)}.
      </p>
      <p className="mono break-all">{created.enrollmentCode}</p>
      <dl>
        <dt>Enrollment id</dt><dd className="mono">{created.enrollment.id}</dd>
        <dt>Capacity</dt><dd>{created.enrollment.capacityProfiles} profiles</dd>
      </dl>
      <p className="muted">
        The enrollment completes when the worker agent sends its first heartbeat and
        the row below reports <code>online</code>.
      </p>
      <button className="secondary" onClick={onDismiss}>Done</button>
    </section>
  )
}

export function WorkerEnroll({ token, adminCertificate, workers }: {
  token: string
  adminCertificate: string
  workers?: WorkersAPI
}) {
  const api = useMemo(() => workers ?? workersAPI(undefined, () => adminCertificate), [workers, adminCertificate])
  const [enrollments, setEnrollments] = useState<WorkerEnrollment[]>([])
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [name, setName] = useState('')
  const [capacity, setCapacity] = useState('2')
  const [created, setCreated] = useState<CreatedEnrollment | null>(null)
  const requestID = useRef(0)

  const refresh = useCallback(async () => {
    const id = ++requestID.current
    try {
      const items = await api.listEnrollments(token)
      if (id === requestID.current) {
        setEnrollments(items)
        setError(null)
      }
    } catch (cause) {
      if (id === requestID.current) {
        setError(cause instanceof WorkerEnrollmentError ? cause.message : 'Could not load worker enrollments.')
      }
    }
  }, [api, token])

  useEffect(() => {
    void refresh()
    // Poll for the worker's first heartbeat so the screen can show enrollment
    // completion without a manual refresh.
    const timer = window.setInterval(() => { void refresh() }, 5000)
    return () => {
      window.clearInterval(timer)
      requestID.current += 1
    }
  }, [refresh])

  async function generate() {
    setBusy(true)
    setError(null)
    try {
      const capacityProfiles = Number.parseInt(capacity, 10)
      const result = await api.createEnrollment(token, {
        name: name.trim(),
        capacityProfiles: Number.isFinite(capacityProfiles) ? capacityProfiles : undefined,
      })
      setCreated(result)
      setName('')
      await refresh()
    } catch (cause) {
      setError(cause instanceof WorkerEnrollmentError ? cause.message : 'Could not create the enrollment.')
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className="panel">
      <p className="eyebrow">Control plane / Administration / Workers</p>
      <h1>Worker enrollment</h1>
      <p className="muted">
        Generate a one-time code and hand it to the worker agent on first boot. The agent
        enrolls over mutual TLS, then reports its health and capabilities and pulls
        dispatched commands.
      </p>

      {error && <p className="error" role="alert">{error}</p>}

      {created && <EnrollmentSecret created={created} onDismiss={() => setCreated(null)} />}

      <div className="form-row">
        <input
          aria-label="Worker name"
          value={name}
          onChange={event => setName(event.target.value)}
          placeholder="worker name (e.g. redroid-01)"
        />
        <input
          aria-label="Profile capacity"
          value={capacity}
          onChange={event => setCapacity(event.target.value)}
          placeholder="capacity"
          style={{ maxWidth: '8rem' }}
        />
        <button disabled={busy || name.trim() === ''} onClick={() => void generate()}>
          {busy ? 'Generating…' : 'Generate code'}
        </button>
      </div>

      {enrollments.length > 0 && (
        <table>
          <thead>
            <tr>
              <th>Name</th><th>Capacity</th><th>Status</th><th>Created</th><th>Last heartbeat</th>
            </tr>
          </thead>
          <tbody>
            {enrollments.map(item => (
              <tr key={item.id}>
                <td>{item.name}</td>
                <td>{item.capacityProfiles}</td>
                <td>{item.usedAt ? (item.workerStatus ?? 'registered') : 'pending'}</td>
                <td>{formatTimestamp(item.createdAt)}</td>
                <td>{item.workerLastHeartbeatAt ? formatTimestamp(item.workerLastHeartbeatAt) : '—'}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  )
}