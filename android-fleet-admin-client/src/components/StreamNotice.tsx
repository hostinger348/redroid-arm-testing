import type { StreamStatus } from '../realtime'

export function StreamNotice({ status }: { status: StreamStatus }) {
  if (status === 'connected') return <p className="muted" role="status">Event stream connected. Showing the latest successfully fetched state.</p>
  const message = status === 'failed'
    ? 'Event stream authorization ended. Revalidate your session; live updates are unavailable.'
    : status === 'closed'
      ? 'Event stream closed. Live updates are unavailable.'
      : 'Event stream disconnected or connecting. Last known state may be stale.'
  return <p className="muted" role="status">{message} Refresh checks continue every 30 seconds.</p>
}
