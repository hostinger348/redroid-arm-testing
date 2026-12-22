import { controlPlaneOrigin } from './endpoint'

// A screen frame is now one PNG returned by the control plane's frame endpoint;
// the worker captures it with adb screencap. isJPEGFrame stays exported because
// older builds and tests still reference the JPEG envelope.
export function isJPEGFrame(data: Uint8Array): boolean {
  return data.length >= 4 &&
    data[0] === 0xff && data[1] === 0xd8 &&
    data[data.length - 2] === 0xff && data[data.length - 1] === 0xd9
}

export function isPNGFrame(data: Uint8Array): boolean {
  const signature = [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]
  return data.length >= 8 && signature.every((byte, index) => data[index] === byte)
}

export type ScreenStatus = 'connecting' | 'connected' | 'reconnecting' | 'closed' | 'failed'

export interface ScreenStream {
  close(): void
}

export interface ScreenStreamOptions {
  deviceID: string
  token: string
  certificate?: string
  onFrame: (frame: Blob) => void
  onStatus?: (status: ScreenStatus) => void
}

export type ScreenInput =
  | { type: 'tap'; x: number; y: number }
  | { type: 'swipe'; x1: number; y1: number; x2: number; y2: number; duration_ms?: number }
  | { type: 'text'; text: string }
  | { type: 'key'; keycode: number }

export interface ScreenInputOptions {
  deviceID: string
  token: string
  certificate?: string
}

function headers(options: ScreenInputOptions): Record<string, string> {
  return {
    Authorization: `Bearer ${options.token}`,
    ...(options.certificate === undefined ? {} : { 'X-ZeloDroid-Activation': options.certificate }),
  }
}

// sendScreenInput forwards one tap/swipe/text/key action through the control
// plane to the worker that holds the device lease.
export async function sendScreenInput(options: ScreenInputOptions, input: ScreenInput): Promise<void> {
  const response = await fetch(`${controlPlaneOrigin()}/v1/devices/${encodeURIComponent(options.deviceID)}/input`, {
    method: 'POST',
    headers: { ...headers(options), 'Content-Type': 'application/json' },
    body: JSON.stringify(input),
  })
  if (!response.ok) {
    throw new Error(`input failed with status ${response.status}`)
  }
}

// connectScreenStream polls the control plane's frame endpoint and renders each
// PNG. A frame command travels through the worker's command channel, so no
// inbound connection to the worker is required.
export function connectScreenStream(options: ScreenStreamOptions): ScreenStream {
  let closed = false
  let timer: ReturnType<typeof setTimeout> | null = null
  let failures = 0
  let announcedConnected = false

  function schedule(delay: number) {
    if (closed) return
    timer = setTimeout(() => { void poll() }, delay)
  }

  async function poll(): Promise<void> {
    if (closed) return
    try {
      const response = await fetch(
        `${controlPlaneOrigin()}/v1/devices/${encodeURIComponent(options.deviceID)}/screen/frame`,
        { headers: headers(options) },
      )
      if (!response.ok) {
        throw new Error(`frame failed with status ${response.status}`)
      }
      const payload = await response.json() as { image?: string }
      if (typeof payload.image !== 'string') {
        throw new Error('frame response has no image')
      }
      const bytes = base64Bytes(payload.image)
      if (!isPNGFrame(bytes)) {
        throw new Error('frame is not a PNG')
      }
      failures = 0
      if (!announcedConnected) {
        announcedConnected = true
        options.onStatus?.('connected')
      }
      const frameBuffer = new ArrayBuffer(bytes.length)
      new Uint8Array(frameBuffer).set(bytes)
      options.onFrame(new Blob([frameBuffer], { type: 'image/png' }))
      schedule(700)
    } catch {
      failures += 1
      announcedConnected = false
      options.onStatus?.(failures >= 6 ? 'failed' : failures >= 2 ? 'reconnecting' : 'connecting')
      schedule(Math.min(5000, 500 * 2 ** failures))
    }
  }

  options.onStatus?.('connecting')
  void poll()

  return {
    close() {
      closed = true
      if (timer !== null) {
        clearTimeout(timer)
        timer = null
      }
      options.onStatus?.('closed')
    },
  }
}

function base64Bytes(encoded: string): Uint8Array {
  const binary = atob(encoded)
  const bytes = new Uint8Array(binary.length)
  for (let index = 0; index < binary.length; index += 1) {
    bytes[index] = binary.charCodeAt(index)
  }
  return bytes
}