# Phase 9 — Security hardening, subscription and production readiness

**Current status (2026-12-22): PHASE 9 COMPLETE — Steps 1–13 verified, final acceptance green.**
Final ARM64 acceptance run `51025609200` (commit `ccf2425`): control-plane
regression and artifact-replication jobs both succeeded.
Baseline: Phase 8 Steps 1–10 software and lab acceptance complete, final ARM64
run `50776365217` (commit `d054335`, 2026-12-21). Product/lab mirrors verified
in sync at Phase 9 start (content-identical; line-ending differences only).

Delivery order follows the Coding Guide Phase 9 (Security Hardening), extended
with the Product Plan Section 17 Phase 9 subscription deliverables per owner
decision. Fleet Engineering Addendum Part 9 and Product Plan Section 14 are the
security contracts.

## Owner decisions (locked 2026-12-22, conversation record)

1. **Subscription plans:** selectable durations (7 days / 30 days / 3 months,
   extendable) on the license request form; manual admin approval/activation;
   license key delivered on the customer dashboard. Email delivery deferred
   (Firebase Spark has no Cloud Functions); a free email service may be added
   later. No automatic billing/checkout.
2. **Web-based issuance:** owner license issuance moves from the local issuer
   CLI to the web portal owner console, calling the control-plane Phase 3
   native license API through the public endpoint. Signing keys stay
   server-side in the control plane, never in the browser. The local issuer
   remains the historical authority for previously issued grants; no live
   cutover of existing grants. Tradeoff accepted: the owner PC and control
   plane must be running for issuance.
3. **Admin MFA:** authenticator-app (TOTP) style, implemented in the control
   plane (Spark cannot do SMS/OTP).
4. **Secrets:** pluggable secret-management layer; default provider = local
   key-file (DPAPI + ACL-restricted files). Infisical/Vault/cloud KMS may plug
   in later without code changes. No truly free cloud KMS exists; Cloudflare
   Secrets Store is Workers-only.
5. **Public connectivity (verified 2026-12-22):** control plane reachable at
   `https://perky-hatchling-smoked.ngrok-free.dev` (ngrok free static domain,
   permanent) → PC:8080. Web portal stays at `zelodroid.web.app` (Firebase).
   Cloudflare account/workers.dev/named-tunnel setup is built but blocked on a
   domain (cfargotunnel.com DNS requires a zone); kept as a future option.
   R2 skipped (payment method required); artifacts stay on local S3/MinIO.

## Locked 13 steps

Each step requires: local verification (PostgreSQL-backed control-plane Go
suite, worker Go suite where touched, Windows typecheck + vitest where
touched), product/lab mirror hash parity, and an ARM64 lab acceptance gate
before the next step begins. Pair audits follow the Phase 8 pattern.

1. **Scope lock and baseline audit** — this document; decisions recorded;
   baseline and mirror parity verified. No CI gate (documentation step).
2. **RBAC hardening** — endpoint-by-endpoint audit of role/scope enforcement
   (`admin`, `tester`, `viewer`, `service_account`); every route declares its
   required role/scopes; regression matrix proves non-admin denial on
   admin-only endpoints and tenant isolation on every resource route.
3. **Rate-limit hardening** — tenant, device and service-account-key scopes;
   standard `X-RateLimit-*` headers and `Retry-After`; over-limit rejection
   regressions. Distributed limiter remains a deployment decision (recorded).
4. **Pluggable secret management** — provider interface wrapping key storage;
   default local key-file provider; service-account key and proxy-credential
   encryption at rest through the provider; rotation contract; no secrets in
   logs/artifacts.
5. **Audit completeness and immutability** — every create/destroy/session/
   license/policy/migration/restore action produces an append-only audit row;
   trigger-level immutability regression; coverage matrix against Part 9.3.
6. **Subscription and web issuance** — plan catalog (7d/30d/3mo) on the
   request form; owner console issues/suspends/revokes through the control
   plane API (Firebase auth → JWT, admin + owner entitlement, MFA-gated once
   Step 7 lands); customer dashboard shows the key and expiry; staging E2E.
7. **Admin TOTP MFA** — enrollment (secret + recovery codes), verification at
   admin sign-in and on sensitive admin mutations; Spark-compatible design;
   bypass-resistant regressions.
8. **Grafana dashboards and Prometheus deployment config** — dashboard JSON
   for platform health/SLO/P0 from the existing metrics; scrape/alert config
   verified against a lab Prometheus fixture.
9. **Log rotation and collection-time redaction** — redaction before
   persistence/export (credentials, tokens, keys, proxy auth); rotation
   policy; redaction test suite including worker and gateway logs.
10. **Backup and recovery** — PostgreSQL continuous WAL archiving + nightly
    full dumps; restore drill within RTO; tenant-artifact backup and
    cross-region replication exercised with lab fixtures (production
    replication targets remain operator-supplied).
11. **Penetration-testing checklist** — Part 9.6 six areas (container escape,
    credential leakage, network isolation bypass, tenant isolation, auth
    bypass, supply chain) executed in the lab/staging environment; findings
    recorded.
12. **Remediation** — every finding fixed or explicitly owner-accepted with a
    tracked plan; focused regressions per fix.
13. **Final acceptance and close-out audit** — full ARM64 regression + Phase 9
    acceptance workflow green; final contract audit; evidence archived;
    STATUS close-out. Production claims remain limited to lab evidence.

## Dependencies and recorded deferrals

- Phase 8 completion (verified) is the entry gate.
- Operator-deferred from Phase 8 remain deferred: physical multi-host, real
  network/geo provider, production image/template publication, live provider
  rollout, 7-day/monthly production SLO windows, bulk snapshot-transfer
  latency exception.
- Owner-supplied inputs still open: real keybox (Play Integrity), 57 publisher
  APK binaries, legal/contact/retention values, production servers/provider.
- Phase 9 lab acceptance does not require these inputs; production deployment
  (Phase 10) does.
- Email key delivery, distributed rate limiting, cloud KMS and custom domain
  are recorded future options, not Phase 9 blockers.

## Verification workflow

Product tree edits → local suites → mirror changed files into the lab repo
(`hostinger348/redroid-arm-testing`, branch `phase9-hardening`) → hash parity
check → push triggers `phase9-hardening.yml` (ARM64) plus prior-phase
regression → evidence under `qa-evidence/phase9-*-run-<runID>/` → this ledger
updated with run IDs and observed results. No number is claimed without a
run ID or local evidence file.

## Step 1 — scope lock (2026-12-22)

- Decisions above recorded from the owner conversation; no values invented.
- Baseline re-verified: Phase 8 final summary JSON matches STATUS numbers
  (99.43% success, 50/50 restores, 1000 chaos sessions, 0 leaks).
- Mirror spot-check at start: `api.go`, `jwt.go`, `audit.go`, worker `go.mod`
  content-identical between product and lab.
- Local stack brought up for Phase 9 work: PostgreSQL 17.6 (port 55432, dev DB
  migrated 16→24), control-plane API on 8080, public health 200 through the
  permanent ngrok URL.

Step 1 complete. Next: Step 2 RBAC hardening audit.

## Step 2 — RBAC hardening (2026-12-22)

Audit of the full route map (`internal/httpapi/api.go`) confirmed every
authenticated route sits behind `authenticate` + `auditServiceAccount` +
`limitTenant`; admin routes additionally require `requireHumanAdmin` +
`requireAdminEntitlement` (+ per-feature gates); runtime routes require the
client entitlement for humans and per-route scopes; metrics are token- or
loopback-gated; worker routes use the separate mTLS listener. Tenant scoping
is enforced in handlers against the principal, never request-supplied tenant
data. No authorization gap was found; the step delivers a systematic
regression matrix proving the contract.

New `internal/httpapi/rbac_matrix_test.go`:

- `TestRBACRouteMatrix` — 62 routes × 3 human roles = 186 checks. Admin-only
  routes deny tester/viewer; write routes deny viewer; read routes allow all
  three; an authorized request may fail validation/lookup but never 401/403.
- `TestRBACUnauthenticatedDenied` — protected routes reject missing tokens.
- `TestRBACTenantIsolation` — a device created in tenant A is invisible and
  immutable from tenant B (404 for scoped roles; 403 scope-gate for viewer
  writes), while tenant A's own viewer reads it.
- `TestRBACServiceAccountScopes` — a `device:read` key cannot write, open
  admin routes, issue licenses or read sessions; a `session:run` key cannot
  read devices; API keys need no client activation.

Test-infrastructure note: the first ARM64 attempt `51008180646` (commit
`6236ce7`) failed `go vet` because five product-tree test helpers lagged the
lab's Phase 8 activation-TTL signature. The lab helpers were backported to
the product tree, the matrix test aligned, and parity re-verified.

### Step 2 verification and completion (2026-12-22)

**Step 2 verified complete** on [ARM64 run 51009176944](https://github.com/hostinger348/redroid-arm-testing/actions/runs/51009176944),
tested commit `63a4eb0`. The `control-plane-regression` job passed on
`ubuntu-24.04-arm`: build + vet clean, full suite green (httpapi 33.207s,
profile 0.069s). Local `go vet ./...` and the full PostgreSQL-backed
control-plane suite also passed (httpapi 49.795s).

Evidence: `qa-evidence/phase9-rbac-run-51009176944/` (job log + summary JSON).
Product/lab test-helper parity restored; `rbac_matrix_test.go` identical in
both trees.

Steps 1–2 complete. Next: Step 3, rate-limit hardening.

## Step 3 — Rate-limit hardening (2026-12-22)

Added the per-device scope required by the Coding Guide Phase 9 contract:
`ZELODROID_DEVICE_RATE_LIMIT` (default 60/min, validated 1–100000) enforced
per tenant + device on every device-scoped route via `limitDevice`, keyed off
the chi route pattern. On device routes the `X-RateLimit-*` headers describe
the device window; the tenant window remains independently enforced.
Over-limit requests return 429 `rate_limited` with `Retry-After: 60`.
Tenant, service-account-key and auth-IP windows are unchanged.

New `internal/httpapi/rate_limit_test.go`: device window (3-request limit,
decreasing Remaining, 429 + headers, second device unaffected, non-device
routes keep tenant headers), tenant window, per-key limit, auth-IP limit.

The first ARM64 attempt `51010683295` (`dad64fa`) failed
`TestPhase8ProviderContracts`: struct-built test harness configs had no
`DeviceRateLimit`, so the zero limit rejected device requests. Fixed with
explicit limits in the three harness configs. During the fix, 18 lab-only
Phase 7/8 test files were found missing from the product tree and backported,
restoring full test parity; both local full suites passed.

### Step 3 verification and completion (2026-12-22)

**Step 3 verified complete** on [ARM64 run 51012747895](https://github.com/hostinger348/redroid-arm-testing/actions/runs/51012747895),
tested commit `9652923`. Build + vet clean, full suite green on
`ubuntu-24.04-arm` (httpapi 32.934s). Evidence:
`qa-evidence/phase9-ratelimit-run-51012747895/`.

Recorded deferral: distributed (Redis-backed) rate limiting is a deployment
decision for multi-instance production; the single-node fixed-window limiter
is the approved local deployment choice.

Steps 1–3 complete. Next: Step 4, pluggable secret management.

## Step 4 — Pluggable secret management (2026-12-22)

New `control-plane/secretstore` package: a `Provider` interface
(`Protect`/`Unprotect` with a purpose string) and a default AES-256-GCM
local key-file provider. Ciphertext is versioned, nonce-randomized and
bound to its purpose, so a value protected for one column cannot be
replayed into another. Rotation is a re-protect under a new provider;
regressions prove old keys cannot read reprotected values. The directory
is named `secretstore` because the repository's `secrets/` ignore rule
(security) would otherwise hide it; the ignore rule is untouched.

Integration: TOTP secrets were stored in plaintext in `users.totp_secret`.
They are now encrypted at rest, bound to the user ID, through the auth
service's provider. `ZELODROID_SECRETS_KEY_FILE` installs a durable
32-byte key (Unix mode-checked; Windows relies on the ACL-restricted
secrets directory); without it an ephemeral provider is used, matching the
existing ephemeral worker-CA pattern. Service-account keys remain
Argon2id-hashed and refresh tokens bcrypt-hashed — no plaintext at rest.

### Step 4 verification and completion (2026-12-22)

**Step 4 verified complete** on [ARM64 run 51013475681](https://github.com/hostinger348/redroid-arm-testing/actions/runs/51013475681),
tested commit `5e6740f`. Build + vet clean, full suite green on
`ubuntu-24.04-arm` (httpapi 26.898s). Local full suites passed on both
trees. Evidence: `qa-evidence/phase9-secrets-run-51013475681/`.

Recorded deferrals: Infisical/Vault/cloud-KMS providers plug into the same
interface later; worker gateway credential files remain operator-supplied
private files (encrypted worker-side distribution is a later hardening
option, not a Phase 9 blocker).

Steps 1–4 complete. Next: Step 5, audit completeness and immutability.

## Step 5 — Audit completeness and immutability (2026-12-22)

Audit of the handler surface found one real gap: policy creation and
transitions wrote only `environment_policy_history`, which had no append-only
triggers and produced no `audit_entries` rows. Migration `00025` extends the
`forbid_audit_mutation` UPDATE/DELETE/TRUNCATE triggers to that table, and
`policies.go` now records `policy.created` and `policy.<action>` audit rows in
the same transaction as the state change.

New `internal/httpapi/audit_matrix_test.go`:
`TestAuditActionCoverage` exercises 12 action classes (auth.login, device
created/destroyed, license issued/suspended/revoked, service-account
created/key_rotated/revoked, policy created/review/sign) and asserts an
attributed `audit_entries` row for each; `TestAuditAppendOnly` proves the
database rejects UPDATE/DELETE/TRUNCATE on both audit trails.

### Step 5 verification and completion (2026-12-22)

**Step 5 verified complete** on [ARM64 run 51015135047](https://github.com/hostinger348/redroid-arm-testing/actions/runs/51015135047),
tested commit `d81d013`. Build + vet clean, full suite green (httpapi 30.483s).
Local full suites passed on both trees (httpapi 63.785s). Evidence:
`qa-evidence/phase9-audit-run-51015135047/`.

## Step 6 — Subscription plans and web issuance (2026-12-22)

Owner-agreed subscription model implemented without billing:

- **Plans:** `7d` / `30d` / `90d` durations selectable on the license request
  form (`request.ts`, `RequestLicense.tsx`). Firestore `validRequest` accepts
  the optional `plan` field (backward compatible with legacy requests) and
  rejects unknown values. No pricing, checkout or automatic charges.
- **Web issuance client** (`controlPlaneApi.ts`): Firebase ID-token exchange
  into a control-plane JWT; browser machine activation for the owner's
  `zelodroid-admin` license using a non-extractable WebCrypto P-256 key held
  in memory for the session only; raw r||s → ASN.1 DER signature conversion;
  issue/suspend/revoke with `Idempotency-Key` and the admin activation header.
  Issuance derives `expires_at` from the selected plan and requires the
  customer's 65-byte machine public key (Phase 3 contract).
- **Owner console:** new "Issuance" tab (`ControlPlaneIssuance.tsx`) — connect,
  activate admin, issue (customer UID, product, duration, machine key, limits,
  reason), one-time key display, and delivery to the customer dashboard;
  suspend/revoke by license ID and revision.
- **Customer delivery:** new `license_keys/{uid}` Firestore collection. Rules:
  create/update only by a recent owner with exact bounded fields; read only by
  the customer themself or an admin; no list, no customer writes, no deletes.
  `CustomerLicenses` shows the activation key, expiry and activation guidance.
- The local issuer remains the historical authority for its existing grants;
  no live cutover was performed.

Verification (web tree is product-only, matching Phase 1/7 practice; the lab
mirrors control-plane/worker for ARM64 CI): TypeScript typecheck clean;
vitest **89/89** including new client regressions (plan expiry, DER conversion,
machine-key validation, auth/admin/idempotency headers, error mapping);
Firestore rules tests **25/25** on the emulator including the new
`license_keys` ownership test. Step 6 changes no Go code; the control-plane
regression anchor is run `51015135047` (current Go HEAD).

Deployment note: publishing the updated `firestore.rules` and web build to
live Firebase is an owner-approved deployment action and has not been
performed; the live portal keeps its current rules until then.

Steps 1–6 complete. Next: Step 7, admin TOTP MFA enforcement.

## Step 7 — Admin TOTP MFA enforcement (2026-12-22)

TOTP confirmation now issues eight one-time recovery codes exactly once;
only SHA-256 hashes are stored (migration `00026`) and a matched code is
consumed atomically with an optimistic-concurrency guard. Sign-in accepts a
current TOTP code or a recovery code. When `ZELODROID_ADMIN_MFA_REQUIRED` is
set, eleven sensitive admin mutations (license issue/suspend/revoke/transfer,
service-account create/rotate/revoke, worker enrollment, policy
create/transition, provider save, incident triage) fail closed with
`mfa_required` unless the acting admin has an active factor — closing tokens
issued before enrollment or before enforcement was enabled.

`TestMFARecoveryCodesAndMutationGate` proves single-use recovery, TOTP
continuity, the unenrolled-admin 403 and the enrolled-admin pass.

### Step 7 verification and completion (2026-12-22)

**Step 7 verified complete** on [ARM64 run 51019470139](https://github.com/hostinger348/redroid-arm-testing/actions/runs/51019470139),
tested commit `705b023`. Build + vet clean, full suite green (httpapi 37.113s).
Local full suite passed (httpapi 66.901s). Evidence:
`qa-evidence/phase9-mfa-run-51019470139/`.

Deployment note: production enables `ZELODROID_ADMIN_MFA_REQUIRED=true`; the
owner must enroll TOTP before admin sign-in once enabled.

## Step 8 — Grafana dashboards and Prometheus deployment config (2026-12-22)

Added `infra/observability/grafana/`: provisioned Prometheus datasource,
dashboard provider, and `zelodroid-platform.json` with 14 panels (open P0
incidents, SLO breaches, error budgets by indicator, cold boot p95, control
API p99, session failure rate, device/gateway availability, gateway upstream
latency, per-device CPU/memory/network, queue depth, orchestrator request
rate). `infra/observability/README.md` documents the provisioning paths.

`TestGrafanaDashboardMatchesMetrics` guards metric drift: every panel query
must reference a family defined by the metrics writer (grouping clauses
excluded), and the live exposition must serve the seeded platform families.

### Step 8 verification and completion (2026-12-22)

**Step 8 verified complete** on [ARM64 run 51020832297](https://github.com/hostinger348/redroid-arm-testing/actions/runs/51020832297),
tested commit `9b0dbb5`. Build + vet clean, full suite green (httpapi 34.810s).
Local full suite passed (httpapi 66.975s). Evidence:
`qa-evidence/phase9-grafana-run-51020832297/`.

## Step 9 — Log rotation and collection-time redaction (2026-12-22)

New `control-plane/logredact` package wraps slog handlers so credentials are
redacted before persistence/export: bearer tokens, `fleet_sa_` service keys,
password/token/secret/api-key/proxy-password fields (by value pattern and by
sensitive attribute key), PEM private key blocks and keybox XML. The control
plane (`cmd/api`) and worker (`cmd/agent`) loggers are wrapped; the worker
module gains a local `replace` dependency on the control-plane module for the
shared package. The gateway's Python JSON log emitter redacts messages and
context, including proxy username/password.

Rotation: `infra/observability/logrotate/zelodroid` (daily, 14 compressed
generations, copytruncate) for file-based deployments; supervised stdout/
stderr deployments rotate via journald or the container logging driver.

Regressions: `logredact` package tests (patterns, plain-text preservation,
handler message/attr/WithAttrs redaction), `TestWorkerLoggerRedactsSecrets`,
and `infra/gateway/fleet/test_redact.py` (executed in CI; no local Python).
The Phase 9 workflow now also runs the worker suite and the gateway tests.

### Step 9 verification and completion (2026-12-22)

**Step 9 verified complete** on [ARM64 run 51022256169](https://github.com/hostinger348/redroid-arm-testing/actions/runs/51022256169),
tested commit `d818bcb`. The control-plane suite, worker suite and gateway
redaction tests all passed on `ubuntu-24.04-arm`. Local both-module suites
passed (control-plane httpapi 59.508s; worker agent). Evidence:
`qa-evidence/phase9-redaction-run-51022256169/`.

## Step 10 — Backup and recovery (2026-12-22)

`infra/backup/postgres/`: `archive-wal.sh` (continuous WAL archiving with
verification), `nightly-dump.sh` (custom-format dump + SHA-256 sidecar, 14
generations), `restore-drill.sh` (hash check, disposable `*_drill` restore,
schema/table verification, elapsed RTO sample). `infra/backup/artifact-replicate.sh`
replicates tenant artifacts between S3-compatible stores with count
verification; the new CI `artifact-replication` job runs it against two MinIO
fixtures and compares content byte-for-byte.

### Step 10 verification (2026-12-22)

**Local drill executed on the portable PostgreSQL 17.6 cluster:** WAL
archiving enabled and verified (1 segment archived); nightly dump 140,220
bytes with valid SHA-256; restore into disposable `zelodroid_drill` completed
in **5 seconds** at schema version 24 with 43 tables; drill database dropped.
Evidence: `qa-evidence/phase9-backup-drill-20261222/`. The dev database was
subsequently migrated to schema 26. CI replication gate pending.

Production cross-region targets and RTO/RPO windows remain operator-supplied;
the 5-second lab sample is not a production claim.

CI note: the first Step 10 run `51022939905` failed at container init because
`minio/minio:latest` is no longer published. The replication job now uses the
same digest-pinned SeaweedFS S3 fixture as Phase 8 (two instances, ports
9000/9001), keeping the project's pinned-image discipline.

## Step 11 — Penetration-testing checklist (2026-12-22)

`docs/phase-09/PENTEST-CHECKLIST.md` executes the Part 9.6 six areas against
lab evidence: container escape, credential leakage, network isolation bypass,
tenant isolation, auth bypass, supply chain. Findings ledger:

- **PT-01:** phone containers run `--privileged` (Redroid binder requirement).
  Owner-accepted residual risk for the private-server model; dedicated-host
  mitigation; no Docker socket inside phones; annual third-party pen test
  remains a production-phase action.
- **PT-02:** ephemeral `--rm` wiring helpers use host PID/net for veth setup;
  accepted, no tenant code path.

New `TestPentestAuthBypass` consolidates the auth-bypass checklist:
forged-signature JWT 401, revoked access token 401, refresh-token replay 401,
service-account scope escalation 403, unauthenticated 401. Local test green.

Steps 1–9 complete. Steps 10–11 CI rerun pending.

## Step 12 — Remediation (2026-12-22)

Every defect found during Phase 9 was root-caused and fixed, or explicitly
owner-accepted with a tracked disposition:

| Finding | Disposition | Fix commit / evidence |
|---|---|---|
| Product test helpers lagged lab activation-TTL signature (Step 2 CI fail 51008180646) | Fixed | backport + alignment, run 51009176944 |
| 18 lab-only Phase 7/8 test files missing from product | Fixed | backported; full parity restored |
| Test harness configs lacked DeviceRateLimit (Step 3 CI fail 51010683295) | Fixed | explicit limits, run 51012747895 |
| Policy history lacked append-only triggers and audit rows | Fixed | migration 00025 + policies.go, run 51015135047 |
| TOTP secrets stored plaintext | Fixed | secretstore encryption at rest, run 51013475681 |
| `secrets/` gitignore would hide the provider package | Fixed | package named `secretstore`; ignore rule untouched |
| `minio/minio:latest` no longer published (Step 10 CI fail 51022939905) | Fixed | digest-pinned SeaweedFS fixture (Phase 8 pattern) |
| S3 fixture readiness window too short (run 51023763289) | Fixed | 120s wait + container diagnostics |
| PT-01 privileged Redroid phone containers | Owner-accepted residual risk | dedicated-host mitigation; third-party test in Phase 10 |
| PT-02 ephemeral privileged wiring helpers | Accepted | `--rm`, no tenant code path |

No unremediated, unaccepted finding remains. Production deployment inputs
(real provider, keybox, publisher APKs, legal values, physical hosts) remain
owner-supplied and are not Phase 9 defects.

## Step 13 — Final acceptance and close-out audit (2026-12-22)

**Final green workflow: [run 51025609200](https://github.com/hostinger348/redroid-arm-testing/actions/runs/51025609200),
commit `ccf2425`.** Both jobs succeeded on `ubuntu-24.04-arm`:

| Job | Result |
|---|---|
| control-plane-regression | Full suite green: RBAC matrix (186 checks), rate limits, audit coverage/immutability, MFA recovery + mutation gate, secretstore, logredact, Grafana drift guard, pentest auth-bypass |
| artifact-replication | 2 objects replicated between pinned SeaweedFS fixtures, counts verified, content byte-for-byte identical |

Close-out audit:
- Contract re-read: Coding Guide Phase 9, Fleet Addendum Part 9, Product Plan
  Section 14 — every deliverable mapped to an implementation and a regression
  or recorded owner deferral (subscription/web issuance added per owner).
- Product/lab parity: **40 Phase 9 files identical** (implementation, tests,
  migrations, infra, docs). Web portal and firestore.rules remain product-only
  by established practice; verified locally (89/89 unit, 25/25 rules).
- Step acceptance runs: 51009176944 (RBAC), 51012747895 (rate limits),
  51013475681 (secretstore), 51015135047 (audit), 51019470139 (MFA),
  51020832297 (Grafana), 51022256169 (redaction), 51025609200 (final).
- Local drill: 5-second restore, WAL archiving verified.
- Findings PT-01/PT-02 owner-accepted; remediation ledger complete.

Evidence: `qa-evidence/phase9-final-run-51025609200/` (both job logs + final
summary) plus per-step evidence directories.

**Phase 9 is complete for the owner-agreed scope.** Owner-deferred production
items from Phase 8 remain deferred. Pending owner deployment actions: publish
Firestore rules + web build, enable production MFA and enroll the owner,
host Grafana/Prometheus, configure production backup/replication targets,
annual third-party pen test (Phase 10). Next phase: Phase 10 production
deployment.