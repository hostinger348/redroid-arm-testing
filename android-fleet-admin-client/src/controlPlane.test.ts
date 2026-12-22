import { describe, expect, it, vi } from 'vitest'
import { controlPlane, parseSession, parseSessionTokens, SessionError } from './controlPlane'

const me = {
  kind: 'user',
  tenant_id: 'a02e6181-2da1-47c3-b98b-33926d24f982',
  role: 'viewer',
  scopes: ['device:read'],
  user: { id: '9a4af8d1-bd96-4ec7-b6ff-0a66f9634945', email: 'operator@example.test', display_name: 'Operator' },
}

describe('local desktop session', () => {
  it('exchanges a Firebase ID token for the activated tenant without sending a password to the control plane', async () => {
    const fetch = vi.fn().mockResolvedValue(Response.json({
      access_token: 'a', refresh_token: 'r', token_type: 'Bearer', expires_in: 900,
    }))
    const result = await controlPlane(fetch).exchange('firebase-id', me.tenant_id, 'certificate')
    expect(result).toMatchObject({ accessToken: 'a', refreshToken: 'r' })
    expect(fetch).toHaveBeenCalledWith('http://127.0.0.1:8080/v1/auth/firebase/exchange', expect.objectContaining({
      method: 'POST',
      body: JSON.stringify({ id_token: 'firebase-id', tenant_id: me.tenant_id }),
      headers: { Accept: 'application/json', 'Content-Type': 'application/json', 'X-ZeloDroid-Activation': 'certificate' },
    }))
  })

  it('forwards an optional authenticator code as mfa_code', async () => {
    const fetch = vi.fn().mockResolvedValue(Response.json({
      access_token: 'a', refresh_token: 'r', token_type: 'Bearer', expires_in: 900,
    }))
    await controlPlane(fetch).exchange('firebase-id', me.tenant_id, 'certificate', '123456')
    expect(fetch).toHaveBeenCalledWith('http://127.0.0.1:8080/v1/auth/firebase/exchange', expect.objectContaining({
      body: JSON.stringify({ id_token: 'firebase-id', tenant_id: me.tenant_id, mfa_code: '123456' }),
    }))
  })

  it('rotates exactly once and preserves the failure class without inviting a retry', async () => {
    const outage = vi.fn().mockResolvedValue(new Response(null, { status: 503 }))
    // A server outage must not be retried (the token may be consumed), but it
    // must also not be treated as an invalid credential that clears the store.
    await expect(controlPlane(outage).rotate('single-use-refresh', 'certificate')).rejects.toMatchObject({ rejected: false })
    expect(outage).toHaveBeenCalledTimes(1)
    // An invalid refresh credential is terminal and must clear the store.
    const denied = vi.fn().mockResolvedValue(new Response(null, { status: 401 }))
    await expect(controlPlane(denied).rotate('single-use-refresh', 'certificate')).rejects.toMatchObject({ rejected: true })
    expect(denied).toHaveBeenCalledTimes(1)
  })

  it('rotates with the refresh token in the body and no access-token requirement', async () => {
    const fetch = vi.fn().mockResolvedValue(Response.json({
      access_token: 'a2', refresh_token: 'r2', token_type: 'Bearer', expires_in: 900,
    }))
    await controlPlane(fetch).rotate('r1', 'certificate')
    expect(fetch).toHaveBeenCalledWith('http://127.0.0.1:8080/v1/auth/refresh', expect.objectContaining({
      body: JSON.stringify({ refresh_token: 'r1' }),
      headers: { Accept: 'application/json', 'Content-Type': 'application/json', 'X-ZeloDroid-Activation': 'certificate' },
    }))
  })

  it('includes the current refresh token for explicit family revocation at logout', async () => {
    const fetch = vi.fn().mockResolvedValue(new Response(null, { status: 204 }))
    await controlPlane(fetch).logout('access', 'refresh')
    expect(fetch.mock.calls[0][1].body).toBe(JSON.stringify({ refresh_token: 'refresh' }))
  })

  it('rejects malformed or already-expired session results', () => {
    const valid = { access_token: 'a', refresh_token: 'r', token_type: 'Bearer', expires_in: 900 }
    for (const body of [null, {}, { ...valid, refresh_token: '' }, { ...valid, expires_in: 0 }, { ...valid, expires_in: 1.2 }]) {
      expect(() => parseSessionTokens(body, Date.now())).toThrow(SessionError)
    }
    expect(() => parseSessionTokens(valid, Date.now() - 901_000)).toThrow(SessionError)
  })
  it('sends the activation certificate only in a header for desktop user validation', async () => {
    const fetch = vi.fn().mockResolvedValue(Response.json(me))
    await controlPlane(fetch).me('test-token', 'signed-certificate')
    expect(fetch).toHaveBeenCalledWith('http://127.0.0.1:8080/v1/auth/me', expect.objectContaining({
      headers: expect.objectContaining({ 'X-ZeloDroid-Activation': 'signed-certificate' }),
    }))
  })
  it('takes the effective role and scopes from the control plane', async () => {
    const fetch = vi.fn().mockResolvedValue(Response.json(me))
    const session = await controlPlane(fetch).me('test-token')
    expect(session).toMatchObject({ role: 'viewer', scopes: ['device:read'], tenantID: me.tenant_id })
    expect(fetch).toHaveBeenCalledWith('http://127.0.0.1:8080/v1/auth/me', expect.objectContaining({
      method: 'GET', headers: { Authorization: 'Bearer test-token', Accept: 'application/json' }, maxRedirections: 0,
    }))
  })

  it('rejects service accounts, unrecognized roles, missing tenant and malformed scopes', () => {
    for (const value of [
      { ...me, kind: 'service_account' },
      { ...me, role: 'owner' },
      { ...me, tenant_id: '' },
      { ...me, scopes: [1] },
    ]) {
      expect(() => parseSession(value)).toThrow(SessionError)
    }
  })

  it('distinguishes revoked or denied sessions from backend outages', async () => {
    for (const status of [401, 403, 503]) {
      const fetch = vi.fn().mockResolvedValue(new Response(null, { status }))
      await expect(controlPlane(fetch).me('test-token')).rejects.toMatchObject({ rejected: status !== 503 })
    }
    const offline = vi.fn().mockRejectedValue(new Error('loopback connection refused'))
    await expect(controlPlane(offline).me('test-token')).rejects.toMatchObject({ rejected: false })
  })

  it('revokes the access session through the real logout contract', async () => {
    const fetch = vi.fn().mockResolvedValue(new Response(null, { status: 204 }))
    await expect(controlPlane(fetch).logout('test-token')).resolves.toBeUndefined()
    expect(fetch).toHaveBeenCalledWith('http://127.0.0.1:8080/v1/auth/logout', expect.objectContaining({
      method: 'POST', headers: { Authorization: 'Bearer test-token', Accept: 'application/json' }, maxRedirections: 0,
    }))
  })
})
