import { fetch as nativeFetch } from '@tauri-apps/plugin-http'

import { controlPlaneOrigin } from './endpoint'

export type Role = 'admin' | 'tester' | 'viewer'
export type UserSession = {
  userID: string
  email: string
  displayName: string
  tenantID: string
  role: Role
  scopes: string[]
}

export class SessionError extends Error {
  constructor(message: string, readonly rejected = false) {
    super(message)
  }
}

function record(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

export function parseSession(value: unknown): UserSession {
  if (!record(value) || value.kind !== 'user' || !record(value.user) ||
    typeof value.user.id !== 'string' || value.user.id === '' ||
    typeof value.user.email !== 'string' || typeof value.user.display_name !== 'string' ||
    typeof value.tenant_id !== 'string' || value.tenant_id === '' ||
    (value.role !== 'admin' && value.role !== 'tester' && value.role !== 'viewer') ||
    !Array.isArray(value.scopes) || !value.scopes.every(scope => typeof scope === 'string')) {
    throw new SessionError('The control plane did not return a valid human session.', true)
  }
  return {
    userID: value.user.id,
    email: value.user.email,
    displayName: value.user.display_name,
    tenantID: value.tenant_id,
    role: value.role,
    scopes: value.scopes,
  }
}

export interface SessionAPI {
  me(token: string, certificate?: string): Promise<UserSession>
  exchange(idToken: string, tenantID: string, certificate: string, mfaCode?: string): Promise<SessionTokens>
  rotate(refreshToken: string, certificate: string): Promise<SessionTokens>
  logout(token: string, refreshToken?: string): Promise<void>
}

export type SessionTokens = {
  accessToken: string
  refreshToken: string
  expiresAt: number
}

export function parseSessionTokens(value: unknown, requestedAt: number): SessionTokens {
  if (!record(value) || value.token_type !== 'Bearer' ||
    typeof value.access_token !== 'string' || !value.access_token || value.access_token.length > 8192 ||
    typeof value.refresh_token !== 'string' || !value.refresh_token || value.refresh_token.length > 2048 ||
    typeof value.expires_in !== 'number' || !Number.isSafeInteger(value.expires_in) || value.expires_in <= 0) {
    throw new SessionError('The control plane returned an invalid session.', true)
  }
  const expiresAt = requestedAt + value.expires_in * 1000
  if (!Number.isSafeInteger(expiresAt) || expiresAt <= Date.now()) {
    throw new SessionError('The returned session has already expired.', true)
  }
  return { accessToken: value.access_token, refreshToken: value.refresh_token, expiresAt }
}

export function controlPlane(transport: typeof nativeFetch = nativeFetch): SessionAPI {
  async function request(path: string, method: 'GET' | 'POST', token?: string, certificate?: string, body?: unknown) {
    let response: Response
    try {
      response = await transport(`${controlPlaneOrigin()}${path}`, {
        method,
        headers: {
          Accept: 'application/json',
          ...(token ? { Authorization: `Bearer ${token}` } : {}),
          ...(certificate === undefined ? {} : { 'X-ZeloDroid-Activation': certificate }),
          ...(body === undefined ? {} : { 'Content-Type': 'application/json' }),
        },
        body: body === undefined ? undefined : JSON.stringify(body),
        cache: 'no-store',
        maxRedirections: 0,
        connectTimeout: 5000,
        signal: AbortSignal.timeout(8000),
      })
    } catch {
      throw new SessionError(`Could not reach the control plane at ${controlPlaneOrigin()}.`)
    }
    if (response.status === 401 || response.status === 403) {
      throw new SessionError('This session has expired, been revoked, or no longer has tenant access.', true)
    }
    if (!response.ok) {
      throw new SessionError('The local control plane could not complete the request.')
    }
    return response
  }
  return {
    async me(token, certificate) {
      const response = await request('/v1/auth/me', 'GET', token, certificate)
      return parseSession(await response.json())
    },
    async exchange(idToken, tenantID, certificate, mfaCode) {
      const startedAt = Date.now()
      const response = await request('/v1/auth/firebase/exchange', 'POST', undefined, certificate, {
        id_token: idToken, tenant_id: tenantID, ...(mfaCode ? { mfa_code: mfaCode } : {}),
      })
      return parseSessionTokens(await response.json(), startedAt)
    },
    async rotate(refreshToken, certificate) {
      const startedAt = Date.now()
      try {
        const response = await request('/v1/auth/refresh', 'POST', undefined, certificate, { refresh_token: refreshToken })
        return parseSessionTokens(await response.json(), startedAt)
      } catch (error) {
        // Preserve the failure class: an invalid refresh credential (401/403) is
        // terminal and may clear the stored session, while a network or server
        // outage must not be retried against a possibly consumed single-use token.
        const rejected = error instanceof SessionError ? error.rejected : true
        throw new SessionError('Session renewal could not be confirmed. Sign in again.', rejected)
      }
    },
    async logout(token, refreshToken) {
      await request('/v1/auth/logout', 'POST', token, undefined,
        refreshToken === undefined ? undefined : { refresh_token: refreshToken })
    },
  }
}
