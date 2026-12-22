import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { StreamNotice } from './StreamNotice'

describe('StreamNotice', () => {
  it('does not claim live state while reconnecting', () => {
    const html = renderToStaticMarkup(<StreamNotice status="reconnecting" />)
    expect(html).toContain('Last known state may be stale')
    expect(html).toContain('30 seconds')
    expect(html).toContain('role="status"')
  })

  it('distinguishes terminal authorization failure from a network drop', () => {
    const html = renderToStaticMarkup(<StreamNotice status="failed" />)
    expect(html).toContain('authorization ended')
    expect(html).toContain('Revalidate your session')
  })

  it('describes a connection without claiming a successful snapshot fetch', () => {
    const html = renderToStaticMarkup(<StreamNotice status="connected" />)
    expect(html).toContain('latest successfully fetched state')
    expect(html).not.toContain('Last known state may be stale')
  })
})
