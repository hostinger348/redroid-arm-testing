import { controlPlaneOrigin } from './endpoint'
import { fetch as nativeFetch } from '@tauri-apps/plugin-http'

export type CustomApp = {
  id: string
  package_name: string
  display_name: string
  version: string
  min_android_sdk: number
  file_size_bytes: number
  file_sha256: string
  signature_sha256: string
  signature_mismatch: boolean
}

export type CatalogApp = {
  app_id: string
  display_name: string
  category: string
  version?: string
  available: boolean
}

export type InstalledApp = {
  package_name: string
  version?: string
  source: 'custom_upload' | 'catalog' | 'unknown'
  installed_at?: string
}

type Command = { command_id: string; state: string; error?: string }

export function appsAPI(token: string, certificate: string, transport = nativeFetch) {
  async function request<T>(path: string, method = 'GET', body?: BodyInit, contentType?: string): Promise<T> {
    const response = await transport(`${controlPlaneOrigin()}/v1${path}`, {
      method,
      headers: {
        Authorization: `Bearer ${token}`,
        'X-ZeloDroid-Activation': certificate,
        Accept: 'application/json',
        ...(contentType ? { 'Content-Type': contentType } : {}),
      },
      body,
      cache: 'no-store',
      connectTimeout: 5000,
      maxRedirections: 0,
      signal: AbortSignal.timeout(30_000),
    })
    const result = await response.json()
    if (!response.ok) throw new Error(result?.error?.message ?? `App request failed (HTTP ${response.status}).`)
    return result as T
  }
  const devicePath = (deviceID: string) => `/devices/${encodeURIComponent(deviceID)}/apps`
  return {
    async catalog() { return (await request<{ apps: CatalogApp[] }>('/apps')).apps },
    async library() { return (await request<{ apps: CustomApp[] }>('/apps/custom')).apps },
    async upload(file: File) {
      const bytes = await file.arrayBuffer()
      return (await request<{ app: CustomApp }>('/apps/custom', 'POST', bytes, 'application/vnd.android.package-archive')).app
    },
    async preview(file: File) {
      return (await request<{ app: Omit<CustomApp, 'id' | 'signature_mismatch'> }>('/apps/custom/preview', 'POST', await file.arrayBuffer(), 'application/vnd.android.package-archive')).app
    },
    async delete(appID: string) { await request(`/apps/custom/${encodeURIComponent(appID)}`, 'DELETE') },
    async installed(deviceID: string) { return (await request<{ apps: InstalledApp[] }>(devicePath(deviceID))).apps },
    async install(deviceID: string, appID: string) {
      return request<Command>(`${devicePath(deviceID)}/install`, 'POST', JSON.stringify({ app_id: appID }), 'application/json')
    },
    async uninstall(deviceID: string, packageName: string) {
      return request<Command>(`${devicePath(deviceID)}/${encodeURIComponent(packageName)}`, 'DELETE')
    },
    async wait(deviceID: string, commandID: string) {
      const deadline = Date.now() + 60_000
      while (Date.now() < deadline) {
        const command = await request<Command>(`${devicePath(deviceID)}/commands/${encodeURIComponent(commandID)}`)
        if (command.state === 'succeeded') return
        if (command.state === 'failed' || command.state === 'expired') throw new Error(command.error ?? 'App operation failed.')
        await new Promise(resolve => setTimeout(resolve, 500))
      }
      throw new Error('App operation is still pending. Refresh the installed apps list to check its result.')
    },
  }
}
