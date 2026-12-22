# ZeloDroid Desktop — Coding Guide Phase 4

Tauri 2 + React + TypeScript Windows client. This repository currently implements
the T-001 operator shell, the T-002 machine-activation gate, and the T-004/T-005
device (Android profile) dashboard and detail screens with live event-stream
updates. Runtime traffic goes to `http://127.0.0.1:8080`; the password form uses
Firebase's HTTPS Authentication endpoint directly.

## Implemented

- **T-001 shell:** loopback human-session sign-in, server-resolved role and scopes,
  role-gated administration route, in-memory access token, sign-out revocation,
  and a 60-second revalidation that preserves the workspace on transient errors
  but clears it on `401`/`403`.
- **T-003 operator increment:** Firebase email/password → existing tenant bridge
  → activation-checked user context, refresh rotation, single-flight renewal and
  refresh-family logout. The control-plane refresh credential is mirrored into the
  Windows Credential Manager and restored on relaunch. Administrator password
  sign-in is refused pending MFA; global backend MFA is **not** implemented. See
  [session lifecycle](../docs/phase-04-desktop/firebase-operator-sessions.md) and
  [Credential Manager](../docs/phase-04-desktop/credential-manager.md).
- **T-002 activation gate:** the workspace is not reachable until the stored
  activation certificate is revalidated online with a fresh challenge and a
  proof-of-possession signature. Verification repeats every 60 seconds without
  overlap; denial or inability to verify locks the workspace and attempts logout.
- **Runtime entitlement enforcement:** native `/auth/me`, device HTTP and
  WebSocket requests carry the protected certificate in `X-ZeloDroid-Activation`.
  The backend requires the same tenant/customer, current client license revision
  and machine binding. This certificate is a sensitive bearer credential, not
  per-request machine proof; see the [security contract](../docs/phase-04-desktop/client-entitlement-enforcement.md).
- **Windows-protected identity:** a P-256 private key is generated on first use
  and stored under `%LOCALAPPDATA%\ZeloDroid\Desktop\machine-identity.bin` with
  Windows DPAPI in the current-user scope. Only the public key and DER signatures
  cross the Tauri IPC boundary; the renderer never receives private key material.
- **Single first-launch identity:** creation is serialized across processes with
  an OS lock (`machine-identity.lock`), written through a unique temporary file,
  and moved into place without replacing an existing identity. Two simultaneous
  launches therefore converge on the same key instead of diverging.
- **Windows-protected activation state:** the certificate and last license
  metadata are stored under `%LOCALAPPDATA%\ZeloDroid\Desktop\activation-state.bin`
  with a separate DPAPI entropy value.
- Deleting the identity file destroys the machine identity. The license policy
  has only one lifetime transfer, so recovery requires owner approval; there is
  no silent key regeneration.
- **Activation UI:** key entry, activation result, blocked/retry states, explicit
  one-transfer messaging, and a recovery path that does not silently discard a
  machine binding. The machine's public key is surfaced on the activation screen
  (with copy) so the license owner can issue a key bound to this exact machine.
- **T-004 device dashboard:** lists the tenant's devices (Android profiles) with
  a per-state health summary, a state filter, and create; updated live over the
  event stream with a slow poll as fallback. Write actions are gated by the
  `device:write` scope resolved from `/v1/auth/me`.
- **T-005 device detail:** shows a device's identity, backend, versions and
  timestamps with start/stop/restart/destroy controls. Start and restart acquire
  an exclusive worker lease; the view surfaces `worker_unavailable` when no
  worker has spare capacity instead of pretending to start.

The desktop HTTP capability allowlists exactly these loopback paths:

```text
/v1/auth/me
/v1/auth/logout
/v1/auth/firebase/exchange
/v1/auth/refresh
/v1/activation/challenge
/v1/activation/submit
/v1/activation/verify
/v1/devices
/v1/devices/*
/v1/health/devices
```

It also allows exactly Firebase's HTTPS
`/v1/accounts:signInWithPassword` action, with a literal escaped action colon
in the URLPattern. Signup and other Firebase actions are not allowlisted.

The `websocket` capability additionally permits the loopback event stream at
`ws://127.0.0.1:8080/v1/events/stream`.

Redirects are disabled. The renderer token is held in memory only and is never
written to `localStorage` or `sessionStorage`.

## Devices

The device screens use `/v1/devices`, `/v1/devices/{id}`, `/v1/devices/{id}/state`
and `/v1/health/devices`. List, health, and detail require the `device:read`
scope; create, start, stop, restart, and destroy require `device:write`. The
viewer role has read scope only, so its dashboard shows state without controls.

Realtime updates come from the control plane's `/v1/events/stream` WebSocket,
which replays by sequence number on reconnect. The desktop subscribes through the
`@tauri-apps/plugin-websocket` plugin, sending the session token as a bearer
header. Each subscription starts with `since=0` and reconnects from the last
successfully processed sequence; duplicate/older events are ignored and failed
processing is not acknowledged. Cursors remain session-local. A policy-violation close (`1008`) is terminal;
other drops reconnect with capped exponential backoff. A slow poll remains only
as a fallback on both list and detail screens, with explicit disconnected/stale
state messaging and a snapshot refresh on connection. The control plane's device
lifecycle models database state and worker leases; it does not launch Android.
`start` returns `worker_unavailable` without eligible worker capacity; a seeded
demo worker can satisfy that check without any real runtime.

## Dev demo (activation → sign-in → devices)

With the local control plane running, `scripts/dev-setup.mjs` mints a sign-in
token and issues a staging client license bound to the machine public key shown
on the desktop activation screen, so the full flow can be exercised by hand:

```powershell
node scripts/dev-setup.mjs --machine-key <87-char-base64url> --worker
```

`--worker` seeds an online worker so the device `start` action succeeds. The
script prints a sign-in token and an activation key; paste the key on the
activation screen, then expand **Development token sign-in** and paste the token,
and the live device
dashboard opens. The temporary Firebase user is printed for teardown. The helper
is verified end-to-end against a disposable database (8/8 checks, full cleanup).
The seeded worker only satisfies database/lease checks: it does **not** run
Android, report runtime telemetry, or provide a screen. Do not rerun the helper
to reuse a saved activation; each run creates another identity/tenant/license.

## Machine identity and proof protocol

The machine public key is the raw uncompressed SEC1 P-256 point (65 bytes,
`0x04 || X || Y`) encoded as unpadded base64url. The machine ID is the lowercase
hex SHA-256 of that point.

The signed message is exactly:

```text
zelodroid-machine-v1
<operation>:<product>[:<client_version>]
<challenge_uuid>
<sha256hex(credential)>
```

There is no trailing newline. `operation` is `activate` or `verify`; the
credential is the one-time activation key for activation and the stored
certificate for revalidation. The signature is ASN.1 DER ECDSA over SHA-256 of
the message, encoded as unpadded base64url, matching the control plane's
`ecdsa.VerifyASN1` verification.

The renderer calls the `machine_identity_proof` Tauri command with structured
`operation`, `product`, `client_version`, `challenge_id`, and `credential`
fields. The Rust layer validates them, hashes the credential, constructs the
canonical message, and signs it; a generic message-signing command is not
exposed over IPC.

The rendered client release is read from `package.json` at build time
(`0.1.0` in this development milestone) and is also asserted to match
`src-tauri/tauri.conf.json`.

## Licensing policy

- One active machine per license.
- One lifetime machine transfer, with no time-window reset.
- The transfer must be approved by the license owner from the loopback owner
  dashboard; the desktop client cannot transfer itself.
- Revocation and suspension block both activation and revalidation.
- The control plane's post-issuance status is `issued`; `suspended` and
  `revoked` are enforcement states. The desktop displays the server value
  verbatim.
- Client-version allowlisting is opt-in on the control plane
  (`ZELODROID_ACTIVATION_VERSIONS`). No release is allowlisted by default in
  this development configuration.

## Recovery policy

| Control-plane result | Desktop behavior |
| --- | --- |
| Expired, suspended, revoked, inactive customer | Blocked; stored entitlement is retained |
| Machine limit, not approved, no binding, transfer used | Blocked; owner action is required |
| Invalid machine proof | Blocked; stored entitlement is retained |
| Unsupported client release | Blocked; install an approved release |
| Invalid/expired certificate, incorrect product | Blocked; entitlement retained so expiry does not destroy the machine binding |
| Network, `503`, `429`, expired challenge | Retry; workspace stays locked |
| DPAPI or key-identity failure | Retry/restart; workspace stays locked |

Malformed stored activation JSON returns the user to the activation screen and
is removed from the protected store. If the protected store cannot be cleared,
the shell reports the storage failure instead of pretending the reset succeeded.
The “Use another activation key” action is the explicit way to clear a retained
entitlement. A transient session-revalidation failure keeps the signed-in
workspace visible with a warning; `401`/`403` clears the session.

## Verify or run

For operator password sign-in, copy `.env.example` to the ignored `.env.local`
and supply the existing Firebase project's public `VITE_FIREBASE_API_KEY`.
Missing configuration disables the password form explicitly. Access JWTs remain
memory-only; the control-plane refresh credential is persisted in the Windows
Credential Manager and restored on relaunch. Explicit sign-out, a server-rejected
refresh, or an activation-scope change clears it. Development token entry is not
part of production builds.

From `android-fleet-admin-client/`:

```powershell
npm ci
npm test
npm run build
npm run tauri -- info
npm run tauri -- dev
```

The native gate lives at `scripts/verify-native.ps1`. It detects the MSVC Build
Tools, Windows SDK, and the user-scoped Rust/Node toolchains, then runs
`cargo fmt --check` (both crates), `cargo check --locked`, `cargo test --locked`
(both crates, including the machine-identity DPAPI and file-lock tests) and
`cargo build --locked`, all keyed to each command's real exit code. On this
workstation it passes 12/12.

`npm test` runs 101 tests covering operator authentication, renewal and real React DOM activation/
session-gate tests. `npm run build` runs the
TypeScript typecheck and the Vite production build; the Vite config rejects a
version mismatch between `package.json` and `src-tauri/tauri.conf.json`. The
Edge preview QA suite simulates Tauri IPC and covers stored-activation
revalidation, first activation, suspended-license denial, transient retry,
session refresh, sign-out behavior, structured native proof requests, absence
of persisted token/certificate state, and the device dashboard/detail flow
(list, live event-stream refresh, start, stop, machine-key surface) (30/30 checks).

A separate real staging E2E (37/37 checks) runs the actual local control plane
against a disposable PostgreSQL database and live Firebase Auth identities. It
generates a real P-256 machine key, performs challenge/submit/verify over HTTP,
checks certificate claims, single-use challenges, owner-only transfer,
old-machine denial, replacement activation, suspension, revocation, audit
records, and the canonical persistence shape. It does not exercise the native
Tauri window or the DPAPI IPC path. Evidence:
[`../qa-evidence/phase4-staging-activation-e2e.json`](../qa-evidence/phase4-staging-activation-e2e.json).

Native development requires [Tauri's Windows prerequisites](https://v2.tauri.app/start/prerequisites/):
Rust with the MSVC target, the MSVC C++ build tools, a Windows SDK and WebView2.
These are now all present (Visual Studio Build Tools 2022, MSVC v143, WebView2
158). `tauri info` reports the whole toolchain green, and the scripted gate
passes 12/12, including `cargo check --locked`, `cargo test --locked` for both
crates, and `cargo build --locked`, which links
`src-tauri/target/debug/android-fleet-admin-client.exe`. The machine-identity
tests run the DPAPI protect/unprotect round-trip and the multi-threaded
first-launch lock natively, so the Windows-only runtime paths are now exercised.
The visible native demo was subsequently verified (activation → token sign-in →
device create/start/stop, native HTTP 101). Native relaunch evidence is tracked
separately from unit-level DPAPI round trips: two launches using saved activation
reached sign-in with fresh API verification and an unchanged protected identity.
See [`../qa-evidence/phase4-native-relaunch.json`](../qa-evidence/phase4-native-relaunch.json).

The local workstation uses a user-scoped Rust installation. In a new PowerShell
session, set the toolchain paths before running native commands:

```powershell
$tools = "$env:LOCALAPPDATA\ZeloDroid\tools"
$env:RUSTUP_HOME = "$tools\rustup"
$env:CARGO_HOME = "$tools\cargo"
$env:Path = "$env:CARGO_HOME\bin;$env:Path"
```

## Evidence and remaining work

- Frontend: operator/session tests and `npm run build` pass; current counts and
  native limitations are recorded in the phase evidence.
  Simulated-IPC Edge QA (30/30) is a historical result, not rerun after this audit.
- Realtime: the device event stream is unit-tested (18 cases) and exercised by
  the simulated-IPC QA (a synthetic `device.created` event refreshes the
  dashboard). The backend WebSocket (bearer header, `since` cursor replay, 1008
  policy-violation close) is covered by Go integration tests. The Tauri
  WebSocket plugin compiles and links natively; the user-reported native demo
  confirmed HTTP 101. That is not native reconnect/replay, deduplication or ≤2s
  dashboard-latency acceptance. See the audit for remaining transport risks.
- Staging integration: the real local control plane, disposable PostgreSQL
  schema v8, live Firebase exchange, activation, owner-approved transfer,
  suspension, revocation, audit, and canonical persistence pass 37/37 HTTP-level
  checks (evidence above).
- Control plane: activation, single-binding, owner transfer, revocation,
  challenge replay rejection, client-version allowlisting, and the device
  lifecycle (create → start with lease → conflict → worker-capacity 503 →
  restart → stop → state → destroy) are covered by Go integration tests.
- Rust (native): `cargo fmt --check`, `cargo check --locked`, `cargo test
  --locked` (8 machine-identity tests, including the DPAPI protect/unprotect
  round-trip and the multi-threaded first-launch lock), and `cargo build
  --locked` (21.6 MB debug executable) all pass against Visual Studio Build
  Tools 2022 + Windows SDK.
- Machine-proof cross-check: the pure proof logic was also compiled to
  `wasm32-wasip1`, executed via Node WASI and verified with Node crypto (24/24
  checks), and a Rust-generated proof was accepted by the control plane's own
  `verifyMachineProof` (tampered-credential, wrong-operation, and
  tampered-signature negatives rejected). Evidence:
  [`../qa-evidence/phase4-machine-proof-execution.json`](../qa-evidence/phase4-machine-proof-execution.json).
- **Acceptance audit:** [`../docs/phase-04-desktop/pending-work-audit.md`](../docs/phase-04-desktop/pending-work-audit.md)
  tracks Coding Guide steps, the separate admin-entitlement gap, device-detail
  gaps, native evidence and blocking/deferred work. Phase 4 remains partial.
- **Pending/deferred:** successful live licensed-operator password/relaunch E2E,
  admin MFA and global backend enforcement,
  service-account desktop credentials and billing/checkout. Credential Manager
  session persistence is implemented and natively round-trip verified; only a
  live-licensed-operator restore-across-relaunch remains unverified.
- Public legal/support contact, jurisdiction, and retention policy are still
  owner-supplied values and are not invented here.

For development only, `ZELODROID_DESKTOP_STATE_DIR` can redirect the protected
state directory; it does not change the DPAPI user scope.
