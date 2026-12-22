import { fetch as nativeFetch } from '@tauri-apps/plugin-http'
import { clientVersion } from './version'

import { controlPlaneOrigin } from './endpoint'

export const clientProduct = 'zelodroid-client'
export const adminProduct = 'zelodroid-admin'

export type License = {
  id: string
  tenantID: string
  product: string
  environment: string
  status: string
  revision: number
  expiresAt: string
  machineID?: string
  machineBindingID?: string
  machineTransferred: boolean
}

export type Challenge = {
  id: string
  expiresAt: string
}

export type ActivationResult = {
  certificate: string
  license: License
}

export type StoredActivation = ActivationResult

export type MachineProofRequest = {
  operation: 'activate' | 'verify'
  product: string
  client_version: string
  challenge_id: string
  credential: string
}

export type MachineIdentity = {
  publicKey(): Promise<string>
  prove(request: MachineProofRequest): Promise<string>
}

export type MachineProof = {
  challenge_id: string
  machine_public_key: string
  signature: string
}

export type VerificationDisposition = 'blocked' | 'retry'

export type ActivationErrorCode =
  | 'invalid_key'
  | 'incorrect_product'
  | 'license_expired'
  | 'license_suspended'
  | 'license_revoked'
  | 'machine_limit'
  | 'machine_not_approved'
  | 'invalid_challenge'
  | 'transfer_used'
  | 'customer_inactive'
  | 'client_version_unsupported'
  | 'invalid_client_version'
  | 'invalid_machine_proof'
  | 'invalid_certificate'
  | 'no_active_binding'
  | 'machine_identity_unavailable'
  | 'secure_storage_unavailable'
  | 'backend_unavailable'
  | 'rate_limited'
  | 'network'
  | 'invalid_response'
  | 'http_error'

const messages: Record<ActivationErrorCode, string> = {
  invalid_key: 'The activation key is not valid. Check the key supplied by the license owner.',
  incorrect_product: 'This key belongs to a different ZeloDroid product. Use a client activation key.',
  license_expired: 'This license has expired. Contact the license owner to renew it.',
  license_suspended: 'This license is suspended. Contact the license owner.',
  license_revoked: 'This license has been revoked and cannot be activated.',
  machine_limit: 'This license is already bound to another machine. The license owner must approve a replacement.',
  machine_not_approved: 'This license was issued for a different machine. The license owner must approve this machine.',
  invalid_challenge: 'The activation challenge expired before the request completed. Try again.',
  transfer_used: 'The one permitted machine transfer for this license has already been used.',
  customer_inactive: 'The customer account for this license is not active. Contact the license owner.',
  client_version_unsupported: 'This client release is not enabled for activation. Install an approved release.',
  invalid_client_version: 'The client version identifier was rejected by the control plane.',
  invalid_machine_proof: 'The control plane could not verify this machine identity. The stored key may no longer match the license.',
  invalid_certificate: 'The activation certificate is no longer valid for this license and machine.',
  no_active_binding: 'This license has no active machine binding. The license owner must approve a replacement.',
  machine_identity_unavailable: 'The protected machine identity could not be loaded or used. Restart the app and try again.',
  secure_storage_unavailable: 'The Windows-protected activation state could not be accessed. Restart the app and try again.',
  backend_unavailable: 'The local control plane is unavailable. Start it and retry.',
  rate_limited: 'Too many activation attempts. Wait a minute and try again.',
  network: `Could not reach the control plane at ${controlPlaneOrigin()}.`,
  invalid_response: 'The control plane returned an unexpected activation response.',
  http_error: 'The activation service rejected the request.',
}

const authoritativeStatuses = new Set([400, 401, 403, 409])

export class ActivationError extends Error {
  readonly rejected: boolean

  constructor(
    readonly code: ActivationErrorCode,
    message = messages[code],
    readonly status?: number,
    options?: ErrorOptions,
  ) {
    super(message, options)
    this.name = 'ActivationError'
    this.rejected = status !== undefined && authoritativeStatuses.has(status)
  }
}

export type ActivationTransport = typeof nativeFetch

function record(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

const uuidPattern = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/
const machineIDPattern = /^[0-9a-f]{64}$/
const publicKeyPattern = /^[A-Za-z0-9_-]{87}$/
const signaturePattern = /^[A-Za-z0-9_-]{1,96}$/
const activationKeyPattern = /^[A-Za-z0-9_-]{43}$/
const jwtPattern = /^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$/
const activationAlphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_'

const dispositions: Record<ActivationErrorCode, VerificationDisposition> = {
  invalid_key: 'retry',
  incorrect_product: 'blocked',
  license_expired: 'blocked',
  license_suspended: 'blocked',
  license_revoked: 'blocked',
  machine_limit: 'blocked',
  machine_not_approved: 'blocked',
  invalid_challenge: 'retry',
  transfer_used: 'blocked',
  customer_inactive: 'blocked',
  client_version_unsupported: 'blocked',
  invalid_client_version: 'blocked',
  invalid_machine_proof: 'blocked',
  invalid_certificate: 'blocked',
  no_active_binding: 'blocked',
  machine_identity_unavailable: 'retry',
  secure_storage_unavailable: 'retry',
  backend_unavailable: 'retry',
  rate_limited: 'retry',
  network: 'retry',
  invalid_response: 'retry',
  http_error: 'retry',
}

// The control plane rejects a certificate after its entitlement expires or is
// superseded, so a rejected certificate is not proof that the local state is
// corrupt. Keep the stored entitlement and let the owner resolve it; the user
// can still choose "Use another activation key" explicitly.
export function verificationDisposition(code: ActivationErrorCode): VerificationDisposition {
  return dispositions[code]
}

// A 43-character raw base64url value carries 258 bits; the final two bits must
// be zero for a strict decode of exactly 32 bytes, matching the control plane.
export function validActivationKey(value: string): boolean {
  return activationKeyPattern.test(value) && (activationAlphabet.indexOf(value[42]) & 0x03) === 0
}

function timestamp(value: unknown): string | null {
  return typeof value === 'string' && !Number.isNaN(Date.parse(value)) ? value : null
}

export function parseLicense(value: unknown): License {
  if (!record(value) ||
    typeof value.id !== 'string' || value.id === '' ||
    typeof value.tenant_id !== 'string' || !uuidPattern.test(value.tenant_id) ||
    typeof value.product !== 'string' || value.product === '' ||
    typeof value.environment !== 'string' || value.environment === '' ||
    typeof value.status !== 'string' || value.status === '' ||
    typeof value.revision !== 'number' || !Number.isInteger(value.revision) || value.revision < 0 ||
    typeof value.machine_transferred !== 'boolean') {
    throw new ActivationError('invalid_response')
  }
  const expiresAt = timestamp(value.expires_at)
  if (!expiresAt) throw new ActivationError('invalid_response')
  if (value.machine_id !== undefined &&
    (typeof value.machine_id !== 'string' || !machineIDPattern.test(value.machine_id))) {
    throw new ActivationError('invalid_response')
  }
  const machineBindingID = value.machine_binding_id ?? undefined
  if (machineBindingID !== undefined &&
    (typeof machineBindingID !== 'string' || !uuidPattern.test(machineBindingID))) {
    throw new ActivationError('invalid_response')
  }
  return {
    id: value.id,
    tenantID: value.tenant_id,
    product: value.product,
    environment: value.environment,
    status: value.status,
    revision: value.revision,
    expiresAt,
    machineID: value.machine_id as string | undefined,
    machineBindingID,
    machineTransferred: value.machine_transferred,
  }
}

export function parseChallenge(value: unknown): Challenge {
  if (!record(value) ||
    typeof value.challenge_id !== 'string' || !uuidPattern.test(value.challenge_id) ||
    !timestamp(value.expires_at)) {
    throw new ActivationError('invalid_response')
  }
  return { id: value.challenge_id, expiresAt: value.expires_at as string }
}

export function parseActivationResult(value: unknown): ActivationResult {
  if (!record(value) || typeof value.certificate !== 'string' || value.certificate === '' ||
    value.certificate.length > 8192 || !jwtPattern.test(value.certificate)) {
    throw new ActivationError('invalid_response')
  }
  return { certificate: value.certificate, license: parseLicense(value.license) }
}

export function parseStoredActivation(value: unknown): StoredActivation | null {
  if (value === null) return null
  if (!record(value) || value.version !== 1 ||
    typeof value.certificate !== 'string' || value.certificate === '' ||
    value.certificate.length > 8192 || !jwtPattern.test(value.certificate)) {
    throw new ActivationError('invalid_response')
  }
  return { certificate: value.certificate, license: parseLicense(value.license) }
}

// Persists the canonical control-plane field names so the stored shape stays
// stable even though the renderer uses camelCase for display state.
export function serializeStoredActivation(value: StoredActivation): string {
  const { license } = value
  return JSON.stringify({
    version: 1,
    certificate: value.certificate,
    license: {
      id: license.id,
      tenant_id: license.tenantID,
      product: license.product,
      environment: license.environment,
      status: license.status,
      revision: license.revision,
      expires_at: license.expiresAt,
      machine_id: license.machineID,
      machine_binding_id: license.machineBindingID,
      machine_transferred: license.machineTransferred,
    },
  })
}

export async function createMachineProof(
  identity: MachineIdentity,
  operation: 'activate' | 'verify',
  product: string,
  version: string,
  challengeID: string,
  credential: string,
): Promise<MachineProof> {
  try {
    const publicKey = await identity.publicKey()
    if (!publicKeyPattern.test(publicKey)) throw new ActivationError('invalid_machine_proof')
    // The native layer validates these fields and constructs the canonical
    // message. The renderer cannot ask it to sign arbitrary bytes.
    const signature = await identity.prove({
      operation,
      product,
      client_version: version,
      challenge_id: challengeID,
      credential,
    })
    if (!signaturePattern.test(signature)) throw new ActivationError('invalid_machine_proof')
    return { challenge_id: challengeID, machine_public_key: publicKey, signature }
  } catch (error) {
    if (error instanceof ActivationError) throw error
    throw new ActivationError('machine_identity_unavailable', undefined, undefined, { cause: error })
  }
}

async function responseError(response: Response): Promise<ActivationError> {
  let code: ActivationErrorCode = 'http_error'
  try {
    const body: unknown = await response.json()
    if (record(body) && record(body.error) && typeof body.error.code === 'string' &&
      Object.hasOwn(messages, body.error.code)) {
      code = body.error.code as ActivationErrorCode
    }
  } catch {
    // A proxy or transport failure may return a non-JSON body. The HTTP status
    // remains the authoritative signal below.
  }
  if (response.status === 429) return new ActivationError('rate_limited', undefined, response.status)
  if (response.status === 503) return new ActivationError('backend_unavailable', undefined, response.status)
  return new ActivationError(code, undefined, response.status)
}

async function readJSON(response: Response): Promise<unknown> {
  try {
    return await response.json()
  } catch {
    throw new ActivationError('invalid_response')
  }
}

export interface ActivationAPI {
  activate(key: string, identity: MachineIdentity): Promise<ActivationResult>
  verify(stored: StoredActivation, identity: MachineIdentity): Promise<License>
}

export function activationAPI(transport: ActivationTransport = nativeFetch, product: string = clientProduct): ActivationAPI {
  async function challenge(): Promise<Challenge> {
    let response: Response
    try {
      response = await transport(`${controlPlaneOrigin()}/v1/activation/challenge`, {
        method: 'POST',
        headers: { Accept: 'application/json' },
        cache: 'no-store',
        maxRedirections: 0,
        connectTimeout: 5000,
        signal: AbortSignal.timeout(8000),
      })
    } catch {
      throw new ActivationError('network')
    }
    if (!response.ok) throw await responseError(response)
    return parseChallenge(await readJSON(response))
  }

  async function post(path: '/v1/activation/submit' | '/v1/activation/verify', body: unknown): Promise<Response> {
    let response: Response
    try {
      response = await transport(`${controlPlaneOrigin()}${path}`, {
        method: 'POST',
        headers: { Accept: 'application/json', 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
        cache: 'no-store',
        maxRedirections: 0,
        connectTimeout: 5000,
        signal: AbortSignal.timeout(8000),
      })
    } catch {
      throw new ActivationError('network')
    }
    if (!response.ok) throw await responseError(response)
    return response
  }

  return {
    async activate(key, identity) {
      const value = key.trim()
      if (!validActivationKey(value)) {
        throw new ActivationError('invalid_key', undefined, 400)
      }
      const fresh = await challenge()
      const proof = await createMachineProof(identity, 'activate', product, clientVersion, fresh.id, value)
      const response = await post('/v1/activation/submit', {
        key: value,
        product,
        client_version: clientVersion,
        ...proof,
      })
      return parseActivationResult(await readJSON(response))
    },

    async verify(stored, identity) {
      const fresh = await challenge()
      const proof = await createMachineProof(identity, 'verify', product, clientVersion, fresh.id, stored.certificate)
      const response = await post('/v1/activation/verify', {
        certificate: stored.certificate,
        product,
        client_version: clientVersion,
        ...proof,
      })
      const body = await readJSON(response)
      if (!record(body) || !('license' in body)) throw new ActivationError('invalid_response')
      return parseLicense(body.license)
    },
  }
}
