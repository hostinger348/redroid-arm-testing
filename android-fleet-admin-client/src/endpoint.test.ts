import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { controlPlaneOrigin, setControlPlaneOrigin, streamOrigin, validOrigin } from './endpoint'

beforeEach(() => {
  const data = new Map<string, string>()
  vi.stubGlobal('localStorage', {
    getItem: (key: string) => data.get(key) ?? null,
    setItem: (key: string, value: string) => { data.set(key, value) },
    removeItem: (key: string) => { data.delete(key) },
  })
})

afterEach(() => vi.unstubAllGlobals())

test('origin defaults to the local control plane', () => {
  expect(controlPlaneOrigin()).toBe('http://127.0.0.1:8080')
  expect(streamOrigin()).toBe('ws://127.0.0.1:8080')
})

test('override persists and maps to a websocket origin', () => {
  setControlPlaneOrigin('https://api.example.com/')
  expect(controlPlaneOrigin()).toBe('https://api.example.com')
  expect(streamOrigin()).toBe('wss://api.example.com')
  setControlPlaneOrigin('')
  expect(controlPlaneOrigin()).toBe('http://127.0.0.1:8080')
})

test('only bare http(s) origins are accepted', () => {
  expect(validOrigin('https://api.example.com')).toBe(true)
  expect(validOrigin('http://127.0.0.1:8080')).toBe(true)
  expect(validOrigin('https://api.example.com/v1')).toBe(false)
  expect(validOrigin('https://api.example.com?q=1')).toBe(false)
  expect(validOrigin('ftp://api.example.com')).toBe(false)
  expect(validOrigin('not a url')).toBe(false)
  expect(() => setControlPlaneOrigin('https://api.example.com/v1')).toThrow()
})

test('invalid stored values fall back to the default', () => {
  localStorage.setItem('zelodroid.controlPlaneOrigin', 'javascript:alert(1)')
  expect(controlPlaneOrigin()).toBe('http://127.0.0.1:8080')
})