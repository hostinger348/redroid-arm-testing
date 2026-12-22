import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { connectMock, makeSocket } = vi.hoisted(() => {
  const connectMock = vi.fn<(url: string, config?: unknown) => Promise<any>>()
  function makeSocket() {
    const listeners = new Set<(message: unknown) => void>()
    return {
      id: Math.floor(Math.random() * 1_000_000),
      addListener: (callback: (message: unknown) => void) => {
        listeners.add(callback)
        return () => listeners.delete(callback)
      },
      disconnect: vi.fn(async () => {}),
      emit: (message: unknown) => {
        for (const listener of listeners) listener(message)
      },
    }
  }
  return { connectMock, makeSocket }
})

vi.mock('@tauri-apps/plugin-websocket', () => ({
  default: class {
    static connect(url: string, config?: unknown) {
      return connectMock(url, config)
    }
  },
}))

import { subscribeEventStream } from './realtime'

describe('subscribeEventStream', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    connectMock.mockReset()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('carries client activation in a header, not the replay URL', async () => {
    connectMock.mockResolvedValue(makeSocket())
    subscribeEventStream('t', () => {}, undefined, 'signed-certificate')
    await vi.advanceTimersByTimeAsync(0)
    expect(connectMock.mock.calls[0]).toEqual([
      'ws://127.0.0.1:8080/v1/events/stream?since=0',
      { headers: { Authorization: 'Bearer t', 'X-ZeloDroid-Activation': 'signed-certificate' } },
    ])
  })

  it('connects with a bearer header and an explicit initial replay cursor', async () => {
    const socket = makeSocket()
    connectMock.mockResolvedValue(socket)
    subscribeEventStream('access-token', () => {}, () => {})
    await vi.waitFor(() => expect(connectMock).toHaveBeenCalledTimes(1))
    expect(connectMock.mock.calls[0][0]).toBe('ws://127.0.0.1:8080/v1/events/stream?since=0')
    expect(connectMock.mock.calls[0][1]).toMatchObject({ headers: { Authorization: 'Bearer access-token' } })
  })

  it('parses and forwards a tenant event, then advances the cursor', async () => {
    const socket = makeSocket()
    connectMock.mockResolvedValue(socket)
    const events: unknown[] = []
    subscribeEventStream('t', event => { events.push(event) }, () => {})
    await vi.waitFor(() => expect(connectMock).toHaveBeenCalledTimes(1))
    socket.emit({
      type: 'Text',
      data: JSON.stringify({
        seq: 41,
        type: 'device.started',
        payload: { device_id: 'd-1', worker_id: 'w-1' },
        created_at: '2026-12-12T00:00:00Z',
      }),
    })
    await vi.waitFor(() => expect(events).toHaveLength(1))
    expect(events[0]).toMatchObject({ seq: 41, type: 'device.started', payload: { device_id: 'd-1' } })
  })

  it('ignores malformed text without advancing the cursor', async () => {
    const socket = makeSocket()
    connectMock.mockResolvedValue(socket)
    const events: unknown[] = []
    subscribeEventStream('t', event => { events.push(event) }, () => {})
    await vi.waitFor(() => expect(connectMock).toHaveBeenCalledTimes(1))
    socket.emit({ type: 'Text', data: 'not-json' })
    socket.emit({ type: 'Text', data: JSON.stringify({ type: 'device.x', payload: {}, created_at: 'x' }) })
    expect(events).toHaveLength(0)
  })

  it('treats a policy-violation close as terminal and does not reconnect', async () => {
    const socket = makeSocket()
    connectMock.mockResolvedValue(socket)
    const statuses: string[] = []
    subscribeEventStream('t', () => {}, status => statuses.push(status))
    await vi.waitFor(() => expect(connectMock).toHaveBeenCalledTimes(1))
    socket.emit({ type: 'Close', data: { code: 1008, reason: 'stream authorization ended' } })
    expect(statuses).toContain('failed')
    await vi.advanceTimersByTimeAsync(60_000)
    expect(connectMock).toHaveBeenCalledTimes(1)
  })

  it('reconnects with the last sequence after an unexpected close', async () => {
    const first = makeSocket()
    const second = makeSocket()
    connectMock.mockResolvedValueOnce(first).mockResolvedValueOnce(second)
    const statuses: string[] = []
    subscribeEventStream('t', () => {}, status => statuses.push(status))
    await vi.waitFor(() => expect(connectMock).toHaveBeenCalledTimes(1))
    first.emit({
      type: 'Text',
      data: JSON.stringify({
        seq: 9,
        type: 'device.created',
        payload: { device_id: 'd-1', name: 'Pixel', state: 'stopped' },
        created_at: '2026-12-12T00:00:00Z',
      }),
    })
    await vi.advanceTimersByTimeAsync(0)
    first.emit({ type: 'Close', data: null })
    expect(statuses).toContain('reconnecting')
    await vi.advanceTimersByTimeAsync(1_000)
    expect(connectMock).toHaveBeenCalledTimes(2)
    expect(connectMock.mock.calls[1][0]).toBe('ws://127.0.0.1:8080/v1/events/stream?since=9')
  })

  it('stops reconnecting after close()', async () => {
    const first = makeSocket()
    connectMock.mockResolvedValueOnce(first)
    const stream = subscribeEventStream('t', () => {}, () => {})
    await vi.waitFor(() => expect(connectMock).toHaveBeenCalledTimes(1))
    stream.close()
    expect(first.disconnect).toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(60_000)
    expect(connectMock).toHaveBeenCalledTimes(1)
  })

  function event(seq: number) {
    return {
      type: 'Text',
      data: JSON.stringify({ seq, type: 'device.started', payload: { device_id: 'd-1' }, created_at: '2026-12-12T00:00:00Z' }),
    }
  }

  it('deduplicates events and never moves the cursor backwards', async () => {
    const socket = makeSocket()
    connectMock.mockResolvedValue(socket)
    const received: number[] = []
    subscribeEventStream('t', value => { received.push(value.seq) })
    await vi.advanceTimersByTimeAsync(0)
    for (const seq of [9, 9, 8, 12]) socket.emit(event(seq))
    await vi.advanceTimersByTimeAsync(0)
    expect(received).toEqual([9, 12])
    socket.emit({ type: 'Close', data: null })
    await vi.advanceTimersByTimeAsync(1000)
    expect(connectMock.mock.calls[1][0]).toContain('since=12')
  })

  it('serializes asynchronous processing before acknowledging an event', async () => {
    const socket = makeSocket()
    connectMock.mockResolvedValue(socket)
    const received: number[] = []
    let finish!: () => void
    const pending = new Promise<void>(resolve => { finish = resolve })
    subscribeEventStream('t', async value => {
      received.push(value.seq)
      if (value.seq === 3) await pending
    })
    await vi.advanceTimersByTimeAsync(0)
    socket.emit(event(3))
    socket.emit(event(4))
    await vi.advanceTimersByTimeAsync(0)
    expect(received).toEqual([3])
    finish()
    await vi.advanceTimersByTimeAsync(0)
    expect(received).toEqual([3, 4])
  })

  it('replays a failed event without acknowledging queued events', async () => {
    const first = makeSocket()
    const second = makeSocket()
    connectMock.mockResolvedValueOnce(first).mockResolvedValueOnce(second)
    const consume = vi.fn().mockResolvedValueOnce(undefined).mockRejectedValueOnce(new Error('failed')).mockResolvedValue(undefined)
    subscribeEventStream('t', consume)
    await vi.advanceTimersByTimeAsync(0)
    first.emit(event(1))
    first.emit(event(2))
    first.emit(event(3))
    await vi.advanceTimersByTimeAsync(0)
    expect(consume).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(1000)
    expect(connectMock.mock.calls[1][0]).toContain('since=1')
    second.emit(event(2))
    await vi.advanceTimersByTimeAsync(0)
    expect(consume).toHaveBeenCalledTimes(3)
  })

  it('ignores callbacks from an old socket after reconnect', async () => {
    const first = makeSocket()
    const second = makeSocket()
    connectMock.mockResolvedValueOnce(first).mockResolvedValueOnce(second)
    const consume = vi.fn()
    subscribeEventStream('t', consume)
    await vi.advanceTimersByTimeAsync(0)
    first.emit({ type: 'Close', data: null })
    first.emit('late transport error')
    await vi.advanceTimersByTimeAsync(1000)
    first.emit(event(99))
    first.emit({ type: 'Close', data: { code: 1008 } })
    second.emit(event(2))
    await vi.advanceTimersByTimeAsync(0)
    expect(consume).toHaveBeenCalledTimes(1)
    expect(consume.mock.calls[0][0].seq).toBe(2)
    expect(second.disconnect).not.toHaveBeenCalled()
  })

  it('keeps terminal authorization closure terminal despite later errors', async () => {
    const socket = makeSocket()
    connectMock.mockResolvedValue(socket)
    subscribeEventStream('t', () => {})
    await vi.advanceTimersByTimeAsync(0)
    socket.emit({ type: 'Close', data: { code: 1008 } })
    socket.emit('late error')
    socket.emit(event(5))
    await vi.advanceTimersByTimeAsync(60_000)
    expect(connectMock).toHaveBeenCalledTimes(1)
  })

  it('disconnects a pending connection if the subscription closes', async () => {
    const socket = makeSocket()
    let finish!: (value: ReturnType<typeof makeSocket>) => void
    connectMock.mockReturnValue(new Promise(resolve => { finish = resolve }))
    const statuses: string[] = []
    const stream = subscribeEventStream('t', () => {}, value => statuses.push(value))
    stream.close()
    finish(socket)
    await vi.advanceTimersByTimeAsync(0)
    expect(socket.disconnect).toHaveBeenCalledTimes(1)
    expect(statuses).toEqual(['connecting', 'closed'])
  })

  it('rejects unsafe and non-positive sequence numbers', async () => {
    const socket = makeSocket()
    connectMock.mockResolvedValue(socket)
    const consume = vi.fn()
    subscribeEventStream('t', consume)
    await vi.advanceTimersByTimeAsync(0)
    for (const seq of [0, -1, 1.5, Number.MAX_SAFE_INTEGER + 1]) socket.emit(event(seq))
    await vi.advanceTimersByTimeAsync(0)
    expect(consume).not.toHaveBeenCalled()
  })

  it('reconnects from zero if disconnected before receiving any event', async () => {
    const socket = makeSocket()
    connectMock.mockResolvedValue(socket)
    subscribeEventStream('t', () => {})
    await vi.advanceTimersByTimeAsync(0)
    socket.emit({ type: 'Close', data: null })
    await vi.advanceTimersByTimeAsync(1000)
    expect(connectMock.mock.calls[1][0]).toContain('since=0')
  })

  it('retries a synchronous consumer failure from the last successful cursor', async () => {
    const first = makeSocket()
    connectMock.mockResolvedValue(first)
    subscribeEventStream('t', () => { throw new Error('consumer failed') })
    await vi.advanceTimersByTimeAsync(0)
    first.emit(event(8))
    await vi.advanceTimersByTimeAsync(1000)
    expect(connectMock.mock.calls[1][0]).toContain('since=0')
  })

  it('caps connection-failure backoff at 30 seconds', async () => {
    connectMock.mockRejectedValue(new Error('offline'))
    const stream = subscribeEventStream('t', () => {})
    await vi.advanceTimersByTimeAsync(0)
    let calls = 1
    for (const delay of [1000, 2000, 4000, 8000, 16000, 30000, 30000]) {
      await vi.advanceTimersByTimeAsync(delay - 1)
      expect(connectMock).toHaveBeenCalledTimes(calls)
      await vi.advanceTimersByTimeAsync(1)
      expect(connectMock).toHaveBeenCalledTimes(++calls)
    }
    stream.close()
  })

  it('does not reuse a cursor or credentials in another session', async () => {
    const first = makeSocket()
    const second = makeSocket()
    connectMock.mockResolvedValueOnce(first).mockResolvedValueOnce(second)
    const stream = subscribeEventStream('tenant-a-token', () => {})
    await vi.advanceTimersByTimeAsync(0)
    first.emit(event(88))
    await vi.advanceTimersByTimeAsync(0)
    stream.close()
    subscribeEventStream('tenant-b-token', () => {})
    await vi.advanceTimersByTimeAsync(0)
    expect(connectMock.mock.calls[1]).toEqual([
      'ws://127.0.0.1:8080/v1/events/stream?since=0',
      { headers: { Authorization: 'Bearer tenant-b-token' } },
    ])
  })
})
