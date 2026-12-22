import { describe, expect, it, vi } from 'vitest'
import {
  ServiceAccountError,
  parseServiceAccount,
  parseServiceAccountList,
  serviceAccountsAPI,
} from './serviceAccounts'
import type { ServiceAccountTransport } from './serviceAccounts'

const tenantID = 'a02e6181-2da1-47c3-b98b-33926d24f982'
const accountID = 'e590f6c4-47b9-45ef-a4ff-27d63d2c1e6f'
const token = 'access-token'

const account = {
  id: accountID,
  tenant_id: tenantID,
  name: 'ci-deploy',
  description: 'CI deploy key',
  scopes: ['device:read'],
  status: 'active',
  rate_limit_per_minute: 60,
  created_at: '2026-12-13T00:00:00Z',
  updated_at: '2026-12-13T01:00:00Z',
}

function transportFor(responses: Array<() => Response | Promise<Response>>) {
  const calls: Array<{ url: string; init?: RequestInit }> = []
  const fn = vi.fn(async (url: string, init?: RequestInit) => {
    calls.push({ url, init })
    const next = responses.shift()
    if (!next) throw new Error('unexpected service-account request')
    return next()
  })
  return { transport: fn as unknown as ServiceAccountTransport, calls }
}

describe('service account parsing', () => {
  it('accepts a canonical service account', () => {
    const parsed = parseServiceAccount(account)
    expect(parsed).toEqual({
      id: accountID,
      tenantID,
      name: 'ci-deploy',
      description: 'CI deploy key',
      scopes: ['device:read'],
      status: 'active',
      rateLimitPerMinute: 60,
      createdAt: account.created_at,
      updatedAt: account.updated_at,
      createdBy: undefined,
      lastUsedAt: undefined,
    })
  })

  it('rejects malformed service accounts', () => {
    for (const value of [
      null,
      {},
      { ...account, id: 'not-a-uuid' },
      { ...account, tenant_id: 'bad' },
      { ...account, name: '   ' },
      { ...account, scopes: 'device:read' },
      { ...account, status: '' },
      { ...account, rate_limit_per_minute: 'sixty' },
      { ...account, created_at: 'nope' },
    ]) {
      expect(() => parseServiceAccount(value)).toThrow(ServiceAccountError)
    }
  })

  it('parses the list envelope', () => {
    expect(parseServiceAccountList({ service_accounts: [account] })).toHaveLength(1)
    expect(() => parseServiceAccountList({ service_accounts: 'nope' })).toThrow(ServiceAccountError)
  })
})

describe('serviceAccountsAPI', () => {
  it('sends the bearer token and admin activation header and lists accounts', async () => {
    const { transport, calls } = transportFor([
      () => Response.json({ service_accounts: [account] }),
    ])
    const api = serviceAccountsAPI(transport, () => 'admin-certificate')
    const result = await api.list(token)

    expect(result).toHaveLength(1)
    expect(result[0].name).toBe('ci-deploy')
    expect(calls[0].url).toBe('http://127.0.0.1:8080/v1/auth/service-accounts')
    expect(calls[0].init?.headers).toMatchObject({
      Authorization: 'Bearer access-token',
      'X-ZeloDroid-Admin-Activation': 'admin-certificate',
    })
  })

  it('creates a service account and surfaces the one-time key', async () => {
    const { transport, calls } = transportFor([
      () => Response.json({
        service_account: { ...account, scopes: ['session:run'] },
        key: 'one-time-key',
        key_metadata: {
          id: accountID,
          service_account_id: accountID,
          created_at: account.created_at,
          expires_at: account.updated_at,
        },
      }, { status: 201 }),
    ])
    const created = await serviceAccountsAPI(transport).create(token, {
      name: ' ci-deploy ',
      scopes: ['session:run'],
    })

    expect(created.key).toBe('one-time-key')
    expect(created.serviceAccount.scopes).toEqual(['session:run'])
    expect(calls[0].init?.method).toBe('POST')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ name: 'ci-deploy', scopes: ['session:run'] })
  })

  it('maps the admin entitlement denial to an actionable error', async () => {
    const { transport } = transportFor([
      () => Response.json({ error: { code: 'admin_entitlement_required', message: 'denied' } }, { status: 403 }),
    ])
    await expect(serviceAccountsAPI(transport).list(token)).rejects.toMatchObject({
      code: 'admin_entitlement_required',
      status: 403,
    })
  })
})