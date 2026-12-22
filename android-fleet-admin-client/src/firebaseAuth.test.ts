import { describe, expect, it, vi } from 'vitest'
import { firebaseAuth } from './firebaseAuth'

describe('Firebase password authentication', () => {
  it('uses only the HTTPS password endpoint and returns the ID token without retaining Firebase refresh state', async () => {
    const fetch = vi.fn().mockResolvedValue(Response.json({ idToken: 'firebase-id-token', refreshToken: 'discarded-refresh' }))
    const auth = firebaseAuth('public-web-key', fetch)
    expect(await auth.signIn(' operator@example.test ', ' exact password ')).toBe('firebase-id-token')
    expect(fetch).toHaveBeenCalledWith(
      'https://identitytoolkit.googleapis.com/v1/accounts:signInWithPassword?key=public-web-key',
      expect.objectContaining({
        method: 'POST', maxRedirections: 0, cache: 'no-store',
        body: JSON.stringify({ email: 'operator@example.test', password: ' exact password ', returnSecureToken: true }),
      }),
    )
    expect(fetch.mock.calls[0][1].headers).not.toHaveProperty('X-ZeloDroid-Activation')
  })

  it('fails explicitly without public project configuration', async () => {
    const fetch = vi.fn()
    const auth = firebaseAuth('', fetch)
    expect(auth.configured).toBe(false)
    await expect(auth.signIn('e', 'p')).rejects.toThrow('not configured')
    expect(fetch).not.toHaveBeenCalled()
  })

  it('does not reveal Firebase response bodies or credentials in an error', async () => {
    const fetch = vi.fn().mockResolvedValue(Response.json({ error: { message: 'sensitive-server-diagnostic' } }, { status: 400 }))
    await expect(firebaseAuth('key', fetch).signIn('e', 'password')).rejects.toThrow('Sign-in failed')
  })

  it('does not mistake an MFA challenge for a completed sign-in', async () => {
    const fetch = vi.fn().mockResolvedValue(Response.json({ mfaPendingCredential: 'must-not-be-printed' }))
    await expect(firebaseAuth('key', fetch).signIn('e', 'p')).rejects.toThrow('requires MFA')
  })

  it('reports throttling safely', async () => {
    const fetch = vi.fn().mockResolvedValue(Response.json({}, { status: 429 }))
    await expect(firebaseAuth('key', fetch).signIn('e', 'p')).rejects.toThrow('Too many')
  })

  it('rejects malformed success bodies', async () => {
    for (const body of [null, [], {}, { idToken: '' }, { idToken: 'x'.repeat(16385) }]) {
      const fetch = vi.fn().mockResolvedValue(Response.json(body))
      await expect(firebaseAuth('key', fetch).signIn('e', 'p')).rejects.toThrow()
    }
  })

  it('sanitizes transport errors', async () => {
    const fetch = vi.fn().mockRejectedValue(new Error('diagnostic containing credentials'))
    await expect(firebaseAuth('key', fetch).signIn('e', 'p')).rejects.toThrow('Could not reach Firebase')
  })
})
