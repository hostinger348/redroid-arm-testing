import { useEffect, useMemo, useState } from 'react'
import type { Device, DevicesAPI } from '../devices'
import { workflowAPI, type WorkflowArtifact, type WorkflowRun } from '../workflows'

type Props = { token: string; certificate: string; devices: DevicesAPI; canRun: boolean }
type Step = { action: string; [key: string]: string | number }
const terminal = new Set(['passed', 'failed', 'cancelled'])

export function Workflows({ token, certificate, devices, canRun }: Props) {
  const api = useMemo(() => workflowAPI(token, certificate), [token, certificate])
  const [profiles, setProfiles] = useState<Device[]>([])
  const [selected, setSelected] = useState<string[]>([])
  const [rolling, setRolling] = useState(false)
  const [parallel, setParallel] = useState(1)
  const [warmPool, setWarmPool] = useState(1)
  const [rollingApp, setRollingApp] = useState('')
  const [mode, setMode] = useState('logs-only')
  const [capture, setCapture] = useState('screenshots')
  const [name, setName] = useState('My Android workflow')
  const [packageName, setPackageName] = useState('')
  const [activity, setActivity] = useState('')
  const [steps, setSteps] = useState<Step[]>([{ action: 'wait', duration_ms: 1000 }])
  const [raw, setRaw] = useState('')
  const [editor, setEditor] = useState<'builder' | 'yaml'>('builder')
  const [run, setRun] = useState<WorkflowRun | null>(null)
  const [artifacts, setArtifacts] = useState<WorkflowArtifact[]>([])
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  useEffect(() => {
    let cancelled = false
    void devices.list(token, { state: rolling ? 'stopped' : 'running' }).then(items => { if (!cancelled) setProfiles(items) }).catch(cause => { if (!cancelled) setError(String(cause.message ?? cause)) })
    return () => { cancelled = true }
  }, [devices, token, rolling])
  const runID = run?.run_id
  useEffect(() => {
    if (!runID) return
    let cancelled = false
    let timer: ReturnType<typeof setTimeout>
    const refresh = async () => {
      try {
        const result = await api.status(runID)
        if (cancelled) return
        setRun(result)
        if (terminal.has(result.state)) {
          const items = await api.artifacts(runID)
          if (!cancelled) setArtifacts(items)
        } else timer = setTimeout(() => void refresh(), 1000)
      } catch (cause) { if (!cancelled) setError(String((cause as Error).message ?? cause)) }
    }
    void refresh()
    return () => { cancelled = true; clearTimeout(timer) }
  }, [api, runID])
  function updateStep(index: number, key: string, value: string | number) {
    setSteps(previous => previous.map((step, position) => position === index ? { ...step, [key]: value } : step))
  }
  function defaultStep(action: string): Step {
    if (action === 'wait') return { action, duration_ms: 1000 }
    if (action === 'tap') return { action, x: 100, y: 100 }
    if (action === 'swipe') return { action, x: 100, y: 200, x2: 100, y2: 500, duration_ms: 500 }
    return { action, using: 'accessibility id', locator: '', text: '' }
  }
  async function start() {
    setBusy(true); setError(''); setArtifacts([])
    try {
      const source = editor === 'yaml' ? raw : JSON.stringify({ name, app_package: packageName, app_activity: activity, steps })
      const response = await api.run(source, selected, mode, capture, rolling ? { parallel, warm_pool: warmPool, app_id: rollingApp || undefined } : undefined)
      setRun({ run_id: response.run_id, state: 'queued', sessions: [] })
    } catch (cause) { setError(String((cause as Error).message ?? cause)) }
    finally { setBusy(false) }
  }
  return <section className="panel panel-wide">
    <h1>Workflows</h1>
    {error && <p className="error" role="alert">{error}</p>}
    <h2>Target profiles</h2>
    <label><input type="checkbox" checked={rolling} disabled={!!run && !terminal.has(run.state)} onChange={event => { setRolling(event.target.checked); setSelected([]) }} /> Rolling batch of stopped profiles</label>
    {rolling && <div className="form-row toolbar"><label>Parallel sessions <input className="narrow" type="number" min={1} max={10} value={parallel} onChange={event => setParallel(Number(event.target.value))}/></label><label>Warm profiles per configuration <input className="narrow" type="number" min={0} max={10} value={warmPool} onChange={event => setWarmPool(Number(event.target.value))}/></label><label>App ID (optional) <input value={rollingApp} onChange={event => setRollingApp(event.target.value)}/></label></div>}
    {profiles.map(profile => <label key={profile.id}><input type="checkbox" checked={selected.includes(profile.id)} onChange={event => setSelected(previous => event.target.checked ? [...previous, profile.id] : previous.filter(id => id !== profile.id))} /> {profile.name}</label>)}
    {!profiles.length && <p className="muted">{rolling ? 'No stopped profiles are available.' : 'Start a profile to run a workflow.'}</p>}
    <div className="form-row toolbar">
      <button className={editor === 'builder' ? '' : 'secondary'} onClick={() => setEditor('builder')}>Visual builder</button>
      <button className={editor === 'yaml' ? '' : 'secondary'} onClick={() => setEditor('yaml')}>YAML</button>
    </div>
    {editor === 'yaml' ? <>
      <label htmlFor="workflow-yaml">Workflow YAML</label>
      <input type="file" accept=".yaml,.yml" onChange={event => { const file = event.target.files?.[0]; if (file) void file.text().then(setRaw) }} />
      <textarea id="workflow-yaml" className="workflow-source" rows={12} value={raw} onChange={event => setRaw(event.target.value)}/>
    </> : <>
      <div className="sign-in-form">
        <label htmlFor="workflow-name">Workflow name</label><input id="workflow-name" value={name} onChange={event => setName(event.target.value)}/>
        <label htmlFor="workflow-package">Application package (optional)</label><input id="workflow-package" value={packageName} onChange={event => setPackageName(event.target.value)} />
        <label htmlFor="workflow-activity">Activity</label><input id="workflow-activity" value={activity} onChange={event => setActivity(event.target.value)}/>
      </div>
      {steps.map((step, index) => <div className="form-row toolbar" key={index}>
        <select aria-label={`Step ${index + 1} action`} value={step.action} onChange={event => setSteps(previous => previous.map((item, i) => i === index ? defaultStep(event.target.value) : item))}>
          {['tap', 'type', 'swipe', 'wait', 'assert'].map(action => <option key={action}>{action}</option>)}
        </select>
        {Object.entries(step).filter(([key]) => key !== 'action').map(([key, value]) => key === 'using'
          ? <select key={key} aria-label={`Step ${index + 1} locator strategy`} value={value} onChange={event => updateStep(index, key, event.target.value)}>{['id', 'accessibility id', 'xpath'].map(strategy => <option key={strategy}>{strategy}</option>)}</select>
          : <label className="inline" key={key}>{key}<input className="narrow" type={typeof value === 'number' ? 'number' : 'text'} value={value} onChange={event => updateStep(index, key, typeof value === 'number' ? Number(event.target.value) : event.target.value)}/></label>)}
        <button className="secondary" onClick={() => setSteps(previous => previous.filter((_, i) => i !== index))}>Remove step</button>
      </div>)}
      <button className="secondary" onClick={() => setSteps(previous => [...previous, defaultStep('wait')])}>Add step</button>
    </>}
    <h2>Evidence mode</h2>
    <div className="form-row toolbar">
      <select aria-label="Evidence mode" value={mode} onChange={event => setMode(event.target.value)}>{['logs-only', 'assigned-capture', 'failure-capture'].map(value => <option key={value}>{value}</option>)}</select>
      {mode === 'assigned-capture' && <select aria-label="Capture type" value={capture} onChange={event => setCapture(event.target.value)}>{['screenshots', 'video', 'screenshots+video'].map(value => <option key={value}>{value}</option>)}</select>}
      {canRun && <button disabled={busy || !selected.length || (!!run && !terminal.has(run.state))} onClick={() => void start()}>Start workflow</button>}
    </div>
    {run && <>
      <h2>Run {run.state}</h2><p className="mono">{run.run_id}</p>
      {!terminal.has(run.state) && canRun && <button className="secondary" onClick={() => void api.cancel(run.run_id).catch(cause => setError(String(cause.message ?? cause)))}>Cancel run</button>}
      <div className="table-wrap"><table><thead><tr><th>Profile</th><th>Session</th><th>Status</th></tr></thead><tbody>{run.sessions.map(session => <tr key={session.id}><td>{profiles.find(profile => profile.id === session.profile_id)?.name ?? session.profile_id}</td><td className="mono">{session.id}</td><td>{session.fleet_state && session.fleet_state !== 'done' ? session.fleet_state : session.state}{(session.attempt_number ?? 1) > 1 && ` (attempt ${session.attempt_number})`}</td></tr>)}</tbody></table></div>
      <h2>Evidence</h2>
      {artifacts.map(artifact => <div className="form-row toolbar" key={artifact.id}><span>{artifact.name}{artifact.attempt_number && ` (attempt ${artifact.attempt_number})`}</span><button className="secondary" onClick={() => void api.download(run.run_id, artifact).catch(cause => setError(String(cause.message ?? cause)))}>Download</button></div>)}
    </>}
  </section>
}
