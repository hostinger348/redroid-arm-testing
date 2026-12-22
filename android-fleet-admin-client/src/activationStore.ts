import { invoke } from '@tauri-apps/api/core'
import { ActivationError, parseStoredActivation, serializeStoredActivation } from './activation'
import type { MachineIdentity, StoredActivation } from './activation'

export interface ActivationStore {
  load(): Promise<StoredActivation | null>
  save(value: StoredActivation): Promise<void>
  clear(): Promise<void>
}

export function nativeMachineIdentity(): MachineIdentity {
  return {
    async publicKey() {
      try {
        return await invoke<string>('machine_identity_public_key')
      } catch (error) {
        throw new ActivationError('machine_identity_unavailable', undefined, undefined, { cause: error })
      }
    },
    async prove(request) {
      try {
        return await invoke<string>('machine_identity_proof', {
          operation: request.operation,
          product: request.product,
          client_version: request.client_version,
          challenge_id: request.challenge_id,
          credential: request.credential,
        })
      } catch (error) {
        throw new ActivationError('machine_identity_unavailable', undefined, undefined, { cause: error })
      }
    },
  }
}

export function nativeActivationStore(): ActivationStore {
  return activationStoreFor('activation_state')
}

// The administrator (zelodroid-admin) activation is kept in a separate
// DPAPI-protected file so the admin-console entitlement is never confused with
// the operator client entitlement.
export function nativeAdminActivationStore(): ActivationStore {
  return activationStoreFor('admin_activation_state')
}

function activationStoreFor(prefix: 'activation_state' | 'admin_activation_state'): ActivationStore {
  const saved = 'saved activation state'
  return {
    async load() {
      let raw: string | null
      try {
        raw = await invoke<string | null>(`${prefix}_load`)
      } catch (error) {
        throw new ActivationError('secure_storage_unavailable', undefined, undefined, { cause: error })
      }
      if (raw === null || raw === undefined) return null
      let value: unknown
      try {
        value = JSON.parse(raw)
      } catch (error) {
        throw new ActivationError('invalid_response', `The ${saved} is not valid JSON.`, undefined, { cause: error })
      }
      return parseStoredActivation(value)
    },

    async save(value) {
      try {
        await invoke(`${prefix}_save`, { state: serializeStoredActivation(value) })
      } catch (error) {
        throw new ActivationError(
          'secure_storage_unavailable',
          `This machine was activated, but the ${saved} could not be stored securely.`,
          undefined,
          { cause: error },
        )
      }
    },

    async clear() {
      try {
        await invoke(`${prefix}_clear`)
      } catch (error) {
        throw new ActivationError('secure_storage_unavailable', undefined, undefined, { cause: error })
      }
    },
  }
}
