import { controlPlaneOrigin } from './endpoint'
import { fetch as nativeFetch } from '@tauri-apps/plugin-http'

export type WorkflowSession = { id: string; profile_id: string; state: string; evidence_mode: string; fleet_state?: string; attempt_number?: number }
export type WorkflowRun = { run_id: string; state: string; sessions: WorkflowSession[] }
export type WorkflowArtifact = { id: string; session_id?: string; name: string; content_type: string; size_bytes: number; attempt_number?: number }

export function workflowAPI(token: string, certificate: string) {
  async function request(path: string, method = 'GET', body?: unknown) {
    const response = await nativeFetch(`${controlPlaneOrigin()}/v1${path}`, {
      method,
      headers: {
        Authorization: `Bearer ${token}`, 'X-ZeloDroid-Activation': certificate,
        ...(body === undefined ? {} : { 'Content-Type': 'application/json' }),
      },
      body: body === undefined ? undefined : JSON.stringify(body),
      maxRedirections: 0, connectTimeout: 5000, cache: 'no-store', signal: AbortSignal.timeout(30_000),
    })
    if (!response.ok) {
      const error = await response.json()
      throw new Error(error?.error?.message ?? `Workflow request failed (${response.status}).`)
    }
    return response
  }
  return {
    async run(workflow: string, profiles: string[], mode: string, capture: string, rolling?: { parallel: number; warm_pool: number; app_id?: string }) {
      return (await (await request(rolling ? '/fleets/run' : '/tests/run', 'POST', { workflow_yaml: workflow, profiles, evidence_mode: mode, capture, ...(rolling ? { rolling: true, ...rolling } : {}) })).json()) as { run_id: string }
    },
    async status(id: string) { return (await (await request(`/tests/runs/${encodeURIComponent(id)}`)).json()) as WorkflowRun },
    async cancel(id: string) { await request(`/tests/runs/${encodeURIComponent(id)}`, 'DELETE') },
    async artifacts(id: string) { return ((await (await request(`/runs/${encodeURIComponent(id)}/artifacts`)).json()) as { artifacts: WorkflowArtifact[] }).artifacts },
    async download(id: string, artifact: WorkflowArtifact) {
      const response = await request(`/runs/${encodeURIComponent(id)}/artifacts/${encodeURIComponent(artifact.id)}`)
      const object = URL.createObjectURL(await response.blob())
      const anchor = document.createElement('a')
      anchor.href = object
      const attempt = (artifact.attempt_number ?? 1) > 1 ? `attempt-${artifact.attempt_number}-` : ''
      anchor.download = `${artifact.session_id ?? id}-${attempt}${artifact.name}`
      anchor.click()
      setTimeout(() => URL.revokeObjectURL(object), 1000)
    },
  }
}
