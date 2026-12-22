// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import type { Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ScreenViewer } from './ScreenViewer'
import type { ScreenStatus, ScreenStream, ScreenStreamOptions } from '../screens'

describe('ScreenViewer', () => {
  let container: HTMLDivElement
  let root: Root
  let captured: { onFrame?: (frame: Blob) => void; onStatus?: (status: ScreenStatus) => void }

  beforeEach(() => {
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    URL.createObjectURL = vi.fn(() => 'blob:frame-1') as unknown as typeof URL.createObjectURL
    URL.revokeObjectURL = vi.fn() as unknown as typeof URL.revokeObjectURL
    container = document.createElement('div')
    document.body.append(container)
    root = createRoot(container)
    captured = {}
  })

  afterEach(async () => {
    await act(async () => root.unmount())
    container.remove()
    vi.unstubAllGlobals()
  })

  function render() {
    const streamFactory = vi.fn((options: ScreenStreamOptions): ScreenStream => {
      captured.onFrame = options.onFrame
      captured.onStatus = options.onStatus
      return { close: vi.fn() }
    })
    act(() => {
      root.render(
        <ScreenViewer
          deviceID="00000000-0000-0000-0000-000000000001"
          token="access-token"
          certificate="client.certificate.test"
          streamFactory={streamFactory}
        />,
      )
    })
    return streamFactory
  }

  it('shows the waiting state before any frame arrives', () => {
    render()
    expect(container.textContent).toContain('Waiting for the worker screen relay')
  })

  it('renders a live image once a JPEG frame arrives', () => {
    render()
    act(() => {
      captured.onFrame?.(new Blob([new Uint8Array([0xff, 0xd8, 0xff, 0xd9])], { type: 'image/jpeg' }))
    })
    expect(container.textContent).toContain('Live screen')
    expect(container.querySelector('img')?.src).toBe('blob:frame-1')
  })

  it('shows an honest failure when the stream is unavailable', () => {
    render()
    act(() => {
      captured.onStatus?.('failed')
    })
    expect(container.textContent).toContain('Screen stream unavailable')
  })
})