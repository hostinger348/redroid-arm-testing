# Phase 10 — release checklist

Applies to every production tag (`v*`). The release-candidate tag
`v0.1.0-rc.1` exercises the same gates without deploying.

## Pre-tag gates (all must be green on the tag)

1. `phase10-release.yml`: `regression`, `chaos-regression`, `release-artifacts`.
2. `phase10-windows.yml`: `windows-client` (typecheck, vitest, NSIS build;
   signing only when certificate secrets exist — D5).
3. `phase10-acceptance.yml`: `load-acceptance` (5 devices × 3600s, SLOs per
   Addendum 14.5) and `snapshot-acceptance` (50 restores, boot p95 < 15s) —
   or a recorded **reuse** of the prior green acceptance when no
   `control-plane/`, `worker-agent/` or `infra/` path changed since it
   (plan job; `phase10-acceptance-reuse` artifact names the prior run).
4. `phase9-hardening.yml`: control-plane regression + artifact replication.
5. Owner approvals for the release: cutover decision (D1), MFA enrollment
   (D4), legal/support values (D7), signing disposition (D5).

## Artifact verification

- Download `zelodroid-release-<tag>` (Linux ARM64 lab/worker hosts) and, for
  the owner-PC Windows production (D1), `zelodroid-release-windows-<tag>`;
  also `zelodroid-windows-<tag>` (desktop installer). Verify every file
  against its `SHA256SUMS`.
- Confirm `zelodroid-api` carries the tag in `buildinfo.Version` and the tag
  commit in `buildinfo.Commit` (`/health` after deploy).
- Record artifact checksums in the changelog entry for the tag.

## Deploy (D1 owner-PC production; PRODUCTION-ENV.md procedure)

1. Stop `zelodroid-api`; replace the binary; run `zelodroid-migrate` if the
   release adds migrations.
2. Set `ZELODROID_ACTIVATION_VERSIONS` to the released identifier.
3. Enable `ZELODROID_ADMIN_MFA_REQUIRED=true` only after owner TOTP enrollment.
4. Start via `start-zelodroid-api.ps1`; verify `/health` version/commit locally
   and through `https://perky-hatchling-smoked.ngrok-free.dev/health`.
5. Web portal: deploy the matching build; CSP `connect-src` must include the
   control-plane origin before browser issuance is used.
6. Worker hosts: replace agent binary; restart with `-agent-version <tag>`.
7. Post-deploy smoke: customer sign-in, request status, owner issuance staging
   round-trip, Grafana target up, Prometheus alerts evaluating.

## Rollback

- Redeploy the previous approved artifact (checksums from its changelog entry);
  migrations are forward-only — a rollback across a migration requires the
  restore drill procedure (KEY-CUSTODY.md) and owner approval.
- Policy rollback uses the Phase 8 policy center canary/rollback path.

## After deploy

- Append the tag entry to `CHANGELOG.md` with run IDs and checksums.
- Archive evidence under `qa-evidence/phase10-release-<tag>/`.
- Start the 7-day production SLO measurement window (D10); monthly after.
- Update `docs/phase-10/SCOPE.md` ledger and the production-state memory.