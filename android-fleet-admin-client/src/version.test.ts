import { describe, expect, it } from 'vitest'
import packageMetadata from '../package.json'
import tauriConfig from '../src-tauri/tauri.conf.json'
import { clientVersion } from './version'

describe('client release identity', () => {
  it('uses the package version at build time', () => {
    expect(clientVersion).toBe(packageMetadata.version)
  })

  it('matches the Tauri application version', () => {
    expect(clientVersion).toBe(tauriConfig.version)
  })

  it('satisfies the control-plane release identifier grammar', () => {
    expect(clientVersion).toMatch(/^[0-9A-Za-z][0-9A-Za-z._+-]{0,63}$/)
  })
})
