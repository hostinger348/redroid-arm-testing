# Changelog

All notable changes to the ZeloDroid platform are recorded here with the
evidence that verified them. Run IDs refer to
`hostinger348/redroid-arm-testing` GitHub Actions unless stated otherwise.

## [0.1.1] - 2026-12-23 (first production release, deployed)

### Added
- Windows cross-compile deploy kit (`release-artifacts-windows`) for the
  owner-PC production topology (D1); deployed binary SHA-256
  `d29664b384415287d1b2e85320319098c5d028d4dae47edfc73f7cc841d03a86`.
- Acceptance reuse mechanism: one-hour load skipped when runtime paths are
  unchanged since the last green acceptance; reused run recorded as artifact.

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

## [Unreleased]

### Added
- Phase 10 production pipeline: release workflow with regression + chaos gates
  and provenance-stamped deploy kit (run 51083211332, commit 6c21840); Windows
  NSIS installer build with optional signing (run 51084281390, commit c0be5a9);
  tag-gated one-hour load and 50-restore snapshot acceptance (run 51088610783).
- Durable key custody: secretstore key file and persisted worker CA with
  restart-survival regressions (run 51082244024, commit 7754d80).
- Chaos regression gate in the release pipeline: all five Addendum 14.4
  scenarios, 5/5 sessions each, zero leaks (run 51085792060, commit 90aac13).
- Nightly backup schedule with local replica copy; DB restore drill 3–5s;
  local SeaweedFS artifact replication drill, byte-identical restore; rclone
  fallback in `artifact-replicate.sh` (CI gates 51108080755 / 51108081044,
  commit df68eb5).
- Production observability on the operator host: Prometheus v3.17.0 and
  Grafana v13.4.1 with the 14-panel platform dashboard, loopback-only.

### Changed
- Web portal redesign accepted by owner 2026-12-22 after six passes; final
  build and Firestore rules live at `https://zelodroid-cloud.web.app`
  (94/94 unit tests; 56/56 authenticated-surface and 28/28 public multi-width
  harness combos clean).
- Request records now decode the stored subscription `plan` field end to end.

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