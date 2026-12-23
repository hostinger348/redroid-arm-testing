# Phase 10 — production environment checklist

Launcher: `%LOCALAPPDATA%\ZeloDroid\tools\start-zelodroid-api.ps1` (refuses to
start a second instance; logs to `logs\control-plane-api.log` / `-err.log`).
Restart procedure: stop the `zelodroid-api` process, run the launcher, verify
`GET /health` locally and through the public endpoint.

| Variable | Production value / source | When |
|---|---|---|
| `ZELODROID_DATABASE_URL` | launcher builds it from `secrets\postgres-control-plane.password`; cluster 127.0.0.1:55432, db `zelodroid_control_plane` | set now |
| `ZELODROID_FIREBASE_PROJECT_ID` | `zelodroid-cloud` | set now |
| `ZELODROID_JWT_PRIVATE_KEY_FILE` | `secrets\control-plane-jwt-private.pem` | set now |
| `ZELODROID_SECRETS_KEY_FILE` | `secrets\control-plane-secrets.key` (durable, Step 2) | set now |
| `ZELODROID_WORKER_CA_CERT_FILE` / `ZELODROID_WORKER_CA_KEY_FILE` | `secrets\worker-ca.pem` / `worker-ca-key.pem` (durable, Step 2) | set now |
| `ZELODROID_WORKER_MTLS_ADDR` | `127.0.0.1:8443` | set now |
| `ZELODROID_LICENSE_OWNER_UID` | owner Firebase UID (launcher) | set now |
| `ZELODROID_HTTP_ADDR` | `127.0.0.1:8080` (ngrok forwards here) | set now |
| `ZELODROID_ADMIN_MFA_REQUIRED` | **`true` since cutover 2026-12-22** (owner enrolled same day); launcher sets it | set now |
| `ZELODROID_ACTIVATION_VERSIONS` | comma-separated exact release identifiers; pin at release time (Step 9) | release |
| `ZELODROID_TENANT_RATE_LIMIT` / `ZELODROID_AUTH_RATE_LIMIT` / `ZELODROID_DEVICE_RATE_LIMIT` | defaults approved in Phase 9 (device 60/min); single-node limiter accepted | defaults |
| `ZELODROID_LOG_LEVEL` | `info` | default |
| `ZELODROID_TEST_DATABASE_URL` | disposable `_test` database; local suites only, never production | local only |

Public endpoint: `https://perky-hatchling-smoked.ngrok-free.dev` → PC:8080
(D2: keep for first release). Web portal CSP must add this origin to
`connect-src` at cutover (Step 11) before browser issuance works live.

Observability (Step 7): `infra/observability/prometheus.yml` scrapes
`127.0.0.1:8080/v1/health/metrics`; same-host assumption holds while D1 keeps
production on this PC. Grafana provisioning paths in `infra/observability/README.md`.
External probe: scheduled task `ZeloDroidUptimeProbe` (hourly) curls the public
`/health` into `logs/uptime-probe.log` (Step 10 tabletop gap closure).

Backup (Step 8): WAL `archive_command` → `%LOCALAPPDATA%\ZeloDroid\pgarchive`;
nightly dumps via `infra/backup/postgres/nightly-dump.sh <dump-dir>`; schedule
and offsite encryption per KEY-CUSTODY.md and D6 (RPO 24h / RTO 1h proposed).

Windows file logs have no rotation yet (audit gap 15); apply a size/age-based
rotation task at Step 7/8 ops hardening.

## Restart after PC reboot (services do not auto-start)

```powershell
$R = "$env:LOCALAPPDATA\ZeloDroid"
& "$R\tools\pgsql-17.6\bin\pg_ctl.exe" -D "$R\pgdata\control-plane" -l "$R\pgdata\control-plane-postgres.log" start
powershell -ExecutionPolicy Bypass -File "$R\tools\start-zelodroid-api.ps1"
powershell -ExecutionPolicy Bypass -File "$R\tools\start-zelodroid-observability.ps1"
Start-Process "$R\tools\ngrok.exe" -ArgumentList "http","8080","--domain=perky-hatchling-smoked.ngrok-free.dev","--log=stdout" -WindowStyle Hidden
```

Verify: local `/health`, public `/health` = 200, Prometheus `/-/ready`,
Grafana `/api/health`, `logs/uptime-probe.log`.

## Deploy procedure (D1: owner-PC production, manual gate)

The release pipeline (`phase10-release.yml`) runs the full regression and then
publishes `zelodroid-release-<version>` containing `zelodroid-api`,
`zelodroid-cli`, `zelodroid-migrate`, `zelodroid-keygen`, `zelodroid-worker`
and `SHA256SUMS`. Control-plane binaries carry `buildinfo` version/commit/build
time; the worker reports its version through `-agent-version` at deploy time.

1. Download the artifact for the approved tag; verify every SHA-256 against
   `SHA256SUMS` before replacing anything.
2. Stop the `zelodroid-api` process; replace `tools\zelodroid-api.exe` with the
   artifact binary; run `zelodroid-migrate` against the production database if
   the release includes migrations.
3. Start via `start-zelodroid-api.ps1`; verify `/health` reports the released
   version and commit, locally and through the public endpoint.
4. Worker hosts: replace the agent binary and restart with the same
   `-agent-version` as the release; enrolled identities survive because the
   worker CA is durable (Step 2).
5. Record the deployed version, commit and artifact checksums in the release
   changelog (Step 9). Rollback = redeploy the previous approved artifact.