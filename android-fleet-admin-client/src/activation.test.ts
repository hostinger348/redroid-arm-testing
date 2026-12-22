import { describe, expect, it, vi } from 'vitest'
import {
  ActivationError,
  activationAPI,
  clientProduct,
  createMachineProof,
  parseLicense,
  parseStoredActivation,
  serializeStoredActivation,
  validActivationKey,
  verificationDisposition,
} from './activation'
import type { ActivationTransport, MachineIdentity, MachineProofRequest } from './activation'
import { clientVersion } from './version'

const tenantID = 'a02e6181-2da1-47c3-b98b-33926d24f982'
const challengeID = '517c23d1-10f8-4c1a-9a1d-11b65f5d1f1f'
const publicKey = 'A'.repeat(87)
const signature = 'B'.repeat(86)
const certificate = 'eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJtYWNoaW5lIn0.c2lnbmF0dXJl'
const license = {
  id: 'e590f6c4-47b9-45ef-a4ff-27d63d2c1e6f',
  tenant_id: tenantID,
  customer_firebase_uid: 'firebase-user',
  product: clientProduct,
  environment: 'staging',
  status: 'issued',
  revision: 1,
  expires_at: '2027-01-01T00:00:00Z',
  limits: { max_profiles: 2 },
  source: 'control-plane',
  machine_id: 'f'.repeat(64),
  machine_binding_id: '89ba5e7b-1f2e-43e0-8c42-7f468bc7f9f0',
  machine_transferred: false,
}

function identity(proofs: { last?: MachineProofRequest } = {}): MachineIdentity {
  return {
    publicKey: async () => publicKey,
    prove: async request => {
      proofs.last = request
      return signature
    },
  }
}

function activationTransport(responses: Array<() => Response | Promise<Response>>) {
  const calls: Array<{ url: string; init?: RequestInit }> = []
  const transport = vi.fn(async (url: string, init?: RequestInit) => {
    calls.push({ url, init })
    const next = responses.shift()
    if (!next) throw new Error('unexpected activation request')
    return next()
  })
  return { transport: transport as unknown as ActivationTransport, calls }
}

describe('activation proof protocol', () => {
  it('delegates canonical message construction to the native identity', async () => {
    const proofs: { last?: MachineProofRequest } = {}
    const proof = await createMachineProof(identity(proofs), 'activate', clientProduct, clientVersion, challengeID, 'credential')
    expect(proof).toEqual({ challenge_id: challengeID, machine_public_key: publicKey, signature })
    expect(proofs.last).toEqual({
      operation: 'activate',
      product: clientProduct,
      client_version: clientVersion,
      challenge_id: challengeID,
      credential: 'credential',
    })
    expect(proofs.last).not.toHaveProperty('message')
  })

  it('rejects malformed machine keys and signatures before contacting the backend', async () => {
    await expect(createMachineProof({ ...identity(), publicKey: async () => 'short' }, 'activate', clientProduct, '', challengeID, 'credential'))
      .rejects.toMatchObject({ code: 'invalid_machine_proof' })
    await expect(createMachineProof({ ...identity(), prove: async () => 'bad signature' }, 'activate', clientProduct, '', challengeID, 'credential'))
      .rejects.toMatchObject({ code: 'invalid_machine_proof' })
  })

  it('reports a native proof failure separately from a malformed proof', async () => {
    await expect(createMachineProof({
      ...identity(),
      prove: async () => {
        throw new Error('protected identity unavailable')
      },
    }, 'activate', clientProduct, clientVersion, challengeID, 'credential'))
      .rejects.toMatchObject({ code: 'machine_identity_unavailable' })
  })
})

describe('activation transport', () => {
  it('activates with the current client release and returns the signed entitlement', async () => {
    const { transport, calls } = activationTransport([
      () => Response.json({ challenge_id: challengeID, expires_at: '2026-12-12T12:00:00Z' }),
      () => Response.json({ license, certificate }),
    ])
    const proofs: { last?: MachineProofRequest } = {}
    const result = await activationAPI(transport).activate('  ' + 'k'.repeat(43) + '  ', identity(proofs))

    expect(result).toMatchObject({
      certificate,
      license: { id: license.id, tenantID, product: clientProduct, status: 'issued', machineTransferred: false },
    })
    expect(calls[0].url).toBe('http://127.0.0.1:8080/v1/activation/challenge')
    expect(calls[0].init).toMatchObject({ method: 'POST', maxRedirections: 0 })
    expect(calls[1].url).toBe('http://127.0.0.1:8080/v1/activation/submit')
    expect(JSON.parse(String(calls[1].init?.body))).toEqual({
      key: 'k'.repeat(43),
      product: clientProduct,
      client_version: clientVersion,
      challenge_id: challengeID,
      machine_public_key: publicKey,
      signature,
    })
    expect(proofs.last).toMatchObject({
      operation: 'activate',
      product: clientProduct,
      client_version: clientVersion,
      challenge_id: challengeID,
      credential: 'k'.repeat(43),
    })
  })

  it('verifies a stored certificate with a fresh challenge and machine proof', async () => {
    const { transport, calls } = activationTransport([
      () => Response.json({ challenge_id: challengeID, expires_at: '2026-12-12T12:00:00Z' }),
      () => Response.json({ license }),
    ])
    const proofs: { last?: MachineProofRequest } = {}
    const result = await activationAPI(transport).verify({ certificate, license: parseLicense(license) }, identity(proofs))

    expect(result.id).toBe(license.id)
    expect(calls[1].url).toBe('http://127.0.0.1:8080/v1/activation/verify')
    expect(JSON.parse(String(calls[1].init?.body))).toMatchObject({
      certificate,
      product: clientProduct,
      client_version: clientVersion,
      challenge_id: challengeID,
      machine_public_key: publicKey,
      signature,
    })
    expect(proofs.last).toEqual({
      operation: 'verify',
      product: clientProduct,
      client_version: clientVersion,
      challenge_id: challengeID,
      credential: certificate,
    })
  })

  it('rejects a key with the wrong length or non-canonical trailing bits before requesting a challenge', async () => {
    const { transport, calls } = activationTransport([])
    await expect(activationAPI(transport).activate('too-short', identity())).rejects.toMatchObject({
      code: 'invalid_key',
      rejected: true,
    })
    await expect(activationAPI(transport).activate('A'.repeat(42) + 'B', identity())).rejects.toMatchObject({
      code: 'invalid_key',
      rejected: true,
    })
    expect(calls).toHaveLength(0)
  })

  it('accepts only 43-character base64url keys that strictly decode to 32 bytes', () => {
    expect(validActivationKey('A'.repeat(43))).toBe(true)
    expect(validActivationKey('A'.repeat(42) + 'B')).toBe(false)
    expect(validActivationKey('A'.repeat(42))).toBe(false)
    expect(validActivationKey('A'.repeat(43) + '=')).toBe(false)
  })

  it.each([
    [401, 'invalid_key', true],
    [403, 'license_suspended', true],
    [409, 'machine_limit', true],
    [429, 'rate_limited', false],
    [503, 'backend_unavailable', false],
  ])('maps HTTP %i (%s) to an actionable activation error', async (status, code, rejected) => {
    const { transport } = activationTransport([
      () => Response.json({ error: { code, message: 'server detail', request_id: 'request' } }, { status }),
    ])
    await expect(activationAPI(transport).activate('k'.repeat(43), identity())).rejects.toMatchObject({ code, rejected })
  })

  it('separates an unreachable control plane from an invalid key', async () => {
    const offline = vi.fn().mockRejectedValue(new Error('connection refused')) as unknown as ActivationTransport
    await expect(activationAPI(offline).activate('k'.repeat(43), identity())).rejects.toMatchObject({
      code: 'network',
      rejected: false,
    })
  })

  it('rejects malformed success bodies instead of treating them as activated', async () => {
    const { transport } = activationTransport([
      () => Response.json({ challenge_id: challengeID, expires_at: '2026-12-12T12:00:00Z' }),
      () => Response.json({ certificate: '', license: {} }),
    ])
    await expect(activationAPI(transport).activate('k'.repeat(43), identity())).rejects.toMatchObject({
      code: 'invalid_response',
    })
  })
})

describe('verification recovery policy', () => {
  it('keeps the machine binding for owner-resolvable and transient failures', () => {
    for (const code of [
      'license_expired', 'license_suspended', 'license_revoked', 'customer_inactive',
      'machine_limit', 'machine_not_approved', 'transfer_used', 'no_active_binding',
      'invalid_machine_proof', 'invalid_certificate', 'incorrect_product',
      'client_version_unsupported', 'invalid_client_version',
    ] as const) {
      expect(verificationDisposition(code)).toBe('blocked')
    }
    for (const code of [
      'network', 'backend_unavailable', 'rate_limited', 'http_error',
      'invalid_response', 'invalid_challenge', 'machine_identity_unavailable',
      'secure_storage_unavailable', 'invalid_key',
    ] as const) {
      expect(verificationDisposition(code)).toBe('retry')
    }
  })
})

describe('stored activation state', () => {
  it('round-trips the camel-case renderer state through the canonical stored shape', () => {
    const stored = { certificate, license: parseLicense(license) }
    const raw = serializeStoredActivation(stored)
    const encoded = JSON.parse(raw) as Record<string, unknown>
    expect(encoded).toMatchObject({
      version: 1,
      certificate,
      license: { tenant_id: tenantID, expires_at: license.expires_at, machine_transferred: false },
    })
    expect(encoded.license).not.toHaveProperty('tenantID')
    expect(parseStoredActivation(encoded)).toMatchObject({
      certificate,
      license: { id: license.id, tenantID, machineTransferred: false },
    })
  })

  it('accepts only the versioned certificate and a structurally valid license', () => {
    expect(parseStoredActivation(null)).toBeNull()
    expect(parseStoredActivation({ version: 1, certificate, license })).toMatchObject({
      certificate,
      license: { id: license.id },
    })
    for (const value of [
      {},
      { version: 2, certificate, license },
      { version: 1, certificate: '', license },
      { version: 1, certificate: 'not-a-jwt', license },
      { version: 1, certificate, license: { ...license, tenant_id: 'not-a-uuid' } },
      { version: 1, certificate, license: { ...license, revision: -1 } },
      { version: 1, certificate, license: { ...license, machine_transferred: 'no' } },
      { version: 1, certificate, license: { ...license, machine_id: 'not-a-machine-id' } },
      { version: 1, certificate, license: { ...license, machine_binding_id: 'not-a-uuid' } },
      { version: 1, certificate, license: { ...license, machine_id: null } },
    ]) {
      expect(() => parseStoredActivation(value)).toThrow(ActivationError)
    }
  })
})
