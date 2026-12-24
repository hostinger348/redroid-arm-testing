# Phase 10 — Production deployment: locked scope

**Status (2026-12-22): SCOPE LOCKED — execution awaits owner green signal. No code written.**
Sources: `ZeloDroid_Coding_Guide.md` Phase 10 (steps 1–8 + verification criteria);
`ZeloDroid_Fleet_Engineering_Addendum.md` Parts 14–15; `ZeloDroid_Windows_First_Product_Plan.md`
Section 17 Phase 9 exit condition; `docs/phase-09/STATUS.md` carry-over ledger.

## Entry gate

- Phase 9 COMPLETE: final ARM64 run `51025609200` (commit `ccf2425`), both jobs green.
- Phase 8 lab acceptance: run `50776365217` (commit `d054335`).
- Web portal redesign accepted by owner 2026-12-22; live build deployed to
  `https://zelodroid-cloud.web.app`; Firestore rules live.

## Objective (Coding Guide Phase 10)

Put the full platform into production with a CI/CD pipeline, chaos and load test
verification, a disaster-recovery drill, release management, and incident-response
documentation. Product Plan exit condition: an approved production release can be
deployed, monitored, rolled back and recovered with documented evidence.

## Locked 12 steps

Each executable step requires local verification, product/lab mirror hash parity,
and an ARM64 lab acceptance gate before the next step begins (Phase 9 pattern).
Steps marked **OWNER** cannot complete without the listed owner-supplied input.

1. **Scope lock and production-readiness audit** — this document; read-only inventory
   of production gaps: host topology, TLS/public endpoint, durable secrets custody,
   worker-CA persistence, MFA enforcement state, observability hosting, backup targets,
   Windows signing state, legal/support gaps. Owner decision list recorded. No CI gate.
2. **Production configuration and key custody** — durable `ZELODROID_SECRETS_KEY_FILE`
   and worker-CA file procedures; backup encryption-key procedure (Product Plan Phase 9);
   restart-survival regression for encrypted enrollments/TOTP; production env checklist.
   **OWNER:** key custody location and backup-key procedure approval.
3. **CI/CD release pipeline (control plane, worker, CLI)** — GitHub Actions workflow that
   builds, tests and produces deployable artifacts from a clean repository; extends the
   existing phase workflows into a release pipeline with version tags.
4. **Windows client build and sign workflow** — reproducible Windows build in CI;
   signing with owner-supplied certificate, or a recorded unsigned-release exception
   with SmartScreen guidance. **OWNER:** signing identity/certificate decision.
5. **Chaos suite in the pipeline** — Addendum 14.4 five scenarios (gateway kill, phone
   kill, gateway/upstream partition, DB connection loss, worker kill) as a regression
   gate; fail-closed and zero-leak invariants from Phase 8 re-proven.
6. **Load test in the pipeline** — five parallel devices for one hour plus fifty
   sequential snapshot-boot sessions; SLO targets per Addendum 14.5 (99% success,
   snapshot boot <15s p95, cold boot <90s p95, zero leaks).
7. **Production observability hosting** — deploy Prometheus + Grafana with the Phase 9
   provisioned dashboards/alerts to the production target; alert routing verified with
   live metrics. **OWNER:** production host/target decision.
8. **Production backup, replication and full DR drill** — WAL archiving + nightly dumps
   to an offsite target; artifact replication to a second store/region; restore the
   control-plane database within RTO and artifacts within RPO; document results.
   **OWNER:** offsite targets and RPO/RTO windows.
9. **Release management** — changelog, version tagging, release checklist, rollback
   procedure (policy canary/rollback from Product Plan Phase 8), artifact provenance.
10. **Incident-response runbook and tabletop drill** — failure classification (zero-leak
    = P0), escalation paths, recovery procedures; documented tabletop exercise.
11. **Production cutover and release** — deploy the approved release; enable
    `ZELODROID_ADMIN_MFA_REQUIRED=true` after owner TOTP enrollment; verify public
    endpoints and activation/issuance smoke; publish legal/contact/retention values and
    the customer-support workflow. **OWNER:** MFA enrollment, legal values, support
    workflow, cutover approval, production host.
12. **Final acceptance and close-out** — full ARM64 regression + release pipeline green;
    DR evidence archived; production SLO measurement windows started (7-day/monthly);
    annual third-party penetration test scheduled or recorded as owner disposition
    (PT-01 mitigation); STATUS close-out.

## Dependencies

Entry dependencies (verified): Phase 8 + Phase 9 completion; product/lab parity workflow.

Owner-supplied inputs still open (carried from Phase 8/9 ledgers):

| Input | Blocks steps |
|---|---|
| Production host/provider (control plane, PostgreSQL, artifact store, observability) | 2, 7, 8, 11 |
| Custom domain + TLS decision (ngrok static URL live today; Cloudflare tunnel option needs a domain) | 11 (optional earlier) |
| Durable secrets key custody + backup encryption-key procedure | 2, 8 |
| Owner TOTP enrollment + MFA enforcement approval | 11 |
| Windows code-signing certificate or recorded unsigned exception | 4, 11 |
| Offsite backup/replication targets + RPO/RTO windows | 8 |
| Legal/contact/retention published values + customer-support workflow | 11 |
| Real keybox (Play Integrity) and 57 publisher APK binaries | production image/template publication (Phase 8 deferral; not a pipeline blocker) |
| Annual third-party penetration test vendor/schedule | 12 |

Recorded owner exceptions (do not re-litigate without owner):

- No payment provider, checkout, invoices or automatic billing: manual duration-based
  subscriptions (Phase 9 decision). Product Plan Phase 9 "payment/subscription provider
  integration" and "usage invoices" are satisfied by the manual model plus owner-console
  usage reporting, or explicitly deferred — owner to confirm which at Step 1.
- Single-node fixed-window rate limiter approved; distributed limiter is a later
  multi-instance deployment decision.
- PC-based control plane with ngrok public endpoint accepted in Phase 9 (owner PC must
  run for issuance); Step 1 re-confirms whether production keeps this topology.
- PT-01 privileged Redroid containers: owner-accepted residual risk; dedicated-host
  mitigation; third-party pen test remains a Phase 10 action.
- Phase 8 deferrals remain deferred unless owner lifts them: physical multi-host, real
  network/geo provider, production image/template publication, live provider rollout,
  7-day/monthly production SLO windows (measurement starts at Step 12), bulk
  snapshot-transfer latency exception.

## Verification criteria (Coding Guide Phase 10, verbatim intent)

- The CI/CD pipeline produces a deployable artifact from a clean repository.
- A chaos test simulating a gateway crash results in the fail-closed behavior documented
  in Phase 8.
- A load test of five parallel devices for one hour meets the SLO targets.
- The disaster-recovery drill restores the control-plane database within the RTO and the
  artifact store within the RPO.
- The incident-response runbook is complete and the tabletop drill is documented.
- Addendum 14.5 invariants hold: zero network leaks (any leak = P0), snapshot boot <15s
  p95, cold boot <90s p95, 99% session success on healthy infrastructure.

## Verification workflow

Product tree edits → local suites (PostgreSQL-backed control-plane, worker, gateway,
Windows typecheck/vitest where touched) → mirror changed files into
`hostinger348/redroid-arm-testing` (new branch `phase10-production`) → hash parity →
push triggers the release/acceptance workflow on ARM64 → evidence under
`qa-evidence/phase10-*-run-<runID>/` → this ledger updated with run IDs and observed
results. No number claimed without a run ID or local evidence file.

## First step after green signal

**Step 1 — production-readiness audit (read-only).** Inventory the live stack against
the dependency table: current env/config of the running control plane, secrets and
worker-CA persistence state, MFA flag state, ngrok/TLS state, backup script targets,
observability hosting state, Windows signing state, legal/support gaps; produce the
owner decision list with recommended defaults. No code, no deployment, no CI run
during Step 1; its output is the audit record appended to this document.

## Step 1 — production-readiness audit (2026-12-22, owner green signal "okay start kro")

Read-only inventory. No code, configuration, deployment or CI change was made.
Secret file contents were never read or echoed; only file names were listed.

### Verified live

| Item | Observed evidence |
|---|---|
| Control plane | `zelodroid-api.exe` running; `GET /health` = `{"status":"ok","version":"dev","commit":"none",...,"database":{"status":"ok","schema_version":26}}`; uptime ~3.2h at audit |
| Public endpoint | `https://perky-hatchling-smoked.ngrok-free.dev/health` = HTTP 200 (ngrok process running) |
| PostgreSQL | 17.6 cluster running on 127.0.0.1:55432; schema 26; `archive_mode=on`; `archive_command` copies WAL to `%LOCALAPPDATA%\ZeloDroid\pgarchive` (1 segment present) |
| Dumps | `%LOCALAPPDATA%\ZeloDroid\pgdumps` holds exactly one drill dump (140,220 bytes + SHA-256 sidecar, 2026-12-22); no scheduled nightly task (scheduled-task scan found none) |
| Web portal | live build + Firestore rules deployed 2026-12-22 (redesign accepted) |
| Observability config | `infra/observability/prometheus.yml` (scrape 127.0.0.1:8080 `/v1/health/metrics`), `alerts.yml`, Grafana provisioning + 14-panel dashboard present |
| Worker deploy assets | `infra/deploy/worker-agent.service`; compose files for base/gateway/redroid |
| Local issuer | issuer store present (historical grant authority; no cutover planned) |
| Logs | file-based `control-plane-api.log` / `-err.log` under `%LOCALAPPDATA%\ZeloDroid\logs` |

### Gaps found (production blockers or owner decisions)

1. **Ephemeral secrets provider:** no `ZELODROID_SECRETS_KEY_FILE` key file exists in the
   ACL secrets directory → running API uses the ephemeral AES provider; TOTP ciphertext
   would not survive a restart under a new key.
2. **Ephemeral worker CA:** no worker CA cert/key files in the secrets directory →
   enrolled workers would not survive an API restart (README default is ephemeral CA).
3. **MFA not enrolled:** `SELECT count(*) FROM users WHERE totp_secret IS NOT NULL` = 0.
   The enforcement flag is process env and not readable from outside; enabling
   `ZELODROID_ADMIN_MFA_REQUIRED` before owner enrollment would lock admin out.
4. **CSP blocks web issuance:** live `firebase.json` CSP `connect-src` allows only
   `'self'` + `https://*.googleapis.com`; the ngrok control-plane origin is absent, so
   browser-to-control-plane issuance from the live portal is CSP-blocked.
5. **No release identity:** API reports `version:"dev", commit:"none"`; no version tags,
   changelog or release checklist in use.
6. **No Windows installer/signing pipeline:** `src-tauri/tauri.conf.json` has
   `bundle.active:false` and no signing configuration; desktop scripts build web assets
   only (`tauri` passthrough).
7. **No release CI/CD:** lab workflows are phase regressions only; nothing produces
   deployable control-plane/worker/CLI artifacts from a clean repo, and no Windows
   build/sign workflow exists.
8. **Backup is local-only and manual:** WAL archive and the single dump live on the same
   PC; no offsite target, no schedule, no agreed RPO/RTO; artifact replication exercised
   only against CI fixtures.
9. **Observability not hosted:** nothing listening on 9090/3000; configs ready but no
   production Prometheus/Grafana deployment; scrape target assumes same-host API.
10. **Single-host topology:** PostgreSQL, API, ngrok, issuer all on the owner PC — single
    point of failure; Phase 8 physical multi-host deferral still open.
11. **Legal/support unpublished:** privacy notice states independent privacy contact,
    retention period and operator legal details are not published; no customer-support
    workflow or incident runbook exists yet.
12. **Domain/TLS:** ngrok free static URL provides TLS today; custom domain optional;
    Cloudflare named-tunnel path remains blocked on a domain (dormant).
13. **Third-party pen test unscheduled** (PT-01 mitigation, annual).
14. **Keybox + 57 publisher APKs** still owner-supplied (production image publication
    deferral; not a pipeline blocker).
15. **Windows log rotation:** logrotate template is Linux-oriented; the Windows file logs
    have no rotation applied.

### Owner decision list (recommended defaults for first production release)

| # | Decision | Recommended default |
|---|---|---|
| D1 | Production hosting topology | Keep owner-PC production for the first release (Phase 9 accepted tradeoff) with PT-01 dedicated-host mitigation; plan a dedicated ARM64 host later |
| D2 | Domain/TLS | Keep ngrok static URL for first release; custom domain later (also unblocks Cloudflare option) |
| D3 | Secrets + worker-CA custody | Create durable key file and worker CA files in the ACL secrets directory; owner-held offline encrypted backup of key material |
| D4 | MFA | Owner enrolls TOTP first; enable `ZELODROID_ADMIN_MFA_REQUIRED=true` only at cutover after enrollment |
| D5 | Windows signing | Recorded unsigned-release exception with SmartScreen guidance for first release; certificate procurement later (cost decision) |
| D6 | Backup targets + RPO/RTO | Second local disk + owner-held encrypted external copy initially; propose RPO 24h / RTO 1h for approval; cloud cross-region later |
| D7 | Legal + support | Owner supplies contact email, retention period, operator identity; support = documented manual email workflow |
| D8 | Third-party pen test | Schedule annual test (vendor/budget owner) or record a dated deferral |
| D9 | Usage reports (Product Plan Phase 9) | Confirm manual-model exception: owner-console counts + audit as usage reporting; no invoices |
| D10 | SLO measurement | Start 7-day production window at cutover; monthly window after |

**Step 1 complete.** Next: Step 2 (production configuration and key custody) after owner
answers D1–D10 (or accepts the recommended defaults) and gives the green signal.

## Owner decisions accepted (2026-12-22)

Owner replied "defaults accept" — D1–D10 recommended defaults are locked as recorded
in the Step 1 decision table. Step 2 executed under the Phase 10 green signal
("okay start kro") as a continuous assignment.

## Step 2 — production configuration and key custody (2026-12-22)

Deliverables:

- `cmd/keygen` gains `-secrets-out` (raw 32-byte secretstore key, refuses overwrite
  without `-force`) and `-out ""` to skip JWT generation.
- Durable custody live: `secrets\control-plane-secrets.key` generated; worker CA
  persisted to `secrets\worker-ca.pem` / `worker-ca-key.pem` by the API startup;
  ACL verified (SYSTEM + owner only).
- Persistent launcher `tools\start-zelodroid-api.ps1` (refuses double start; env from
  secret files; MFA enforcement deliberately unset until D4 cutover enrollment).
- Restart-survival regressions: `secretstore.TestKeyFileSurvivesRestart` (same key
  file opens ciphertext after a simulated restart; a different key fails closed) and
  `worker.TestCAFilesSurviveReload` + `TestCARequiresBothFiles` (worker certificate
  issued before restart verifies under the reloaded CA).
- Procedures documented: `docs/phase-10/KEY-CUSTODY.md` (inventory, offline encrypted
  owner-held backup, rotation, backup encryption-key procedure) and
  `docs/phase-10/PRODUCTION-ENV.md` (env checklist, restart procedure, cutover items).

Verification:

- Local: `go vet ./...` clean; full control-plane suite green (httpapi 66.870s;
  secretstore, worker, profile, logredact ok). An earlier parallel-package run hit a
  one-off 11-minute httpapi stall; two subsequent full runs passed (80.065s isolated,
  66.870s full) — recorded, not reproduced.
- Live: API restarted twice under the launcher (PIDs 23740 then 2744); `/health` ok
  schema 26 both times; public ngrok `/health` 200; `worker-ca.pem` SHA-256 identical
  across restarts; zero ephemeral-provider/CA warnings in the fresh log.
- Mirror: 6 files hash-identical product/lab on branch `phase10-production`
  (commit `7754d80`); hardening workflow trigger extended to the new branch.
- CI gate: run `51082244024` (commit `7754d80`) — **success**, both jobs
  (`control-plane-regression`, `artifact-replication`). Evidence:
  `qa-evidence/phase10-step2-run-51082244024/` (workflow log + summary JSON).

**Step 2 complete.** Next: Step 3, release CI/CD pipeline.

## Step 3 — release CI/CD pipeline (2026-12-22, in progress)

New lab workflow `.github/workflows/phase10-release.yml` (triggers:
`phase10-production` pushes, `v*` tags, manual dispatch):

- `regression` job on `ubuntu-24.04-arm`: control-plane build + vet + full
  PostgreSQL-backed suite, worker suite, gateway redaction tests (same contract
  as the Phase 9 gate).
- `release-artifacts` job (needs regression): builds the deploy kit
  (`zelodroid-api`, `zelodroid-cli`, `zelodroid-migrate`, `zelodroid-keygen`)
  with `buildinfo` version/commit/build-time ldflags, plus `zelodroid-worker`;
  writes `SHA256SUMS`; uploads `zelodroid-release-<version>` (tag name on tags,
  `0.0.0-<sha7>` on branch pushes). Fails if artifacts are missing.
- Deploy stays a manual, documented gate per D1 (owner-PC production):
  `PRODUCTION-ENV.md` "Deploy procedure" — checksum verification, migrate,
  launcher restart, `/health` version check, worker `-agent-version`, changelog
  and rollback by previous approved artifact.

Worker provenance uses the existing `-agent-version` flag; no new worker
package was added.

Verification: run `51083211332` (commit `6c21840`) — **success**, both jobs
(`regression`, `release-artifacts`). Downloaded artifact
`zelodroid-release-0.0.0-6c21840`: all five binaries verify against
`SHA256SUMS`; `zelodroid-api` contains the stamped version `0.0.0-6c21840` and
the full commit SHA (ldflags provenance proven). Evidence:
`qa-evidence/phase10-step3-run-51083211332/` (workflow log, summary JSON,
artifact + checksum verification).

**Step 3 complete.** Next: Step 4, Windows client build and sign workflow.

## Step 4 — Windows client build and sign (2026-12-22, in progress)

- Product: `src-tauri/tauri.conf.json` bundle enabled with NSIS target (was
  `active:false`); first release unsigned per D5 (recorded exception with
  SmartScreen guidance); signing step activates only when certificate secrets
  are supplied later.
- Lab: desktop source mirrored (excluding `node_modules`, `target`, `dist`,
  generated dirs) so CI can build from a clean repository; new
  `phase10-windows.yml` on `windows-latest`: npm ci → typecheck → vitest →
  Rust toolchain → `tauri build` → NSIS installer artifact + checksums;
  optional signtool step guarded by certificate secrets.

Verification: run `51084281390` (commit `c0be5a9`) — **success**
(`windows-client`). Downloaded `ZeloDroid Desktop_0.1.0_x64-setup.exe`
(3,654,237 bytes) verifies against `SHA256SUMS`; Authenticode status
**NotSigned**, matching the D5 recorded unsigned exception. The first
checksums file was written with CRLF (sha256sum -c failed on CR); the workflow
now writes LF and the archived artifact verifies after CR stripping — defect
fixed in `phase10-windows.yml`. Evidence:
`qa-evidence/phase10-step4-run-51084281390/`.

**Step 4 complete.** Next: Step 5, chaos suite in the pipeline.

## Step 5 — chaos suite in the pipeline (2026-12-22, in progress)

`phase10-release.yml` gains a `chaos-regression` job on `ubuntu-24.04-arm`
running the existing Phase 8 acceptance harness in `smoke` mode, which executes
all five Addendum 14.4 chaos scenarios (gateway kill, phone kill,
gateway/upstream partition, DB connection loss, worker kill) plus a 30-second
load and two snapshot restores, asserting the Phase 8 fail-closed and
zero-leak invariants. `release-artifacts` now needs both `regression` and
`chaos-regression`. Evidence uploaded per run.

Verification: run `51085792060` (commit `90aac13`) — **success**, all three jobs
(`regression`, `chaos-regression`, `release-artifacts`). Chaos evidence: all
five scenarios 5/5 sessions passed with **0 leaks** and `completed:true`
(gateway, phone, partition, database, worker); smoke load 10/10 passed 0 leaks;
smoke snapshots 2/2 passed, snapshot boot p95 5.94s, restore p95 6.55s.
Evidence: `qa-evidence/phase10-step5-run-51085792060/` (workflow log, summary
JSON, per-scenario chaos JSONs).

**Step 5 complete.** Next: Step 6, load test in the pipeline.

## Step 6 — load and snapshot acceptance in the pipeline (2026-12-22, in progress)

New `phase10-acceptance.yml` (triggers: `v*` tags and manual dispatch — a
one-hour load on every branch push would be wasteful):

- `load-acceptance`: `ZELODROID_ACCEPTANCE_MODE=load` → five parallel devices
  for 3600s (Addendum 14.3), SLO evaluation per 14.5.
- `snapshot-acceptance`: mode `snapshots` → 50 sequential snapshot-boot
  restores; snapshot boot p95 < 15s target.
- Both upload evidence artifacts; the release checklist (Step 9) requires both
  green on the release tag before deploy.

CI gate: manual dispatch on `phase10-production`; result recorded below.

Verification: run `51088610783` (branch `phase10-acceptance`, commit `7468e1a`)
— **success**, both jobs. Load: 1025 sessions in 3607s, 1023 passed
(**99.80%**, target 99, healthy; 2 individual session failures recorded as
violations), **0 leaks**, cold boot p95 26.90s (<90), all API p99 samples
≤250ms (<500), artifact upload 100%, platform uptime 100%. Snapshots: 50/50
passed, 0 leaks, snapshot boot p95 **4.73s** (<15), end-to-end restore p95
5.53s. Evidence: `qa-evidence/phase10-step6-run-51088610783/`.

**Step 6 complete.** Next: Step 7, production observability hosting.

## Step 7 — production observability hosting (2026-12-22, in progress)

D1 keeps production on the owner PC; no local Docker exists, so Prometheus and
Grafana run as pinned standalone Windows binaries (Prometheus v3.17.0,
Grafana v13.4.1, official releases) under `%LOCALAPPDATA%\ZeloDroid\tools\`,
with the Phase 9 provisioned datasource, alerts and 14-panel dashboard.
Launchers persist beside the API launcher; admin password stored in the ACL
secrets directory. Ops-only step: verification is live endpoint + dashboard +
scrape-target evidence, recorded below; no repository code change, so no CI
gate (documentation/ops precedent from Step 1).

Verification (live, 2026-12-22): Prometheus v3.17.0 `/-/ready` = 200; scrape
target `zelodroid-control-plane` health **up**; Grafana v13.4.1 `/api/health`
database ok; provisioned dashboard **ZeloDroid Platform Health, 14 panels**
(uid `zelodroid-platform`) in folder ZeloDroid. Both bind loopback only;
launcher `tools\start-zelodroid-observability.ps1` (double-start guard,
Grafana admin password generated into the ACL secrets dir). Windows
provisioning copies live under `tools\grafana-provisioning` (dashboard provider
path points at the product dashboard directory); the product Linux
provisioning contract is untouched. Evidence:
`qa-evidence/phase10-step7-observability-20261222/live-verification.txt`.

**Step 7 complete.** Next: Step 8, production backup, replication and DR drill.

## Step 8 — backup, replication and DR drill (2026-12-22, in progress)

- D6 adjustment (audit finding: only C: drive exists, 18.8GB free): local
  replica directory on C: plus the owner-held encrypted external copy as the
  true offsite; RPO 24h / RTO 1h proposed targets retained. Flagged to owner.
- Nightly dump scheduled via Windows Task Scheduler using
  `tools\nightly-backup.sh` (dump + SHA-256 + replica copy of dumps and WAL).
- DB DR drill: `restore-drill.sh` on the latest nightly dump into a disposable
  `*_drill` database; elapsed seconds recorded as the RTO sample.
- Artifact DR drill: local SeaweedFS source/replica pair (pinned Windows
  release) exercised through `artifact-replicate.sh`; the script gains an
  rclone fallback because no AWS CLI exists on this PC (CI keeps the AWS path);
  replica content compared byte-for-byte after restore. Production artifact
  store remains operator-supplied (Phase 8/9 deferral) — recorded, not claimed.

Verification (2026-12-22):

- Nightly backup executed: dump 142,086 bytes + SHA-256 sidecar; replica copy
  of dumps and WAL under `%LOCALAPPDATA%\ZeloDroid\replica`. Scheduled task
  `ZeloDroidNightlyBackup` daily 02:00, status Ready, next run 2026-12-23.
- DB DR drill (twice): restore into disposable `zelodroid_drill`, schema 26,
  43 tables, **5s** then **3s** elapsed — inside the proposed 1h RTO.
- Artifact DR drill: `{"replicated":true,"objects":2}` and
  `{"artifact_drill":"ok","objects":2,"byte_identical":true}`; fixtures stopped
  afterwards. Two script defects found and fixed during the drill: SeaweedFS
  advertised the machine IP (added `-ip=127.0.0.1`), and the rclone object
  count used `wc -l` on a JSON array (now `grep -c '"Path":'` with
  `--files-only`); rclone bool flags take no value.
- Evidence: `qa-evidence/phase10-step8-drill-20261222/` (nightly backup log,
  restore drill log, artifact drill log, scheduled-task state).
- CI gate: the replication script change is exercised by the hardening
  workflow's AWS-CLI replication job on push; result recorded below.

CI gate results: hardening run `51108080755` — success (`control-plane-regression`,
`artifact-replication` with the AWS CLI path, proving the rclone fallback did
not regress CI); release pipeline run `51108081044` — success (`regression`,
`chaos-regression`, `release-artifacts`). Summaries archived beside the drill
evidence.

**Step 8 complete.** Next: Step 9, release management.

## Step 9 — release management (2026-12-22, in progress)

- `CHANGELOG.md` (product root) records releases with evidence run IDs.
- `docs/phase-10/RELEASE-CHECKLIST.md`: pre-tag gates, deploy procedure
  reference (PRODUCTION-ENV.md), rollback, post-deploy smoke, evidence archive.
- Versioning: semver tags `v*` on the lab repo trigger the release pipeline,
  the Windows build and the load/snapshot acceptance; artifacts carry the tag
  name and `buildinfo` provenance; `ZELODROID_ACTIVATION_VERSIONS` pins the
  released identifier at deploy.
- Verification: release-candidate tag `v0.1.0-rc.1` exercises the tag triggers;
  results recorded below. The production tag itself is cut at cutover (Step 11)
  after owner approvals.

## Cutover prerequisites executed early (owner-approved 2026-12-22)

Owner decisions received: contact email `zelodroid.cloud@gmail.com`; retention
12 months after closure; operator identity "ZeloDroid, Pakistan"; CSP fix +
redeploy approved; TOTP enrollment "abhi".

- **CSP:** live `connect-src` now includes the ngrok control-plane origin
  (firebase.json, deployed; header verified live).
- **CORS gap found and fixed:** the control plane had NO CORS middleware, so
  every browser call was blocked (Phase 9 mocked tests never exercised this).
  Added config-driven allow-list `ZELODROID_CORS_ORIGINS` (defaults: portal
  web.app + firebaseapp.com + local dev), preflight answered before auth,
  regressions `cors_test.go` (allowed / unlisted / pre-auth preflight).
- **ngrok free edge interstitial:** browser GETs received an HTML warning page
  without CORS headers; client now sends `ngrok-skip-browser-warning` and the
  server allow-list includes it. Verified: preflight 204 + headers via ngrok.
- **Owner role gap found and fixed:** the owner Firebase UID held only a
  `tester` membership in the control plane, so `requireHumanAdmin` denied MFA
  and issuance (403). Operator SQL elevated the owner's own membership to
  `admin` in their own tenant (UPDATE 1, recorded here; no other identity
  touched). Web issuance/MFA now reachable for the owner.
- **Owner self-service MFA enrollment UI:** new `/owner/security` page
  (OwnerSecurity.tsx) using the signed-in session: connect → setup → QR +
  manual secret → confirm → one-time recovery codes. Client functions
  `mfaStatusWeb/mfaSetupWeb/mfaConfirmWeb` + 2 regressions (96/96 web tests).
  Deployed live. QR + confirm form rendered in the owner's browser panel;
  enrollment completes when the owner scans and confirms (pending).
- Legal/retention/operator values locked above; privacy-page publication and
  MFA enforcement remain Step 11 cutover actions.
- **Enrollment completed by owner** in the browser panel: `users.totp_enabled`
  = true for the owner UID. Recovery codes were shown once in the panel.
- **MFA-aware connect:** `connectControlPlane(user, mfaCode?)` sends
  `mfa_code`; Security and Issuance connect forms accept an optional
  authenticator code so cutover enforcement does not break the web flow
  (97/97 web tests; deployed).

Verification (Step 9): rc tag `v0.1.0-rc.1` (commit 050c021) triggered all
three pipelines, all **success**: acceptance run `51110996726`
(load + snapshots), release run `51110996929` (regression + chaos +
artifacts), Windows run `51110997395`. Tag artifact checksums 5/5 OK and
`zelodroid-api` carries `v0.1.0-rc.1`. Evidence:
`qa-evidence/phase10-step9-rc-v0.1.0-rc.1/`.

**Step 9 complete.** Next: Step 10, incident runbook and tabletop drill.

## Step 10 — incident-response runbook and tabletop drill (2026-12-22)

- `docs/phase-10/INCIDENT-RUNBOOK.md`: P0/P1/P2 classification (zero-leak =
  P0 + deployment freeze), detection via provisioned Grafana alerts
  (`ZeloDroidIdentityLeakP0`, `ZeloDroidSLOErrorBudgetBreached`,
  `ZeloDroidDeploymentFrozen`), escalation, recovery procedures (API/ngrok
  restart, restore drill, replication, policy rollback, re-enrollment,
  credential rotation), post-incident recording.
- `docs/phase-10/TABLETOP-20261222.md`: four scenarios; scenario 1 executed
  live — ngrok stopped 17:57:14, public 404 while internal target up
  (detection gap proven), restarted, public 200 at 17:58:34 (**80s**).
- Gap closed: hourly scheduled task `ZeloDroidUptimeProbe` writes public
  `/health` samples to `logs/uptime-probe.log` (404 then 200 captured).
  Remaining accepted gaps: hourly cadence, solo on-call, offsite artifact
  store operator-supplied.
- Ops/doc step: verification is the live drill + probe evidence; no CI gate.

**Step 10 complete.** Next: Step 11, production cutover and release.

## Step 11 — production cutover and release (2026-12-22, in progress)

Executed so far (owner approvals recorded above):

- Privacy page publishes operator (ZeloDroid, Pakistan), contact/support
  email, 12-month post-closure retention, permanent immutable audit trail;
  deployed live (web tests 97/97 at deploy).
- MFA enforcement enabled (`ZELODROID_ADMIN_MFA_REQUIRED=true` in launcher)
  after owner enrollment; API restarted; live proof: owner-session connect
  without a code returns "Administrator sign-in requires a TOTP code."
- Desktop MFA sign-in: exchange accepts optional `mfa_code`, SignIn collects
  it; desktop tests 145/145; mirrored with parity.
- Production tag **v0.1.0** cut at commit `8874c99`; tag-triggered release,
  Windows and acceptance pipelines running; gates recorded below.
- D8 disposition: annual third-party penetration test **deferred with date** —
  to be completed by 2027-03-22 (90 days from cutover) or before the first
  paying customer, whichever is earlier; owner procures the vendor. PT-01
  dedicated-host mitigation remains the interim control.
- D10: 7-day production SLO measurement window starts at the v0.1.0 deploy
  (timestamp recorded below); monthly window follows.

Remaining: deploy the v0.1.0 artifact per RELEASE-CHECKLIST (checksums,
binary swap, `ZELODROID_ACTIVATION_VERSIONS=v0.1.0`, restart, `/health`
version check, public probe), post-deploy smoke, then Step 12 close-out.

Process decision (owner delegated 2026-12-22: "tum khud behter decision lo"):
the one-hour load is NOT re-run for releases whose runtime paths
(`control-plane/`, `worker-agent/`, `infra/`) are unchanged since the last
green acceptance. `phase10-acceptance.yml` gained a plan job implementing the
Phase 8 reuse pattern; skipped runs upload a `phase10-acceptance-reuse`
artifact naming the prior green run, and the release checklist accepts that
recorded reuse. Commit `c2ae170`. The v0.1.0 run itself is justified because
the CORS middleware changed control-plane runtime code after rc acceptance.

v0.1.0 gates (all success): release `51131132094`, Windows `51131131989`,
acceptance `51131131931` — load 1015 sessions / 1014 passed (99.90%), 0 leaks,
3604s, cold p95 27.75s; snapshots 50/50, boot p95 7.23s, restore p95 8.30s.
Evidence: `qa-evidence/phase10-release-v0.1.0/`.

Two process defects found and fixed during cutover:

1. The reuse-job append merged into the previous YAML line (missing trailing
   newline), failing two branch-push acceptance runs with zero jobs
   (`51132801247`, `51145208049`). Fixed in `b204635`; the v0.1.0 tag run
   predates the defect and is unaffected.
2. The release kit was Linux ARM64 only, while D1 owner-PC production is
   Windows. Added `release-artifacts-windows` (CGO_ENABLED=0 GOOS=windows
   GOARCH=amd64 cross-compile, same provenance ldflags + checksums) and cut
   patch tag **v0.1.1** (`e6642e8`); its acceptance reuses v0.1.0 evidence
   because only workflow/docs changed. Deploy uses the Windows kit.

Reuse mechanism verified: v0.1.1 acceptance run `51145839551` — `plan` and
`reuse-record` success, `load-acceptance` and `snapshot-acceptance` **skipped**;
artifact records `{"reused":true,"prior_run":"51131131931",...}`. Evidence:
`qa-evidence/phase10-reuse-verification-20261223/`. (The broken-YAML period
also caused two spurious zero-job acceptance runs on branch pushes; with the
fixed file, branch filters behave correctly and only tags/dispatch/trigger
branch start acceptance.)

v0.1.1 gates (all success): release `51145839628` (regression, chaos,
`release-artifacts`, `release-artifacts-windows`), Windows client
`51145839969`, acceptance `51145839551` (reuse).

**Deploy executed 2026-12-22T19:25:31Z:** Windows kit checksums 4/4 OK;
`zelodroid-api.exe` swapped (previous binary preserved as
`zelodroid-api.pre-v0.1.1.exe`); `ZELODROID_ACTIVATION_VERSIONS=v0.1.1` pinned
in launcher; `/health` = version `v0.1.1`, commit
`e6642e8a8d3e50e67950a2025204e42bdc236e7d`, schema 26; public `/health` 200;
uptime probe logged 200. Deployed binary SHA-256
`d29664b384415287d1b2e85320319098c5d028d4dae47edfc73f7cc841d03a86`.

Post-deploy smoke: owner Security & MFA and customer Licenses pages render in
the signed-in browser; Grafana scrape target up; live privacy page contains
operator (ZeloDroid, Pakistan), contact email and 12-month retention; MFA
gate previously proven live (connect without code → mfa_required).

**Step 11 complete.** Next: Step 12, final acceptance and close-out.

## Step 12 — final acceptance and close-out (2026-12-23)

- Parity audit (line-ending normalized): **363/363 files identical** across
  control-plane, worker, infra, desktop, root config, docs/phase-10 and
  CHANGELOG. The audit initially missed root `config/` and found 17 lab-ahead
  Phase 6-era files (identity test, profile schema, sensor module sources,
  profiles, identity/image scripts); all backported lab→product and the full
  control-plane suite re-run green (httpapi 81.582s, profile ok).
- SLO measurement (D10): 7-day production window started at deploy
  (2026-12-22T19:25:31Z → 2026-12-29); monthly window follows. Interim SLO
  evidence: v0.1.0 acceptance load 99.90% / 0 leaks.
- Pen test (D8): dated deferral recorded — by 2027-03-22 or before first
  paying customer; owner procures vendor; PT-01 dedicated-host mitigation
  interim.
- Evidence archived: `qa-evidence/phase10-release-v0.1.0/`,
  `qa-evidence/phase10-release-v0.1.1/`,
  `qa-evidence/phase10-reuse-verification-20261223/`, plus Step 2–10 dirs.
- Changelog entries 0.1.0 / 0.1.1 recorded with run IDs and deploy checksum.
- Open owner-supplied items (not Phase 10 blockers): offsite artifact store +
  encrypted external backup copy (D6 procedure), dedicated ARM64 host (D1),
  custom domain (D2), signing certificate (D5), pen-test vendor (D8).

**Phase 10 COMPLETE for the owner-agreed scope.** Production runs v0.1.1 on
the owner PC with durable custody, MFA enforcement, observability, scheduled
backups and probes; releases are tag-gated with recorded acceptance reuse.

## Post-close-out — customer software distribution (owner green signal 2026-12-23)

Owner: "customers ka liya ha start krein... green signal ha" — publish the
Windows software for customers through the portal.

- Gap found: desktop client hardcoded the loopback control-plane origin in 15
  files, so customers could not point it at an approved hosted control plane.
  Added `src/endpoint.ts` (validated bare http(s) origin, local-storage
  override, ws mapping) and replaced every hardcoded origin; sign-in screen
  exposes the override; Activation notice updated. Desktop tests 149/149.
- Version alignment: desktop manifests bumped 0.1.0 → 0.1.2 (installer
  filename previously disagreed with release tags); tag **v0.1.2**
  (`1299342`) gates running; acceptance reuses v0.1.0 evidence (no runtime
  server changes).
- Remaining: publish the v0.1.2 installer + SHA-256 under
  `zelodroid-web/public/downloads/`, rewrite `/download` (version, checksum,
  unsigned/SmartScreen warning per D5, install + activation steps incl.
  endpoint override), deploy, verify live download, record evidence.
  Download is public; activation remains license-gated (machine-bound key).

**Distribution COMPLETE (2026-12-23):** v0.1.2 gates green — release
`51153477374` (regression, chaos, both kits), Windows `51153477279`,
acceptance `51153477057` (reuse). **Spark-plan constraint found:** Firebase
Hosting rejects executable files ("Executable files are forbidden on the
Spark billing plan"), so the installer ships as a **zip** containing the
NSIS exe; both SHA-256 values published (zip
`1e90ad840f71fa74932143f9d9b5075f08f090a628fad5a0d8d899e6736c874f`, inner exe
`9830441a8732cb338aa6ea5ce2fc51555f0481cdae23e7db92497d5d8af2b7a0`).
`/download` rewritten (version, dual checksums, unsigned/SmartScreen warning,
extract+verify+install+activation steps incl. endpoint override) and deployed;
web tests 98/98. End-to-end verified: live zip downloaded, hash matched,
extracted exe hash matched; page renders with both download links in the
signed-in browser. Evidence:
`qa-evidence/phase10-customer-download-v0.1.2/`.

## Admin activation fix + bootstrap (2026-12-23, owner report: "This client release is not enabled for activation")

Root causes found and fixed:

1. Pinned `ZELODROID_ACTIVATION_VERSIONS` rejected web activation because the
   portal sent no `client_version`. Portal now sends `web-0.1.2`; launcher pins
   `0.1.2,web-0.1.2` (desktop + portal).
2. Web admin activation generated an ephemeral browser key per session, which
   can never match a license bound at issue time. Browser machine key is now
   persistent (non-extractable P-256 in IndexedDB `zelodroid-machine`); the
   issuance page displays the public key; regression asserts the pinned
   version and a valid 65-byte machine key (web tests 99/99).
3. No `zelodroid-admin` license existed for the owner (only a client license),
   and HTTP issuance requires an already-activated admin. New operator tool
   `cmd/license-bootstrap` creates the first native license bound to a
   supplied machine public key; one-time key written to a secrets file, never
   printed. Executed: license `4065ae3b-dc5c-406e-88b7-8d94af01ab23`
   (zelodroid-admin, staging, expires 2027-12-23), bound to the owner browser
   profile key; key at `secrets\owner-admin-activation-key.txt`. Audit actor
   type fixed to `system` (commit `930f4cb`).
4. Laptop shutdown had stopped all local services; restarted PostgreSQL
   (cluster dir `pgdata\control-plane`), API, ngrok, observability; all health
   checks and public probe 200 afterwards. Recorded: local services do not
   auto-start on boot — owner must run the launchers (or add logon tasks).

CI: df21e9b gates green (hardening 51162435912, release 51162435473, Windows
51162435567). Legacy Phase 6 workflow failed at "Boot the golden image"
(51162435869) — intermittent boot flake, also failed on unrelated commits
(7754d80, c2ae170) and passed on others; not a Phase 10 gate; rerun denied
(PAT lacks admin rights), recorded as-is.

## Owner-portable admin activation (owner decision 2026-12-23, tag v0.1.3)

Owner objection: "owner apna browser kahi bhi change kar sakta hai; owner ko
msla nahi hona chahiye" — accepted as policy. The earlier strict
machine-binding on admin web activation was a design error for the owner
role. New policy: the configured license owner (`ZELODROID_LICENSE_OWNER_UID`)
may activate `zelodroid-admin` from any machine/browser; the binding moves at
activation time and is audited as `license.admin_rebind`. Owner identity +
TOTP + one-time admin key remain required. Client licenses and non-owner
admin licenses stay strictly machine-bound. Regression:
`owner_admin_rebind_test.go` (rebind + audit + strict cases); full suite green.
Also fixed mid-flow audit commit (recordRebind writes inside the activation
transaction; the activation commits once at its end).
Tag **v0.1.3** (`3473ae7`) gates green: release `51357033880`, Windows
`51357034597`, acceptance `51357033993` — acceptance re-ran the one-hour load
(correct: control-plane runtime changed since v0.1.0 acceptance, so reuse did
not apply); load + snapshots success. Deployed 2026-12-23T15:36:43Z: kit
checksums 4/4, binary SHA-256
`b04dd988c03ad82235f2f56a864bb311ff59e0084f0fc9f0ba73f455354f7276`,
`/health` = v0.1.3 / 3473ae7, public probe 200. Owner can now activate admin
from any browser with `owner-admin-activation-key.txt`.

## Version alignment release v0.1.4 (owner: "align kro sab", 2026-12-24)

All components on one version (0.1.4): web package + `webClientVersion`,
desktop manifests + published installer, API kit. Grace pins retain
0.1.2/0.1.3 identifiers for installed clients. Gates: release `51505528290`,
Windows `51505528326`, acceptance `51505528310` (reuse applied — runtime
unchanged). `/download` now serves the 0.1.4 zip (dual SHA-256 recorded in
CHANGELOG). Deployed 2026-12-24T04:14:52Z: API binary SHA-256
`f61a5e75264c069126692df96f7f1ca6bf091d48699849e9841f6c59aba991f8`,
`/health` v0.1.4 / eb35860, public 200; live zip + extracted exe hashes
verified against published checksums. Web tests 99/99; deployed.

## Owner admin rebind hotfix v0.1.5 (owner report 2026-12-24, deployed same day)

Owner report (screenshot): "Activate admin for this session" answered "The
licensing backend could not complete the request."

- **Evidence:** ngrok request history shows `POST /v1/activation/submit`
  503 at 09:04:50 and 09:04:56 +05 on the deployed v0.1.4 binary (challenge
  201, auth exchange 200). Captured request bodies confirm the submitted
  key matches `secrets\owner-admin-activation-key.txt`; the browser key
  (machine id `12c92a5e...`) differs from the bootstrap-bound key
  (`e7840a4f...`), so activation entered the v0.1.3 owner-rebind branch.
- **Root cause:** the HTTP handler builds the audit entry without an actor
  (the activation record sets `system` only at the end of `Activate`);
  `recordRebind` runs before that, and the audit recorder rejects an empty
  actor type (`invalid audit actor type`), so `Activate` returned an
  unexpected error and `activationError` mapped it to 503
  `backend_unavailable`. The repo-level rebind test passed a hand-built
  entry with an actor, so the HTTP path was never exercised.
- **Reproduced then fixed:** new HTTP-level regression
  `TestOwnerAdminActivationRebindsAcrossMachinesOverHTTP` failed
  "status = 503, want 200" on the unfixed tree, passes after
  `recordRebind` sets `entry.ActorType, entry.ActorID = "system",
  item.MachineID`. Commit `7e1fc8d` (fix + test); `e8e28a7` (v0.1.5
  alignment: web `web-0.1.5`, desktop 0.1.5); tag `v0.1.5`. Full
  control-plane suite green locally (httpapi 79.5s; vet clean).
- **Gates:** release `51509289235`, Windows `51509289143`, hardening
  `51509289315` success (`phase6` `51509289203` failed at the known
  intermittent golden-image boot flake — not a gate). Acceptance plan ran
  the full path (control-plane changed); `snapshot-acceptance` passed;
  **owner directed skipping the one-hour load window** ("1 ghnta wala jo
  test ha usko skip kro ... agr isseu hwa to baad ma kr lo ga") — run
  `51509289113` cancelled, recorded exception, re-run if issues arise.
- **Deployed 2026-12-24T04:52:45Z:** kit `zelodroid-release-windows-v0.1.5`
  checksums 4/4; `zelodroid-api.exe` SHA-256
  `d5aa6f09c8102f3f7706ca582bbf4601f9746a4df96becd79a2cc014b65909ba`
  (old binary kept as `zelodroid-api.pre-v0.1.5.exe`); launcher pins now
  `0.1.2,0.1.3,0.1.4,0.1.5,web-0.1.2,web-0.1.3,web-0.1.4,web-0.1.5`;
  `/health` v0.1.5 / `e8e28a7` local + public 200, DB ok schema 26. No new
  migrations. Web: `/download` switched to the 0.1.5 zip (3,633,437 bytes;
  zip `14ef9878...`, inner exe `7ed64c8a...`), old 0.1.4 files removed,
  typecheck + 99/99 tests, deployed; live zip + extracted exe hashes match.
- **Operator SQL (production DB):** (1) admin license `4065ae3b`
  `approved_machine_key` set to the owner's current browser key (rollback
  values in `logs/admin-rebind-unblock-rollback.txt`) because the broken
  v0.1.4 binary could not rebind; owner then activated via the portal at
  09:30:02 and 09:34:10 +05 (200), binding
  `cb3ad33e-ee43-4c49-baa4-8e4f936b0015`, audit `license.activated` present.
  (2) Customer `OreII1x0qmRckqrGPo5SoIiR6302` provisioned in tenant
  `zelodroid-owner` (users row + `tester` membership, user
  `aec6d127-0a68-421d-8334-4f52be2faa54`) after issuance returned 404
  `customer_not_found` — the portal has no flow to add customer memberships
  yet (product gap; next feature candidate).

## Portal customer provisioning v0.1.6 (owner: "han sab thek kr do", 2026-12-24)

After the v0.1.5 deploy the owner hit the next gap live: issuing a license
for a request-inbox customer answered 404 `customer_not_found` because the
control plane only issues for active tenant members and the portal had no
flow to add memberships (the first customer was provisioned by operator
SQL). Owner asked to make everything doable from the web app.

- New admin endpoint `POST /v1/customers` (requireHumanAdmin +
  requireAdminEntitlement + requireAdminFactor + idempotency): upserts the
  Firebase UID into `users` + an active `tester` membership in the caller's
  tenant; existing memberships keep their role (only status re-activated);
  audit row `customer.provisioned` (actor user); `api/openapi.json` updated
  (the drift test caught the missing spec entry — added `/v1/customers` +
  ProvisionCustomerInput/Customer schemas).
- Web: `provisionCustomerWeb` client call; issuance page step 3 gains
  "Provision customer access" (plus a `customer_not_found` hint on issue);
  `controlPlaneApi.test.ts` +1 test (web 100/100). Feature commit `b729a67`.
- Regression `TestOwnerProvisionCustomerThenIssueLicense`: 404 before
  provisioning → provision 201 → issue 201; idempotent re-provision; admin
  role preserved; invalid UID 400; tester 403; audit count 2. Control-plane
  suite green locally (httpapi 63.4s after the spec fix).
- Gates on tag `v0.1.6` (`5c1e3ff`): release `51515057826` success, Windows
  `51515057790` success; acceptance run `51515057839`: snapshot-acceptance
  passed, one-hour load cancelled per the owner's standing skip directive
  (recorded exception).
- Deployed 2026-12-24T05:22Z: kit checksums 4/4; API binary SHA-256
  `637d0476124b1553624e8f95bd264cf2765329f02266f8add901dfd30d189644` (old
  kept as `zelodroid-api.pre-v0.1.6.exe`); launcher pins add
  0.1.6/web-0.1.6; `/health` v0.1.6 / `5c1e3ff` local + public 200, DB ok
  schema 26. `POST /v1/customers` smoke: 401 unauthenticated (route live).
  Web: `/download` 0.1.6 zip (3,631,581 bytes; zip `028aa0e1...`, exe
  `78166e50...`), old 0.1.5 files removed, typecheck + 100/100 tests,
  deployed; live zip + extracted exe hashes match; deployed chunk carries
  "Provision customer access", `/v1/customers` and `web-0.1.6`.

## Delivery re-auth + tracking advance v0.1.7 (owner report 2026-12-24)

Owner report: after issuing license `7699cd45-ad13-4555-8935-908f09444dce`
the deliver button answered "Access denied. Your portal permissions may have
changed." and the customer panel tracking step never advanced.

- Evidence: Firestore `license_keys` was empty; `license_requests/OreII1x0...`
  status still `pending`; the delivery write is gated by the rules
  `recentOwner()` = sign-in (`auth_time`) within 15 minutes. Token refreshes
  do not move auth_time, so any session older than 15 minutes gets 403.
- Fix (web): `hasRecentSignIn` checks `authTime` before delivery; a stale
  session shows an in-place "Confirm with Google & deliver" button
  (`reauthenticateWithPopup`; no reload — the one-time key stays on screen);
  a 403 flips to the same prompt; Google popup errors via `ownerGoogleError`.
  After a successful delivery the request is marked approved when
  pending/contacted (same `reviewRequest` review-event trail the inbox uses;
  the inbox stays the manual fallback). Issued product captured at issue
  time. Tests: `licenseStore.test.ts` +1 (window boundaries); web 101/101.
- Gates on tag `v0.1.7` (`caa026a`): release `51520335278`, Windows
  `51520335120` success; snapshot-acceptance passed; one-hour load cancelled
  per the owner's standing skip directive (run `51520334904`).
- Deployed 2026-12-24T05:57Z: kit 4/4; API binary SHA-256
  `4d8eacab7d061a05e027740191e6ed236dca5c1148dbc72bff82405b2459c822` (old kept
  as `zelodroid-api.pre-v0.1.7.exe`); launcher pins add 0.1.7/web-0.1.7;
  `/health` v0.1.7 / `caa026a` local + public 200, DB ok schema 26. Web:
  `/download` 0.1.7 zip (3,634,608 bytes; zip `7386c007...`, exe
  `4d96b214...`), old 0.1.6 files removed, typecheck + 101/101 tests,
  deployed; live zip + extracted exe hashes match; deployed bundle carries
  "Confirm with Google & deliver", `web-0.1.7` and the checksums.
- Follow-up for owner: reload the portal; revoke the undelivered `7699cd45`
  license (its key was shown once and never stored) and reissue + deliver
  under v0.1.7 — delivery now advances the request to approved.

## Windows client Firebase sign-in v0.1.8 (owner report 2026-12-24)

Owner report: Windows app activated but the next screen shows "Firebase
sign-in is not configured on this build."

- Evidence: `firebaseAuth.ts` reads `import.meta.env.VITE_FIREBASE_API_KEY`;
  the key only lived in the gitignored `.env.local` (present in product and
  lab working trees, absent from CI checkout). The Windows workflow's NSIS
  build step never set the variable, so every published installer shipped
  with password sign-in disabled ("not configured").
- Fix: `phase10-windows.yml` build step now passes the public Firebase Web
  API key (`VITE_FIREBASE_API_KEY`) — same value the web portal ships;
  confirmed in the run log env (`51549756339`).
- Version alignment v0.1.8 (`bb18983`; desktop manifests + web web-0.1.8);
  gates: release `51549756306`, Windows `51549756339` success;
  snapshot-acceptance passed; one-hour load cancelled per owner standing
  skip directive (`51549756258`). Web tests 101/101.
- Deployed 2026-12-24T09:06Z: kit 4/4; API binary SHA-256
  `b7f6aaebe61e3f260208925417f4df7937cfa1d0a374cc872073fad332f0b074` (old kept
  as `zelodroid-api.pre-v0.1.8.exe`); launcher pins add 0.1.8/web-0.1.8;
  `/health` v0.1.8 / `bb18983` local + public 200. Web: `/download` 0.1.8
  zip (3,633,329 bytes; zip `738f404a...`, exe `f9fae75c...`), deployed;
  live zip + extracted exe hashes match.
- Owner follow-up: install the 0.1.8 installer (old app can stay), activate
  (same license key re-activates on the same machine), then sign in with
  the portal email/password. Default endpoint `http://127.0.0.1:8080`
  works on this PC; other machines need the public origin on the sign-in
  screen. Customer role `tester` needs no TOTP in the desktop.