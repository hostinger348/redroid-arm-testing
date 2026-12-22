import { useEffect, useRef, useState } from 'react'
import type { MouseEvent } from 'react'
import { connectScreenStream, sendScreenInput } from '../screens'
import type { ScreenStatus, ScreenStream, ScreenStreamOptions } from '../screens'

type StreamFactory = (options: ScreenStreamOptions) => ScreenStream

export function ScreenViewer({ deviceID, token, certificate, streamFactory = connectScreenStream }: {
  deviceID: string
  token: string
  certificate?: string
  streamFactory?: StreamFactory
}) {
  const [status, setStatus] = useState<ScreenStatus>('connecting')
  const [frameURL, setFrameURL] = useState<string | null>(null)
  const frameURLRef = useRef<string | null>(null)

  useEffect(() => {
    const stream = streamFactory({
      deviceID,
      token,
      certificate,
      onFrame(frame) {
        const url = URL.createObjectURL(frame)
        const previous = frameURLRef.current
        frameURLRef.current = url
        if (previous) URL.revokeObjectURL(previous)
        setFrameURL(url)
      },
      onStatus: setStatus,
    })
    return () => {
      stream.close()
      if (frameURLRef.current) {
        URL.revokeObjectURL(frameURLRef.current)
        frameURLRef.current = null
      }
    }
  }, [deviceID, token, certificate, streamFactory])

  const heading = frameURL
    ? 'Live screen'
    : status === 'failed'
      ? 'Screen stream unavailable'
      : status === 'closed'
        ? 'Screen stream closed'
        : 'Waiting for the worker screen relay'

  function sendTap(event: MouseEvent<HTMLImageElement>) {
    const image = event.currentTarget
    const rect = image.getBoundingClientRect()
    if (rect.width === 0 || rect.height === 0) return
    const x = Math.round(((event.clientX - rect.left) * image.naturalWidth) / rect.width)
    const y = Math.round(((event.clientY - rect.top) * image.naturalHeight) / rect.height)
    void sendScreenInput({ deviceID, token, certificate }, { type: 'tap', x, y }).catch(() => undefined)
  }

  const detail = frameURL
    ? 'Rendering frames relayed by the worker agent (MJPEG).'
    : status === 'failed'
      ? 'The control plane could not relay frames. A running worker with a provisioned Redroid runtime is required (Phase 5).'
      : 'No frame has arrived yet. The worker agent relays frames once the device is running on a provisioned worker.'

  return (
    <section className="panel" data-testid="screen-viewer">
      <p className="eyebrow">Control plane / Devices / Screen</p>
      <h2>{heading}</h2>
      {frameURL ? (
        <img src={frameURL} alt="Device screen" onClick={sendTap}
          style={{ maxWidth: '100%', border: '1px solid var(--border, #333)', cursor: 'crosshair' }} />
      ) : (
        <div className="screen-placeholder muted" role="status">{status === 'connecting' || status === 'reconnecting' ? 'Connecting…' : 'No frame'}</div>
      )}
      <p className="muted">{detail}</p>
    </section>
  )
}