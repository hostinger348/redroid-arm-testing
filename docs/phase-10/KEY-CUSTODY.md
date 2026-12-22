# Phase 10 — key custody and backup encryption-key procedure

Owner decision D3 (accepted 2026-12-22): durable key material lives in the
ACL-restricted `%LOCALAPPDATA%\ZeloDroid\secrets\` directory; the owner holds an
offline encrypted backup. Verified ACL at audit: only `NT AUTHORITY\SYSTEM` and
the owner account have access (inheritable full control); no other principal.

## Key material inventory

| File | Purpose | Created by |
|---|---|---|
| `control-plane-jwt-private.pem` | RSA key signing access tokens (public half served at `/.well-known/jwks.json`) | `cmd/keygen` (Phase 2) |
| `control-plane-secrets.key` | Raw 32-byte AES-256-GCM key for the secretstore local provider (TOTP secrets at rest) | `cmd/keygen -out "" -secrets-out <path>` (Phase 10 Step 2) |
| `worker-ca.pem` / `worker-ca-key.pem` | Worker mTLS CA: signs worker client identities and the listener server certificate | `worker.LoadOrCreateCA` on first API start with both env paths set |
| `postgres-control-plane.password` | PostgreSQL role password (referenced by launcher, never logged) | operator |
| `owner-client-activation-key.txt`, `owner-client-license.json` | Owner machine activation material (sensitive bearer credentials) | Phase 3/4 issuance |
| `ngrok-authtoken.txt`, `github-pat.txt`, `cloudflare-api-token.txt`, tunnel tokens | service credentials (Cloudflare path dormant) | operator |

Generation rules:

- `keygen` refuses to overwrite existing files without `-force`; `-out ""` skips
  JWT generation so the secrets key can be created alone.
- The worker CA is created automatically only when both
  `ZELODROID_WORKER_CA_CERT_FILE` and `ZELODROID_WORKER_CA_KEY_FILE` are set;
  with neither set the API logs an explicit ephemeral-CA warning.
- Restart survival is regression-tested: `secretstore.TestKeyFileSurvivesRestart`
  and `worker.TestCAFilesSurviveReload` (a worker certificate issued before a
  restart verifies under the reloaded CA). Live proof 2026-12-22: two consecutive
  API restarts left `worker-ca.pem` SHA-256 identical and produced zero
  ephemeral-provider warnings.

## Offline backup procedure (owner-held)

1. On the owner PC, copy the whole `secrets\` directory into an encrypted
   container on external media (BitLocker To Go or an age-encrypted archive).
   The container passphrase is owner-held and never stored on this PC.
2. Record SHA-256 of each copied file beside the container; verify after copy.
3. Store the media offline, separate from the PC. Refresh the backup after any
   key rotation or new credential file.
4. Restore test (annual, with the DR drill): decrypt into a disposable directory,
   compare hashes, and start a disposable API instance against a drill database
   using the restored key files.

Loss consequences: losing `control-plane-secrets.key` makes enrolled TOTP
ciphertext unreadable (affected admins must re-enroll); losing the worker CA
requires worker re-enrollment; losing the JWT key invalidates issued access
tokens (clients re-exchange Firebase identity). None of these destroy license
grants, which are signed by separate issuer keys.

## Rotation

- Secrets key: generate a new key file, re-protect stored values under the new
  provider (secretstore rotation contract, `TestRotationBetweenProviders`),
  switch `ZELODROID_SECRETS_KEY_FILE`, restart, then retire the old file to the
  offline backup only. With zero enrolled TOTP secrets today, rotation is a
  simple file swap.
- Worker CA: rotation invalidates enrolled worker identities; schedule with
  worker re-enrollment (Phase 5 contract).
- JWT key: rotation invalidates access tokens; refresh tokens remain usable
  (bcrypt-hashed at rest) and re-sign under the new key.

## Backup encryption-key procedure (Product Plan Phase 9 deliverable)

`nightly-dump.sh` produces an unencrypted custom-format dump plus SHA-256
sidecar. Before any dump leaves this PC:

1. Encrypt the dump (and sidecar) into the owner-held encrypted container or an
   age recipient owned by the owner; the encryption key/passphrase is the
   backup encryption key and is stored only in the offline custody copy.
2. Transfer the encrypted object to the offsite target (decision D6: second
   local disk plus owner-held external copy for the first release).
3. `restore-drill.sh` operates on the decrypted dump in a disposable directory;
   the drill never writes production data.
4. WAL segments in `pgarchive\` follow the same encrypt-before-offsite rule.