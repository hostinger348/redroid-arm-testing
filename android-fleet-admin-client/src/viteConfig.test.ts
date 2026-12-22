import { describe, expect, it } from 'vitest'
import config from '../vite.config'

describe('desktop Vite watcher', () => {
  it('excludes native build outputs while keeping the strict loopback dev server', () => {
    expect(config.server).toMatchObject({
      host: '127.0.0.1', port: 1420, strictPort: true,
      watch: { ignored: ['**/src-tauri/**'] },
    })
  })
})
