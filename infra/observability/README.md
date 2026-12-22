# ZeloDroid observability

The control plane exposes Prometheus format telemetry from `/v1/health/metrics`.
The sample scrape configuration assumes Prometheus runs on the same host as the
loopback control plane. For a remote collector, configure the API's network
access separately and set `ZELODROID_METRICS_TOKEN` on the control plane. Set
the corresponding Prometheus `authorization.credentials_file` to a protected
file containing the token. A token is required for each scrape once configured.

The API and worker export OpenTelemetry traces over OTLP HTTP when
`OTEL_EXPORTER_OTLP_ENDPOINT` or `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` is set.
Point both processes at the same approved collector configured to receive
OTLP HTTP (for example, a local Jaeger or Tempo deployment). Existing OpenTelemetry
environment variables configure exporter TLS and authentication. Trace context is
carried in worker commands through the persisted rolling queue. Worker logs carry
device, session, request and trace IDs without including command contents.

`GET /v1/health/ready` checks database schema, reporting workers and the configured
artifact bucket. Metrics include per-device cgroup v2 CPU and memory usage and
network interface counters, gateway DNS canary latency, queue and worker counts,
HTTP histograms and workflow and boot duration histograms. The worker samples
running owned containers every ten seconds; an out-of-date sample reports the
device down. Counters are accumulated across observed runtime leases.

## Service objectives and incidents

The control plane computes service objectives every minute. Session success,
boot and API latency, and artifact upload success use seven-day windows.
Uptime uses the current month, starting at the first recorded observation on
a new installation; missing observed-period minutes count against uptime.
The API p99 uses the upper boundary of the stored latency histogram bucket. The error budget counts requests at or above 500 ms exactly. Historical samples in the 500 ms bucket cannot distinguish exact-threshold requests from faster requests.
The Windows Administration page displays measured values, sample counts,
remaining error budget, open alerts and tenant-scoped incident records.

The supplied Prometheus alert rules expose exhausted error budgets, P0 identity
incidents and release freeze. For delivery via the control plane's durable
notification outbox, an operator can configure `ZELODROID_OPERATIONS_WEBHOOK_URL`
(HTTPS or local HTTP) and optionally `ZELODROID_OPERATIONS_WEBHOOK_TOKEN`.
Notification delivery uses idempotency keys and retries failed deliveries.

Each verified running gateway identity mismatch disables egress immediately.
The worker removes the affected runtime, reports its fenced lease and observed
egress IP, and the control plane records a P0 incident, fails the session and
quarantines that IP for 24 hours. New approved egress assignments are checked
against quarantine before startup. Trusted verifier configuration can include
GPS, timezone and locale country observations alongside the required egress
IP/country/DNS country response. Production observation sources are configured
with the provider integration.

The release pipeline uses the operations-token protected endpoints with
`ZELODROID_OPERATIONS_TOKEN`: `GET /v1/operations/deployment-gate` before a
non-critical release, `POST /v1/operations/deployments` after deployment, and
`POST /v1/operations/incidents/{id}/regression` after verified regression evidence.
The incident decision is immediate rollback within 60 minutes, stack-overlap
comparison from 60 to 180 minutes, and investigation beyond that window.
The gate remains frozen during an open P0 or exhausted SLO budget. Incident
triage records the decision, postmortem, prevention and actual customer
disclosure; overdue disclosure queues another operator alert. For rollback-required incidents, record the completed rollback through `POST /v1/operations/deployments` with `action: rollback`, the restored revision and `incident_id`. The completion timestamp must follow detection. Closing the incident requires trusted regression evidence for at least 1000 sessions with
zero leaks. Actual rollback/deploy execution, live provider credentials and
the final 1000-session acceptance belong to the later deployment/test steps.

## Grafana dashboards (Phase 9 Step 8)

Provisioned Grafana configuration lives in `grafana/provisioning/` and the
platform dashboard in `grafana/dashboards/zelodroid-platform.json`. Mount or
copy them into a Grafana instance:

- `grafana/provisioning/datasources/datasource.yml` → `/etc/grafana/provisioning/datasources/`
- `grafana/provisioning/dashboards/dashboards.yml` → `/etc/grafana/provisioning/dashboards/`
- `grafana/dashboards/zelodroid-platform.json` → `/var/lib/grafana/dashboards/zelodroid/`

The datasource points at a local Prometheus (`http://127.0.0.1:9090`) scraped
with `prometheus.yml` above. Panels cover open P0 incidents, SLO breaches and
error budgets, cold boot p95, control API p99, session failure rate, device
and gateway availability, gateway upstream latency, per-device CPU/memory/
network, queue depth and orchestrator request rate.

`TestGrafanaDashboardMatchesMetrics` guards against metric drift: every panel
query must reference a metric family defined by the control-plane metrics
writer, and the live exposition must serve the seeded platform families.
Deployed Grafana/Prometheus provisioning remains an operator deployment
action; the lab verifies the configuration and queries, not a hosted stack.

## Log redaction and rotation (Phase 9 Step 9)

Redaction happens at collection time, before persistence or export:

- Control plane and worker wrap their slog handlers with
  `control-plane/logredact` (bearer tokens, `fleet_sa_` keys, password/token/
  secret fields, PEM private keys, keybox XML; sensitive attribute keys are
  redacted by name). Regression: `logredact` package tests and
  `TestWorkerLoggerRedactsSecrets`.
- The gateway redacts its JSON log emitter (`infra/gateway/fleet/gateway.py`,
  `test_redact.py`), including proxy username/password context fields.
- Idempotent replay already nulls one-time keys; AAB conversion redacts
  keystore passwords.

Rotation: `logrotate/zelodroid` covers file-based deployments
(`/var/log/zelodroid/*.log`, daily, 14 compressed generations, copytruncate).
Supervised stdout/stderr deployments rotate through journald or the container
logging driver instead.

## Database backup and recovery (Phase 9 Step 10)

`infra/backup/postgres/` provides the control-plane database protection:

- `archive-wal.sh` enables continuous WAL archiving (`wal_level=replica`,
  `archive_mode=on`, copy-based `archive_command`), restarts the cluster and
  verifies a segment lands in the archive directory.
- `nightly-dump.sh` writes a timestamped custom-format `pg_dump` with a
  SHA-256 sidecar and retains 14 nightly generations.
- `restore-drill.sh` verifies the sidecar, restores into a disposable
  `*_drill` database, checks the schema version and table count, reports the
  elapsed restore seconds and drops the drill database.

Local drill evidence (2026-12-22, portable PostgreSQL 17.6): WAL archiving
verified (1 segment), nightly dump 140,220 bytes with valid SHA-256, restore
into a disposable database completed in 5 seconds at schema version 24 with
43 tables. Production RTO/RPO targets are met by combining the nightly dump
with continuous WAL replay; the measured lab sample is recorded in
`docs/phase-09/STATUS.md`.

`infra/backup/artifact-replicate.sh` replicates tenant artifacts between two
S3-compatible stores and verifies object counts; the Phase 9 CI job exercises
it against two MinIO fixtures and compares replicated content byte-for-byte.
Production cross-region targets remain operator-supplied.
