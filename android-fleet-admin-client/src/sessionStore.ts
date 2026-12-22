import { invoke } from '@tauri-apps/api/core'

export type StoredSession = {
  tenant_id: string
  user_id: string
  refresh_token: string
}

export interface SessionStore {
  load(): Promise<StoredSession | null>
  save(value: StoredSession): Promise<void>
  clear(): Promise<void>
}

const uuidPattern = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/

function record(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

// The native layer also validates and re-encodes the stored credential; this is
// the renderer-side shape check that keeps a malformed entry from reaching the
// session lifecycle.
export function parseStoredSession(value: unknown): StoredSession {
  if (!record(value) ||
    typeof value.tenant_id !== 'string' || !uuidPattern.test(value.tenant_id) ||
    typeof value.user_id !== 'string' || !uuidPattern.test(value.user_id) ||
    typeof value.refresh_token !== 'string' || value.refresh_token === '' || value.refresh_token.length > 2048) {
    throw new Error('The stored session is not a valid session credential.')
  }
  return {
    tenant_id: value.tenant_id,
    user_id: value.user_id,
    refresh_token: value.refresh_token,
  }
}

export function nativeSessionStore(): SessionStore {
  return {
    async load() {
      let raw: string | null
      try {
        raw = await invoke<string | null>('session_credential_load')
      } catch (cause) {
        throw new Error('The stored sign-in session could not be read.', { cause })
      }
      if (raw === null || raw === undefined) return null
      let value: unknown
      try {
        value = JSON.parse(raw)
      } catch (cause) {
        throw new Error('The stored sign-in session is not valid JSON.', { cause })
      }
      return parseStoredSession(value)
    },

    async save(value) {
      try {
        await invoke('session_credential_save', { value: JSON.stringify(value) })
      } catch (cause) {
        throw new Error('The sign-in session could not be stored securely.', { cause })
      }
    },

    async clear() {
      try {
        await invoke('session_credential_clear')
      } catch (cause) {
        throw new Error('The stored sign-in session could not be cleared.', { cause })
      }
    },
  }
}