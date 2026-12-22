import type { FormEvent } from 'react'

type SignInProps = {
  connect: (value: string) => void
  signIn: (email: string, password: string) => void
  configured: boolean
  checking: boolean
  message?: string
}

export function SignIn({ connect, signIn, configured, checking, message }: SignInProps) {
  function submitPassword(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = event.currentTarget
    const fields = new FormData(form)
    const email = String(fields.get('email') ?? '').trim()
    const password = String(fields.get('password') ?? '')
    form.reset()
    if (email && password && configured) signIn(email, password)
  }

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = event.currentTarget
    const value = String(new FormData(form).get('token') ?? '').trim()
    form.reset()
    if (value) connect(value)
  }

  return (
    <section className="panel">
      <p className="eyebrow">Control plane / Sign in</p>
      <h1>Sign in to the workspace</h1>
      {checking ? (
        <p role="status">Validating the local session…</p>
      ) : (
        <>
          <form id="password-sign-in" className="sign-in-form" onSubmit={submitPassword}>
            <label htmlFor="email">Email</label>
            <input id="email" name="email" type="email" required maxLength={254} autoComplete="username" autoFocus />
            <label htmlFor="password">Password</label>
            <input id="password" name="password" type="password" required maxLength={4096} autoComplete="current-password" />
            <button disabled={!configured}>Sign in</button>
            {!configured && <p className="muted" role="status">Firebase sign-in is not configured on this build.</p>}
            <p className="muted">Operator sign-in uses Firebase Authentication. Administrator sign-in remains blocked in this flow until desktop MFA is available. Sessions are memory-only.</p>
          </form>
          {import.meta.env.DEV && (
            <details>
              <summary>Development token sign-in</summary>
              <form id="development-sign-in" onSubmit={submit} autoComplete="off">
                <label htmlFor="token">Local control-plane access token</label>
                <div className="form-row">
                  <input
                    id="token"
                    name="token"
                    type="password"
                    required
                    maxLength={8192}
                    spellCheck={false}
                    aria-describedby="token-help"
                  />
                  <button>Use development token</button>
                </div>
                <p className="muted" id="token-help">
                  Development sign-in uses a short-lived human token from the local Firebase exchange.
                  The token is kept in memory only and is never persisted.
                </p>
              </form>
            </details>
          )}
        </>
      )}
      {message && <p className="muted" role="status">{message}</p>}
    </section>
  )
}
