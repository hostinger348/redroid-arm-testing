import WebSocket from '@tauri-apps/plugin-websocket'
import type { Message } from '@tauri-apps/plugin-websocket'

import { streamOrigin } from './endpoint'
const streamPath = '/v1/events/stream'

// One durable, tenant-scoped event row from /v1/events/stream, replayed by
// sequence number on reconnect.
export type DeviceEvent = {
  seq: number
  type: string
  payload: Record<string, unknown>
  createdAt: string
}

export type StreamStatus = 'connecting' | 'connected' | 'reconnecting' | 'closed' | 'failed'

export interface EventStream {
  close(): void
}

// The control plane ends the stream with WebSocket close code 1008
// (ClosePolicyViolation) when the authorization lapses; a token that can no
// longer read events must not be retried.
const policyViolation = 1008
const normalClosure = 1000

function parseEvent(value: unknown): DeviceEvent | null {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) return null
  const record = value as Record<string, unknown>
  if (typeof record.seq !== 'number' || !Number.isSafeInteger(record.seq) || record.seq <= 0) return null
  if (typeof record.type !== 'string' || record.type === '') return null
  if (record.payload === null || typeof record.payload !== 'object' || Array.isArray(record.payload)) return null
  if (typeof record.created_at !== 'string' || record.created_at === '') return null
  return {
    seq: record.seq,
    type: record.type,
    payload: record.payload as Record<string, unknown>,
    createdAt: record.created_at,
  }
}

const backoffBaseMs = 1000
const backoffMaxMs = 30_000

/**
 * Subscribes to the tenant event stream with a bearer token. The first connect
 * replays from zero; a reconnect carries the last processed sequence so
 * events missed while disconnected are replayed in order.
 *
 * The stream reconnects with capped exponential backoff on a network drop or an
 * unexpected close. A policy-violation close (1008) or an explicit client close
 * is terminal.
 */
export function subscribeEventStream(
  token: string,
  onEvent: (event: DeviceEvent) => void | Promise<void>,
  onStatus?: (status: StreamStatus) => void,
  certificate?: string,
): EventStream {
  let socket: WebSocket | null = null
  let reconnectTimer: ReturnType<typeof setTimeout> | null = null
  let lastSeq = 0
  let attempt = 0
  let closing = false
  let generation = 0
  let unlisten: (() => void) | null = null
  let processing: Promise<void> = Promise.resolve()

  function clearTimer() {
    if (reconnectTimer !== null) {
      clearTimeout(reconnectTimer)
      reconnectTimer = null
    }
  }

  function releaseSocket() {
    generation += 1
    processing = Promise.resolve()
    unlisten?.()
    unlisten = null
    const current = socket
    socket = null
    if (current) {
      void current.disconnect().catch(() => {})
    }
  }

  function scheduleReconnect() {
    if (closing || reconnectTimer !== null) return
    releaseSocket()
    onStatus?.('reconnecting')
    const delay = Math.min(backoffMaxMs, backoffBaseMs * 2 ** attempt)
    attempt += 1
    reconnectTimer = setTimeout(() => {
      reconnectTimer = null
      void open().catch(() => scheduleReconnect())
    }, delay)
  }

  function handleMessage(message: Message | string, source: number) {
    if (closing || source !== generation) return

    // A plain string is a tungstenite stream error serialised by the plugin.
    if (typeof message === 'string') {
      scheduleReconnect()
      return
    }

    if (message.type === 'Text') {
      let event: DeviceEvent | null = null
      try {
        event = parseEvent(JSON.parse(message.data))
      } catch {
        return
      }
      if (!event) return
      // Serialize asynchronous consumers. Failed processing must not acknowledge
      // this event or any queued events; reconnect replays from the last success.
      processing = processing.then(async () => {
        if (closing || source !== generation || event.seq <= lastSeq) return
        await onEvent(event)
        if (!closing && source === generation) lastSeq = event.seq
      }).catch(() => {
        if (!closing && source === generation) scheduleReconnect()
      })
      return
    }

    if (message.type === 'Close') {
      const code = message.data?.code ?? 0
      if (code === normalClosure || code === policyViolation) {
        closing = true
        clearTimer()
        releaseSocket()
        onStatus?.(code === policyViolation ? 'failed' : 'closed')
      } else {
        scheduleReconnect()
      }
      return
    }

    // Ping/Pong/Binary frames are protocol-level and carry no tenant event.
  }

  async function open(): Promise<void> {
    if (closing) return
    const source = ++generation
    // Starting at zero also covers disconnects before the first event, and the
    // snapshot/subscribe race. Never persist this cursor across tenant sessions.
    const url = `${streamOrigin()}${streamPath}?since=${lastSeq}`
    const next = await WebSocket.connect(url, {
      headers: {
        Authorization: `Bearer ${token}`,
        ...(certificate === undefined ? {} : { 'X-ZeloDroid-Activation': certificate }),
      },
    })
    if (closing || source !== generation) {
      void next.disconnect().catch(() => {})
      return
    }
    socket = next
    attempt = 0
    unlisten = next.addListener(message => handleMessage(message, source))
    onStatus?.('connected')
  }

  onStatus?.('connecting')
  void open().catch(() => scheduleReconnect())

  return {
    close() {
      closing = true
      clearTimer()
      releaseSocket()
      onStatus?.('closed')
    },
  }
}
