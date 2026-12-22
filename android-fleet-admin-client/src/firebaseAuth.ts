import { fetch as nativeFetch } from '@tauri-apps/plugin-http'
import { SessionError } from './controlPlane'

export interface FirebaseAuth {
  configured: boolean
  signIn(email: string, password: string): Promise<string>
}

// Only the public Firebase Web API key belongs in VITE_ configuration.
// No Firebase SDK persistence, refresh token storage or account creation here.
export function firebaseAuth(
  apiKey: string = import.meta.env.VITE_FIREBASE_API_KEY ?? '',
  transport: typeof nativeFetch = nativeFetch,
): FirebaseAuth {
  return {
    configured: apiKey.trim() !== '',
    async signIn(email, password) {
      if (!apiKey.trim()) throw new SessionError('Firebase sign-in is not configured on this build.')
      let response: Response
      try {
        response = await transport(`https://identitytoolkit.googleapis.com/v1/accounts:signInWithPassword?key=${encodeURIComponent(apiKey)}`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
          body: JSON.stringify({ email: email.trim(), password, returnSecureToken: true }),
          cache: 'no-store',
          maxRedirections: 0,
          connectTimeout: 5000,
          signal: AbortSignal.timeout(15_000),
        })
      } catch {
        throw new SessionError('Could not reach Firebase Authentication. Check your connection.')
      }
      let body: Record<string, unknown>
      try {
        const value: unknown = await response.json()
        if (!value || typeof value !== 'object' || Array.isArray(value)) throw new Error()
        body = value as Record<string, unknown>
      } catch {
        throw new SessionError('Firebase returned an unexpected sign-in response.')
      }
      if ('mfaPendingCredential' in body) {
        throw new SessionError('This account requires MFA. Desktop MFA is not available yet; sign-in has not completed.', true)
      }
      if (!response.ok) {
        throw new SessionError(response.status === 429
          ? 'Too many sign-in attempts. Wait before trying again.'
          : 'Sign-in failed. Check your credentials and whether password sign-in is enabled.', true)
      }
      if (typeof body.idToken !== 'string' || !body.idToken || body.idToken.length > 16384) {
        throw new SessionError('Firebase did not return a valid identity token.', true)
      }
      return body.idToken
    },
  }
}
