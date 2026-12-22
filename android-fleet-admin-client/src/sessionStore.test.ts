import { afterEach, describe, expect, it, vi } from 'vitest'

const { invokeMock } = vi.hoisted(() => ({ invokeMock: vi.fn() }))
vi.mock('@tauri-apps/api/core', () => ({ invoke: invokeMock }))

import { nativeSessionStore, parseStoredSession } from './sessionStore'

const stored = {
  tenant_id: 'a02e6181-2da1-47c3-b98b-33926d24f982',
  user_id: '9a4af8d1-bd96-4ec7-b6ff-0a66f9634945',
  refresh_token: 'frt_8b2e6a11-4c7a-4a1c-b6fa-7c486a4e1f2d_abcdefghijklmnopqrstuvwxyz0123456789-_',
}

describe('parseStoredSession', () => {
  it('accepts the canonical snake-case credential shape', () => {
    expect(parseStoredSession({ ...stored, version: 1 })).toEqual(stored)
  })

  it('rejects malformed tenant, user and refresh fields', () => {
    for (const value of [
      null,
      {},
      { ...stored, tenant_id: 'nope' },
      { ...stored, user_id: 'not-a-uuid' },
      { ...stored, refresh_token: '' },
      { ...stored, refresh_token: 'x'.repeat(2049) },
    ]) {
      expect(() => parseStoredSession(value)).toThrow('valid session credential')
    }
  })
})

describe('nativeSessionStore', () => {
  afterEach(() => vi.resetAllMocks())

  it('returns null for a missing credential and never fabricates one', async () => {
    invokeMock.mockResolvedValueOnce(null)
    expect(await nativeSessionStore().load()).toBeNull()
    expect(invokeMock).toHaveBeenCalledWith('session_credential_load')
  })

  it('parses the native JSON payload and ignores the envelope version', async () => {
    invokeMock.mockResolvedValueOnce(JSON.stringify({ ...stored, version: 1 }))
    expect(await nativeSessionStore().load()).toEqual(stored)
  })

  it('surfaces an unreadable credential without throwing raw IPC internals', async () => {
    invokeMock.mockResolvedValueOnce('not json')
    await expect(nativeSessionStore().load()).rejects.toThrow('not valid JSON')
  })

  it('writes the credential as a single JSON string without leaking it through other fields', async () => {
    invokeMock.mockResolvedValueOnce(undefined)
    await nativeSessionStore().save(stored)
    expect(invokeMock).toHaveBeenCalledOnce()
    expect(invokeMock.mock.calls[0][0]).toBe('session_credential_save')
    expect(JSON.parse(invokeMock.mock.calls[0][1].value)).toEqual(stored)
  })

  it('clears the credential through the dedicated native command', async () => {
    invokeMock.mockResolvedValueOnce(undefined)
    await nativeSessionStore().clear()
    expect(invokeMock).toHaveBeenCalledWith('session_credential_clear')
  })
})