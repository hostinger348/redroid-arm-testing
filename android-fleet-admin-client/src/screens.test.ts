import { describe, expect, it } from 'vitest'
import { isJPEGFrame } from './screens'

function jpeg(extra = 0): Uint8Array {
  // A minimal valid JPEG envelope: SOI, a few payload bytes, EOI.
  const body = new Uint8Array(4 + extra)
  body[0] = 0xff
  body[1] = 0xd8
  body[body.length - 2] = 0xff
  body[body.length - 1] = 0xd9
  return body
}

describe('isJPEGFrame', () => {
  it('accepts a frame with SOI and EOI markers', () => {
    expect(isJPEGFrame(jpeg(20))).toBe(true)
  })

  it('rejects an empty buffer', () => {
    expect(isJPEGFrame(new Uint8Array(0))).toBe(false)
  })

  it('rejects a buffer missing the SOI marker', () => {
    const data = jpeg(20)
    data[0] = 0x00
    expect(isJPEGFrame(data)).toBe(false)
  })

  it('rejects a buffer missing the EOI marker', () => {
    const data = jpeg(20)
    data[data.length - 1] = 0x00
    expect(isJPEGFrame(data)).toBe(false)
  })
})