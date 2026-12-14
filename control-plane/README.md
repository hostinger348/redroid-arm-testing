# ZeloDroid control plane — Coding Guide Phase 2

Local Go/chi API and PostgreSQL schema. Firebase supplies human identity; PostgreSQL supplies tenant membership, role, sessions, service accounts, and the event log. Firebase Hosting remains on Spark. The Phase 1 issuer continues to issue signed license grants; the new `licenses` table is the Phase 3 foundation.

## Run locally on Windows

Use Go compatible with `go.mod` (verified with 1.27.5) and PostgreSQL 16+ (verified with 17.6). From `control-plane/`, set `ZELODROID_DATABASE_URL` from your local secret store. This machine already has a portable PostgreSQL cluster bound to `127.0.0.1:55432` and separate `zelodroid_control_plane` and `zelodroid_control_plane_test` databases.

```powershell
$root = "$env:LOCALAPPDATA\ZeloDroid"
$env:Path = "$root\tools\go1.27.5\bin;$env:Path"
$password = [IO.File]::ReadAllText("$root\secrets\postgres-control-plane.password")
$env:ZELODROID_DATABASE_URL = "postgres://zelo:${password}@127.0.0.1:55432/zelodroid_control_plane?sslmode=disable"
$env:ZELODROID_FIREBASE_PROJECT_ID = "zelodroid-cloud"
$env:ZELODROID_JWT_PRIVATE_KEY_FILE = "$root\secrets\control-plane-jwt-private.pem"
go run ./cmd/migrate
# Keep the key in the existing ACL-restricted secrets directory.
if (-not (Test-Path $env:ZELODROID_JWT_PRIVATE_KEY_FILE)) {
    go run ./cmd/keygen -out $env:ZELODROID_JWT_PRIVATE_KEY_FILE
}
# Use the intended user's Firebase UID from this project, never the email as an identity key.
go run ./cmd/bootstrap -tenant-slug local-dev -firebase-uid '<verified Firebase UID>' -role admin
go run ./cmd/api
```

`GET http://127.0.0.1:8080/v1/health` checks PostgreSQL and schema readiness. API and database credentials belong outside the workspace. `cmd/migrate -direction reset` drops application tables before recreating them; use it only on a disposable database.

## Phase 2 endpoints

| Endpoint | Contract |
|---|---|
| `GET /health`, `GET /v1/health` | `200` when the database and schema are ready; otherwise `503` |
| `POST /v1/auth/firebase/exchange` | `{"id_token":"…","tenant_id":"…"}`; tenant ID required when membership selection is ambiguous. Certificate fetch failure returns retryable `503`. |
| `POST /v1/auth/refresh`, `POST /v1/auth/logout` | `{"refresh_token":"…"}`; access JWT in the logout authorization header, refresh token optional at logout |
| `GET /v1/auth/me`, `GET /.well-known/jwks.json` | Current authenticated principal; public RS256 key set |
| `POST`, `GET /v1/auth/service-accounts` | Human tenant admin; create with `name`, `scopes`, and optional `description` and `rate_limit_per_minute` |
| `POST /v1/auth/service-accounts/{id}/rotate`, `DELETE /v1/auth/service-accounts/{id}` | Rotate with up to 24 hours of grace; revoke every key on the account |
| `GET`, `POST /v1/devices`, `GET /v1/devices/{id}` | Tenant-scoped profile records; create publishes `device.created` |
| `GET /v1/devices/{id}/state` | Lightweight `{device_id, state, updated_at}` snapshot |
| `POST /v1/devices/{id}/start\|stop\|restart`, `DELETE /v1/devices/{id}` | Lifecycle with `device:write`; start/restart return a lease, stop/destroy update state; a full fleet returns `503 worker_unavailable` and a bad transition `409 state_conflict` |
| `GET /v1/health/workers`, `GET /v1/health/devices` | Local worker aggregate and tenant-scoped device aggregate |
| `GET /v1/events/stream?since=<seq>` | WebSocket with `Authorization: Bearer …`; replay sequences strictly greater than the saved cursor, then receive live events |

Human runtime requests (devices, runtime health and the event stream) additionally
require `X-ZeloDroid-Activation` containing the signed **client** activation
certificate for the authenticated tenant/customer. Current status, revision and
machine binding are checked on every request, before idempotency replay.
Missing/invalid entitlement returns `403 activation_required`. Native desktop
`/auth/me` requests send the header as well; introspection without it remains
available to the owner/web auth flow, but does not authorize runtime access.
Service-account keys keep their separate scoped authorization. See
[`../docs/phase-04-desktop/client-entitlement-enforcement.md`](../docs/phase-04-desktop/client-entitlement-enforcement.md)
for security boundaries and bearer-certificate limitations.

Without a cursor, the stream starts at the current tail. Use `since=0` for full replay. Event rows are serialized per tenant before sequence assignment so a late commit cannot fall behind the cursor. Keep the cursor only after processing the event. The stream periodically rechecks authorization, including the human session's current client entitlement.

Authenticated resource mutations accept `Idempotency-Key`. Successful mutations and replay metadata commit atomically in PostgreSQL. For 24 hours the same tenant, principal and request can replay the response; a different request using the same tenant key returns `409`. Credential responses emit the key once. A replay returns metadata plus `key: null` and `key_redacted: true`; rotate if the first response was lost.

## Local security decisions and hand-off

- Access JWTs use `RS256`, `iss=fleet-auth`, `aud=fleet-api`, and expire in 15 minutes. The local database checks revocations; the default refresh lifetime is seven days, with bcrypt cost 12 and single-use rotation. The Firebase exchange verifies signature and claims against Google's public certificates; it does not use the Firebase Admin revocation API.
- The Coding Guide and Apps Addendum specify Argon2id. The Fleet Engineering Addendum separately references SHA-256 lookup and KMS-encrypted storage. This implementation indexes a public key identifier and stores only a salted Argon2id hash of the random secret. New keys expire after 90 days.
- PostgreSQL revocation and process-local rate limits are local deployment choices. Distributed rate limits, Redis, TLS termination and coordinated key rollout are deployment work. The HTTP listener is loopback-only.
- Device lifecycle code models database state and leases. It does not launch, stop or supervise Android. Global worker inventory/drain HTTP routes need a fleet-operator authorization model; tenant admins cannot control shared workers through those routes.
- Phase 3 adds native licensing and machine-bound activation. The Phase 1 grants remain under their original issuer pending an explicit migration. The Windows installer and unresolved public legal/contact/retention values have no Phase 2 defaults.

## Verify

```powershell
$env:ZELODROID_TEST_DATABASE_URL = "postgres://zelo:${password}@127.0.0.1:55432/zelodroid_control_plane_test?sslmode=disable"
go test -count=1 -v ./...
go vet ./...
go build ./...
```

## API reference

`api/openapi.json` is an OpenAPI 3.1.0 description of the live REST surface
(30 paths / 33 operations). It is hand-authored to mirror the chi router in
`internal/httpapi/api.go`; the codebase does not use OpenAPI annotations, so
regenerate/refresh the document when routes change. Runtime human requests to
the device/telemetry/event routes additionally require the signed client
activation in `X-ZeloDroid-Activation` (see Phase 4 docs).

The suite requires a disposable `_test` database and clears application tables between cases. Without `ZELODROID_TEST_DATABASE_URL`, the integration tests skip. They use real PostgreSQL and WebSockets and a locally signed Firebase-format JWT served through a test certificate endpoint.

Local acceptance evidence (2026-12-12): an empty PostgreSQL 17.6 database migrated from version 0 to 6, rolled back to 0, and reapplied to 6. Repeating `up` was a no-op. The compiled `cmd/api` returned HTTP 200 from `/v1/health` against the local development database with `schema_version: 6`.

Live identity acceptance (2026-12-12): a temporary verified Firebase Auth user signed in to `zelodroid-cloud`. The local API rejected the genuine ID token with HTTP 403 before tenant membership was added, then returned HTTP 200 after provisioning the user as a viewer. The issued JWT was independently verified against the API's JWKS (`RS256`, `iss=fleet-auth`, `aud=fleet-api`, 900-second lifetime). `/v1/auth/me` returned the correct user; the service-account administration route returned HTTP 403. The temporary Firebase identity and local database were removed after the check.

## Phase 3 — Native staging issuance (T-017)

Run `go run ./cmd/migrate` before starting this API version. Migration 7 adds storage for activation-key digests.
The API requires a human tenant administrator. Issuance also requires an existing active customer membership
in the same tenant; use that member's Firebase UID.

| Endpoint | Contract |
|---|---|
| `POST /v1/licenses` | `201`, license metadata and one-time `key`. Requires `customer_firebase_uid`, `product`, `environment: "staging"`, future `expires_at`, `limits`, `reason` and `machine_public_key`. |
| `GET /v1/licenses/{id}` | `200`, tenant-scoped license metadata; no key or digest. |
| `POST /v1/licenses/{id}/suspend` | `200`, updated license; requires `expected_revision` and `reason`. |
| `POST /v1/licenses/{id}/revoke` | `200`, terminal revocation with a new revision; requires `expected_revision` and `reason`. |

Use `product: "zelodroid-client"` with `maxProfiles`, `privateWorkerLimit` and `githubMinutes`.
Use `product: "zelodroid-admin"` with `allowedServerCount`, `allowedWorkerCount`,
`policyManagement`, `backupRestore` and `githubProvider`. All fields for the chosen product
must be explicit and match the Phase 1 model. Expiry is RFC 3339, must be in the future, and
may be at most 3,650 days away. Reasons use the existing 10–500 character convention.

Send an `Idempotency-Key` when issuing or changing status. The 256-bit random key is returned
once; an issuance replay returns the same license ID with `key: null` and `key_redacted: true`.
The stored value is a SHA-256 digest of the uniformly random key. Successful license mutations
and their audit rows commit together. A stale revision or disallowed state change returns `409`;
legacy rows retain their Phase 1 management boundary. Cross-tenant lookup returns `404`.

## Phase 3 — Machine binding and owner replacement (T-018)

Migration 8 adds machine binding state and single-use challenges. For both products, the
issuer must supply the public key from the intended machine request at issuance. The approved
policy allows one active binding and one owner-approved replacement over the license lifetime.
There is no time-window reset. Repeated activation by the same machine retains the binding;
transfer takes effect immediately, consumes the allowance and requires the replacement machine
to activate. The original certificate fails online validation after transfer.

| Endpoint | Contract |
|---|---|
| `POST /v1/activation/challenge` | `201`, fresh `challenge_id` and `expires_at` (five minutes). |
| `POST /v1/activation/submit` | `200`, license and signed `certificate`. Requires `key`, `product`, `challenge_id`, `machine_public_key` and `signature`. |
| `POST /v1/activation/verify` | `200`, current license only if the certificate, fresh proof and current database binding all match. Requires `certificate`, `product`, `challenge_id`, `machine_public_key` and `signature`. |
| `POST /v1/licenses/{id}/machine-transfer` | `200`, updated machine assignment. Requires `expected_revision`, `reason` and replacement `machine_public_key`. |

Machine keys use raw uncompressed SEC1 P-256 public points (65 bytes), encoded as unpadded
base64url. A machine ID is the lowercase SHA-256 hex digest of the public point. Sign SHA-256
of the following UTF-8 string using ECDSA P-256; encode the ASN.1 DER signature as unpadded
base64url. `operation:product` is `activate:<product>` or `verify:<product>`, and the credential
digest is lowercase SHA-256 hex over the submitted activation key or certificate respectively.
The challenge ID is the server-issued canonical UUID, and the message has no trailing newline.

```text
zelodroid-machine-v1
<operation:product>
<challenge_id>
<credential_sha256_hex>
```

Certificates use RS256, the existing public JWKS, and audience `zelodroid-machine`; the API
access-token audience remains `fleet-api`. A successful online verify is the enforcement point
for suspension, revocation, expiry and current machine binding. Verifiers must not authorize
from cached or offline certificates. The key protocol proves possession; the Windows client
still needs to protect the private key and supply Windows/TPM signals where applicable.

Local owner dashboard: `http://127.0.0.1:8080/owner/licenses/machines`. Configure
`ZELODROID_LICENSE_OWNER_UID` with the verified Firebase UID of the owner; no transfer can be
approved without this setting. The owner must also be a human admin in the license's tenant.
Use the owner's short-lived local access token returned by the Firebase exchange at
`/v1/auth/firebase/exchange` and the intended license ID. The dashboard keeps the token only
in the page input. The Spark owner portal does not connect to this loopback dashboard.

Pre-migration licenses without an approved key fail closed and are not silently assigned to
the first requester. Human runtime device endpoints now require current client
entitlement in addition to Phase 2 identity/scopes. Windows integration also uses
fresh challenge/proof online checks at startup and every 60 seconds.

### Client release policy

Set `ZELODROID_ACTIVATION_VERSIONS` to a comma-separated list of exact release identifiers
after releases are approved. When configured, both `submit` and `verify` require an allowed
`client_version` in the JSON body and return `403 client_version_unsupported` for a missing or
unlisted version. If a version is provided, sign `<operation>:<product>:<client_version>` as
the purpose line instead of `<operation>:<product>`. This authenticates the reported version
as part of the machine's request; it does not attest the Windows binary's version. An unset
allowlist preserves current staging clients. No release IDs are enabled by default.

### Phase 1 snapshot import

Use the issuer's `snapshot` command to reconcile a selected grant against the local ledger
and current Firestore mirror. Export the public JWK and the signed grant separately; never
export the encrypted signing key, activation secret or SQLite ledger. The importer accepts
one signed compact grant per line and one trusted public JWK per batch.

```powershell
# Run from control-plane/ with ZELODROID_DATABASE_URL set to the intended local database.
go run ./cmd/license-import -tenant $tenantId -firebase-project zelodroid-cloud `
  -environment staging -public-jwk $publicJwkPath -grants $grantsPath
```

This command defaults to a dry run and rolls back both snapshot rows and audit entries.
Add `-apply` only after reviewing the dry run and confirming the destination tenant. The
customer must already have a membership in that tenant. Snapshot updates require a newer
revision of the same scope, and a terminal revocation cannot be overwritten. Identical
imports are no-ops; any invalid record rolls back the entire batch.

Imported records retain `source=local-issuer`, with no activation key digest or binding.
The snapshot is historical metadata, not a synchronized authorization source. There is
no live authority switch; Phase 1 still owns its grants and live status changes. A real
staging client grant was dry-run and imported into a disposable PostgreSQL database,
then the database was removed.

## Phase 5 — Worker runtime (partial: registry, agent, backup orchestration)

Migration 10 adds worker enrollment/command/backup storage. The control plane now owns
a **worker certificate authority** that signs worker client identities (one-year mTLS)
and a second, optional **mTLS listener** for agent traffic.

### Configuration

| Env | Purpose |
|---|---|
| `ZELODROID_WORKER_MTLS_ADDR` | Worker-agent mTLS listener, e.g. `127.0.0.1:8443`. Empty disables it. |
| `ZELODROID_WORKER_CA_CERT_FILE` / `ZELODROID_WORKER_CA_KEY_FILE` | Persist the worker CA. Both must be set together; empty generates an ephemeral CA. |
| `ZELODROID_WORKER_ENROLLMENT_TTL` | One-time enrollment-code lifetime (default 15m). |

### Endpoints (control plane, human/admin)

| Method | Path | Contract |
|---|---|---|
| `POST /v1/workers/enrollments` | Admin | Create a one-time enrollment code; returns `enrollment_code` once. |
| `GET /v1/workers/enrollments` | Admin | List enrollments with the consuming worker's status and last heartbeat. |
| `POST /v1/devices/{id}/backups` | Runtime | Trigger an encrypted-volume backup (marker-protected). |
| `GET /v1/devices/{id}/backups` | Runtime | List a device's backups. |
| `POST /v1/devices/{id}/backups/{backup_id}/restore` | Runtime | Restore a completed backup onto the device's worker. |
| `GET /v1/devices/{id}/restores` | Runtime | List a device's restore operations. |

### Endpoints (worker agent, mTLS; served on `ZELODROID_WORKER_MTLS_ADDR`)

| Method | Path | Contract |
|---|---|---|
| `POST /v1/workers/enroll` | Bootstrap | Validate a one-time code, sign the agent's CSR, register the worker. |
| `POST /v1/workers/{id}/heartbeat` | Client cert | Health/capability report; returns pending commands. |
| `GET /v1/workers/{id}/commands` | Client cert | Claim pending commands. |
| `POST /v1/workers/{id}/commands/{command_id}/result` | Client cert | Report a command's outcome. |

The worker agent lives in the sibling `../android-fleet-worker` module. The
host-provisioning / Redroid / network-isolation scripts that the agent executes live in
`../infra/`; their live verification is **hardware-pending** (they require an ARM64
Ubuntu 24.04 host). Backup create/restore enqueue `backup.create` / `backup.restore`
commands the agent fulfils; the marker returned by the agent is matched against the
one minted by the control plane before a backup/restore is marked complete.
