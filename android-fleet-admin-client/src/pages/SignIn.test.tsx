import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { SignIn } from './SignIn'

describe('SignIn', () => {
  afterEach(() => vi.unstubAllEnvs())

  it('does not expose development token entry in a production build', () => {
    vi.stubEnv('DEV', false)
    const html = renderToStaticMarkup(<SignIn connect={() => {}} signIn={() => {}} configured checking={false} />)
    expect(html).toContain('password-sign-in')
    expect(html).not.toContain('development-sign-in')
    expect(html).not.toContain('Local control-plane access token')
  })

  it('disables password sign-in explicitly when project configuration is missing', () => {
    const html = renderToStaticMarkup(<SignIn connect={() => {}} signIn={() => {}} configured={false} checking={false} />)
    expect(html).toContain('Firebase sign-in is not configured')
    expect(html).toContain('disabled')
  })

  it('removes credential inputs while authentication is in progress', () => {
    const html = renderToStaticMarkup(<SignIn connect={() => {}} signIn={() => {}} configured checking />)
    expect(html).toContain('Validating the local session')
    expect(html).not.toContain('type="password"')
  })
})
