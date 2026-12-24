# Changelog

All notable changes to the ZeloDroid platform are recorded here with the
evidence that verified them. Run IDs refer to
`hostinger348/redroid-arm-testing` GitHub Actions unless stated otherwise.

## [0.1.8] - 2026-12-24 (Windows client Firebase sign-in configured, deployed)

### Fixed
- The installed Windows client showed "Firebase sign-in is not configured
  on this build." after activation: `VITE_FIREBASE_API_KEY` only lived in
  the gitignored `.env.local`, so the CI NSIS build never received it. The
  Windows workflow now passes the public Firebase Web API key (the same
  value the web portal ships) to `npm run tauri build`; confirmed in the
  build-step env of the run.

### Changed
- Version alignment: web package and activation client identifier
  (`web-0.1.8`), desktop manifests and installer (0.1.8), API kit v0.1.8.
  Launcher pins keep 0.1.2-0.1.7 / web-0.1.2-web-0.1.7 as grace.
- Portal `/download` publishes the 0.1.8 installer zip with dual SHA-256
  (zip `738f404ada0857b7297e209d7ce0bdea845bbc1fb852e45510ae2d0efe032673`,
  inner exe `f9fae75cfff9490166161aec336db295549bdf192d36c1a6b8a0c1694c589cd1`).

### Verified
- Gates on tag `v0.1.8` (`bb18983`): release `51549756306` and Windows
  `51549756339` success (build log shows `VITE_FIREBASE_API_KEY` in the
  build step env); snapshot-acceptance passed; owner-directed skip of the
  one-hour load window (run `51549756258` cancelled). Web tests 101/101.
- Deployed 2026-12-24T09:06Z: API binary SHA-256
  `b7f6aaebe61e3f260208925417f4df7937cfa1d0a374cc872073fad332f0b074`
  (kit checksums 4/4); `/health` v0.1.8 / `bb18983` local and public 200;
  live zip + extracted exe hashes match published checksums; deployed
  bundle carries `web-0.1.8` and the new checksum.

## [0.1.7] - 2026-12-24 (delivery re-auth + tracking advance, deployed)

### Fixed
- Owner-console key delivery no longer ends in "Access denied. Your portal
  permissions may have changed.": Firestore rules require an owner write
  within 15 minutes of a real sign-in (`auth_time`), which token refreshes
  do not move. Delivery now checks sign-in age up front and offers an
  in-place "Confirm with Google & deliver" (reauthenticate popup, no page
  reload — the one-time key stays on screen); a 403 falls into the same
  prompt instead of the generic error.
- Customer portal tracking now advances on delivery: a delivered key also
  marks the request approved when it is still pending/contacted (same
  reviewedBy + review-event trail the inbox writes; the inbox remains the
  manual fallback). The issued product is captured at issue time so
  delivery cannot use a later-changed product selection.

### Changed
- Version alignment: web package and activation client identifier
  (`web-0.1.7`), desktop manifests and installer (0.1.7), API kit v0.1.7.
  Launcher pins keep 0.1.2-0.1.6 / web-0.1.2-web-0.1.6 as grace.
- Portal `/download` publishes the 0.1.7 installer zip with dual SHA-256
  (zip `7386c007a4dce8dcdf05ec9c1996b6e66a6f328d3c3cf24c87c34414b45ee8ba`,
  inner exe `4d96b214942ca3698310032bffa53ca53ae6d3e8a6cf13bd3561db46e3503f35`).

### Verified
- Gates on tag `v0.1.7` (`caa026a`): release `51520335278` and Windows
  `51520335120` success; `snapshot-acceptance` passed; owner-directed skip
  of the one-hour load window (run `51520334904` cancelled, recorded
  exception). Web typecheck + 101/101 tests (new `hasRecentSignIn` test).
- Deployed 2026-12-24T05:57Z: API binary SHA-256
  `4d8eacab7d061a05e027740191e6ed236dca5c1148dbc72bff82405b2459c822`
  (kit checksums 4/4); `/health` v0.1.7 / `caa026a` local and public 200;
  live zip + extracted exe hashes match; deployed bundle carries
  "Confirm with Google & deliver", `web-0.1.7` and the new checksums.

### Operations note (2026-12-24)
- License `7699cd45-ad13-4555-8935-908f09444dce` (issued 10:36 +05 for
  customer `OreII1x0...`) could not be delivered (403, stale sign-in); the
  shown-once key was never stored. Owner instructed to revoke it and
  reissue under v0.1.7. Request `OreII1x0...` stays `pending` until the next
  delivery advances it (or the inbox updates it).

## [0.1.6] - 2026-12-24 (portal customer provisioning, deployed)

### Added
- Owner console "Provision customer access": `POST /v1/customers` (human
  admin + admin activation + MFA factor + idempotency) adds a request-inbox
  customer to the owner's tenant as an active `tester` membership so the
  portal can issue their license without operator SQL. Issuance answered
  404 `customer_not_found` for customers unknown to the control plane;
  existing memberships keep their role and are only re-activated. Audit row
  `customer.provisioned`; OpenAPI updated; HTTP regression
  `TestOwnerProvisionCustomerThenIssueLicense` covers 404 before
  provisioning, 201 after, idempotent re-provision, role preservation,
  invalid input and non-admin refusal. Web issuance page gains the
  "Provision customer access" step and a `customer_not_found` hint.

### Changed
- Version alignment: web package and activation client identifier
  (`web-0.1.6`), desktop manifests and installer (0.1.6), API kit v0.1.6.
  Launcher pins keep 0.1.2-0.1.5 / web-0.1.2-web-0.1.5 as grace.
- Portal `/download` publishes the 0.1.6 installer zip with dual SHA-256
  (zip `028aa0e18d729437d4563b808448f2e63d32c4206d7a1fbc4125024e8a6bf477`,
  inner exe `78166e50e117a20df1a4a24b8745c961884fe100d3adf37f56980b0b739d5aeb`).

### Verified
- Gates on tag `v0.1.6` (`5c1e3ff`): release `51515057826` and Windows
  `51515057790` success; `snapshot-acceptance` passed; **owner directed
  skipping the one-hour load window again** (run `51515057839` cancelled,
  recorded exception). Control-plane suite green locally (httpapi 63.4s);
  web typecheck + 100/100 tests.
- Deployed 2026-12-24T05:22Z: API binary SHA-256
  `637d0476124b1553624e8f95bd264cf2765329f02266f8add901dfd30d189644`
  (kit checksums 4/4); `/health` v0.1.6 / `5c1e3ff` local and public 200;
  live zip + extracted exe hashes match published checksums; deployed
  bundle carries the provisioning UI and `web-0.1.6`.

## [0.1.5] - 2026-12-24 (owner admin rebind hotfix, deployed)

### Fixed
- Owner admin activation over HTTP no longer fails with 503
  `backend_unavailable` ("The licensing backend could not complete the
  request."). The handler-built audit entry carries no actor until the
  activation record; the `license.admin_rebind` row (written earlier on the
  owner-rebind path added in v0.1.3) was rejected by the audit recorder
  (`invalid audit actor type`) and rolled the activation back. The rebind
  row now sets the same `system` actor the activation row uses. New
  HTTP-level regression `TestOwnerAdminActivationRebindsAcrossMachinesOverHTTP`
  activates the owner admin license from two machines through
  `/v1/activation/challenge` + `/submit` (failed 503 before the fix).

### Changed
- Version alignment: web package and activation client identifier
  (`web-0.1.5`), desktop manifests and installer (0.1.5), API kit v0.1.5.
  Launcher pins keep 0.1.2-0.1.4 / web-0.1.2-web-0.1.4 as grace.
- Portal `/download` publishes the 0.1.5 installer zip with dual SHA-256
  (zip `14ef9878f2f1b01586b04b3cd12f93fbdcca8b7ca8541a3459173ff5754a7ca6`,
  inner exe `7ed64c8a1bf0656abdea692fd29b3afc74cb34e6d44d7a61a464790843d0b150`).

### Verified
- Gates on tag `v0.1.5` (`e8e28a7`): release `51509289235`, Windows
  `51509289143`, phase9 hardening `51509289315` all success.
  `snapshot-acceptance` passed; **owner directed skipping the one-hour load
  window for this hotfix** (run `51509289113` cancelled; recorded exception —
  `phase6` run `51509289203` failed at the known intermittent golden-image
  boot flake, not a gate). Full control-plane suite green locally (httpapi
  79.5s) and in CI.
- Deployed 2026-12-24T04:52:45Z: API binary SHA-256
  `d5aa6f09c8102f3f7706ca582bbf4601f9746a4df96becd79a2cc014b65909ba`
  (kit checksums 4/4); `/health` v0.1.5 / `e8e28a7` local and public 200;
  web tests 99/99; live zip + extracted exe hashes match published checksums.

### Operations (owner-PC production, operator SQL)
- Owner `zelodroid-admin` license `4065ae3b` activation: the owner's current
  browser key (machine id `12c92a5e...`) was set as `approved_machine_key`
  (old key saved to `logs/admin-rebind-unblock-rollback.txt`) to unblock the
  broken v0.1.4 rebind path; owner activated from the portal at 09:30:02 and
  09:34:10 +05 (200), binding `cb3ad33e-ee43-4c49-baa4-8e4f936b0015`, audited
  `license.activated`.
- Customer `OreII1x0qmRckqrGPo5SoIiR6302` provisioned in tenant
  `zelodroid-owner` (users row + `tester` membership) after issuance returned
  404 `customer_not_found`; the portal has no flow to add customer
  memberships yet (product gap noted).

## [0.1.4] - 2026-12-24 (version alignment release)

### Changed
- All components on one version: web package + activation client identifier
  (`web-0.1.4`), desktop manifests and installer (0.1.4), API kit v0.1.4.
  Launcher pins keep `0.1.2/0.1.3/web-0.1.2/web-0.1.3` as grace for already
  installed clients.
- Portal `/download` publishes the 0.1.4 installer zip with dual SHA-256
  (zip `42d65dcd92abdb3b61d77356ba405e4b383382dd81deb97e09f525eff00480cd`,
  inner exe `70fc443c0f55d317569fb7e7ab7998987ecf7c974a40dfacf2622530ecf00962`).

### Verified
- Gates: release `51505528290`, Windows `51505528326`, acceptance
  `51505528310` (reuse — runtime unchanged). Web tests 99/99.
- Deployed API binary SHA-256
  `f61a5e75264c069126692df96f7f1ca6bf091d48699849e9841f6c59aba991f8`;
  `/health` v0.1.4 / eb35860; public 200; live zip download + extracted exe
  hashes match published checksums.

## [0.1.3] - 2026-12-23 (owner-portable admin activation)

### Changed
- The configured license owner may activate `zelodroid-admin` from any
  browser/machine; the binding moves at activation time and is audited
  (`license.admin_rebind`). Client and non-owner admin licenses remain
  strictly machine-bound. Owner decision after owner objection to the
  earlier single-browser binding.
- Web admin activation proof message includes the pinned client version
  (`web-0.1.2`), matching the control-plane proof contract.

### Verified
- Gates: release `51357033880`, Windows `51357034597`, acceptance
  `51357033993` (one-hour load re-run because runtime changed; success).
- Deployed binary SHA-256
  `b04dd988c03ad82235f2f56a864bb311ff59e0084f0fc9f0ba73f455354f7276`;
  `/health` v0.1.3 / 3473ae7; public probe 200.

## [0.1.2] - 2026-12-23 (desktop release + customer distribution)

### Added
- Desktop 0.1.2: runtime control-plane endpoint override (sign-in screen) so
  customers can use an approved hosted control plane; 15 hardcoded loopback
  origins centralized in `src/endpoint.ts` with validation and regressions
  (desktop tests 149/149).
- Customer software distribution live: `/download` publishes the Windows
  installer as a zip (Firebase Spark forbids hosting executables) with dual
  SHA-256 (zip + inner exe), unsigned/SmartScreen warning per D5, and
  install/activation guidance. Web tests 98/98.

### Verified
- Gates: release `51153477374`, Windows `51153477279`, acceptance
  `51153477057` (reuse of `51131131931`). Live zip download hash and extracted
  exe hash both match published checksums.

## [0.1.1] - 2026-12-23 (first production release, deployed)

### Added
- Windows cross-compile deploy kit (`release-artifacts-windows`) for the
  owner-PC production topology (D1); deployed binary SHA-256
  `d29664b384415287d1b2e85320319098c5d028d4dae47edfc73f7cc841d03a86`.
- Acceptance reuse mechanism: one-hour load skipped when runtime paths are
  unchanged since the last green acceptance; reused run recorded as artifact.
- Phase 10 production pipeline: release workflow with regression + chaos gates
  and provenance-stamped deploy kit (run 51083211332); Windows NSIS installer
  build with optional signing (run 51084281390); tag-gated one-hour load and
  50-restore snapshot acceptance (run 51088610783).
- Durable key custody: secretstore key file and persisted worker CA with
  restart-survival regressions (run 51082244024).
- Chaos regression gate: all five Addendum 14.4 scenarios, 5/5 sessions each,
  zero leaks (run 51085792060).
- Nightly backup schedule with local replica copy; DB restore drill 3–5s;
  local SeaweedFS artifact replication drill, byte-identical restore; rclone
  fallback in `artifact-replicate.sh` (CI gates 51108080755 / 51108081044).
- Production observability on the operator host: Prometheus v3.17.0 and
  Grafana v13.4.1 with the 14-panel platform dashboard, loopback-only.
- Incident runbook + tabletop drill; hourly public uptime probe.

### Changed
- Web portal redesign accepted by owner 2026-12-22 after six passes; final
  build and Firestore rules live at `https://zelodroid-cloud.web.app`.
- Request records now decode the stored subscription `plan` field end to end.
- Privacy page publishes operator, contact and 12-month retention; MFA
  enforcement enabled after owner enrollment.

### Verified
- Gates: release `51145839628` (regression, chaos, Linux + Windows kits),
  Windows client `51145839969`, acceptance `51145839551` (reuse of
  `51131131931`). Deployed `/health` reports version `v0.1.1`, commit
  `e6642e8`; public endpoint 200; Grafana target up; privacy page publishes
  operator/contact/retention; MFA enforcement live.
- 7-day production SLO measurement window started 2026-12-22T19:25:31Z.

## [0.1.0] - 2026-12-22 (release candidate gates, superseded by 0.1.1 deploy)

### Verified
- Gates: release `51131132094`, Windows client `51131131989`, acceptance
  `51131131931`: load 1015 sessions / 1014 passed (99.90%), 0 leaks, 3604s,
  cold boot p95 27.75s; snapshots 50/50, boot p95 7.23s, restore p95 8.30s.
- Not deployed: the release kit lacked Windows binaries (fixed in 0.1.1).

## [0.9.0] - 2026-12-22 (Phase 9 close-out)

### Added
- RBAC matrix (186 role/route checks), tenant/device/service-account rate
  limits, pluggable secretstore, append-only audit completeness, admin TOTP
  MFA with recovery codes, Grafana dashboard + Prometheus config,
  collection-time log redaction, WAL archiving + nightly dumps + restore
  drill, artifact replication CI job.
- Subscription durations (7d/30d/90d) on the request form; web-based owner
  issuance through the control plane; customer dashboard key delivery.

### Verified
- Final ARM64 acceptance run 51025609200 (commit ccf2425); close-out 8586e83.
- Step runs: 51009176944, 51012747895, 51013475681, 51015135047, 51019470139,
  51020832297, 51022256169.

## [0.8.0] - 2026-12-21 (Phase 8 close-out)

### Verified
- Fleet orchestration lab acceptance run 50776365217 (commit d054335):
  99.43% session success over 3613s active load, 50/50 snapshot restores,
  1000 chaos sessions with zero observed network leaks.