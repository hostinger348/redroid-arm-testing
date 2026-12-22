// Runtime control-plane endpoint. Defaults to the local control plane; an
// operator may point the client at an approved hosted control plane. The
// override is stored locally and validated as a bare http(s) origin.
const DEFAULT_ORIGIN = 'http://127.0.0.1:8080'
const STORAGE_KEY = 'zelodroid.controlPlaneOrigin'

export function validOrigin(value: string): boolean {
  try {
    const url = new URL(value)
    return (url.protocol === 'http:' || url.protocol === 'https:') && url.host !== '' &&
      (url.pathname === '' || url.pathname === '/') && url.search === '' && url.hash === ''
  } catch {
    return false
  }
}

function store(): Pick<Storage, 'getItem' | 'setItem' | 'removeItem'> | null {
  return typeof localStorage === 'undefined' ? null : localStorage
}

export function controlPlaneOrigin(): string {
  const stored = store()?.getItem(STORAGE_KEY) ?? null
  return stored && validOrigin(stored) ? stored : DEFAULT_ORIGIN
}

export function setControlPlaneOrigin(value: string): void {
  const trimmed = value.trim().replace(/\/+$/, '')
  const target = store()
  if (!target) throw new Error('Endpoint override requires a browser environment')
  if (!trimmed) {
    target.removeItem(STORAGE_KEY)
    return
  }
  if (!validOrigin(trimmed)) throw new Error('Enter a bare http(s) origin, e.g. https://api.example.com')
  target.setItem(STORAGE_KEY, trimmed)
}

export function streamOrigin(): string {
  return controlPlaneOrigin().replace(/^http/, 'ws')
}