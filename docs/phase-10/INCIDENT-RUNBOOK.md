# ZeloDroid incident-response runbook (Phase 10 Step 10)

Scope: the owner-operated production topology (D1): control plane + PostgreSQL
+ observability on the owner PC, public API through the ngrok static domain,
web portal on Firebase Hosting. Solo operator: the owner is the on-call.

## Classification

| Class | Examples | Response target |
|---|---|---|
| P0 | Any network identity leak; tenant isolation breach; credential/key exposure; signed-grant forgery | Immediate: freeze deployments, contain, notify owner, preserve evidence |
| P1 | Public API unreachable; database down; issuance/activation broken; worker fleet unavailable | Same day: restore service, verify, record |
| P2 | SLO error-budget breach; single worker degraded; backup job missed | Next business day: remediate, record |

Zero-leak is a hard invariant (Addendum 14.5): any observed leak is P0 and
freezes deployment until the chaos regression is green again.

## Detection

- Grafana alerts (provisioned, `infra/observability/alerts.yml`):
  `ZeloDroidIdentityLeakP0` (`p0_incidents_open > 0`),
  `ZeloDroidSLOErrorBudgetBreached` (`slo_breached == 1`),
  `ZeloDroidDeploymentFrozen` (`deployment_frozen == 1`).
- Prometheus scrape of `/v1/health/metrics` (target `zelodroid-control-plane`).
- External probe: scheduled task `ZeloDroidUptimeProbe` curls the public
  `/health` hourly into `logs\uptime-probe.log` (added Step 10; covers the
  gap that internal metrics stay green while the tunnel is down).
- Customer reports via the contact email published on the portal.

## Escalation

1. Operator (owner) acknowledges; classifies; opens an incident note in
   `docs/phase-10/incidents/` (create per incident) with timeline.
2. P0: set the deployment gate frozen through the operations endpoint
   (`/v1/operations/deployment-gate`), stop releases, preserve logs and
   audit rows (append-only; never edit).
3. Third-party pen-test vendor / external help for P0 security incidents
   (annual test contract, D8); customer communication via portal status page
   and contact email — no customer data in public notices.

## Recovery procedures

- **API process failure:** restart via
  `tools\start-zelodroid-api.ps1` (refuses double start); verify `/health`
  locally and through the public domain; durable secrets/worker CA survive.
- **Public tunnel failure:** restart ngrok:
  `tools\ngrok.exe http 8080 --domain=perky-hatchling-smoked.ngrok-free.dev --log=stdout`
  (detached, logs to `logs\ngrok.log`); verify public `/health` = 200.
- **Database failure/corruption:** run `infra/backup/postgres/restore-drill.sh`
  procedure against the latest verified dump (SHA-256 sidecar) into a
  disposable `*_drill` database, validate schema/tables, then promote per
  KEY-CUSTODY.md; WAL archive allows point-in-time recovery to the last
  archived segment. RTO target 1h (drill samples 3–5s).
- **Artifact store loss:** replicate from the replica store with
  `infra/backup/artifact-replicate.sh` (aws or rclone); verify counts and
  byte-compare restored objects. Production offsite store remains
  operator-supplied (recorded deferral).
- **Bad policy rollout:** policy center rollback (Phase 8 canary/rollback);
  audit rows record every transition.
- **Worker identity loss (CA rotation/loss):** re-enroll workers with fresh
  one-time codes (Phase 5); durable CA avoids this on restarts.
- **Credential exposure:** rotate the affected key (KEY-CUSTODY.md rotation),
  revoke service-account keys / licenses through the owner console, force
  refresh-token rotation, re-enroll TOTP if the factor is suspect.

## Post-incident

- Verify recovery with the relevant regression (chaos suite for leaks,
  restore drill for data, public probe for endpoint).
- Record timeline, root cause, fix commit/run ID in the incident note and
  `CHANGELOG.md`; unfreeze deployments only after gates green.
- P0 security incidents trigger an out-of-cycle pen-test review (D8).