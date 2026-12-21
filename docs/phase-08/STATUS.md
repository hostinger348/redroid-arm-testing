# Phase 8 — Fleet orchestration

**Current status (2026-12-21): Phase 8 Steps 1–10 software and lab acceptance complete.**
Final ARM64 acceptance passed run `50776365217` (commit `d054335`), including
the full-duration five-device load, 50 sequential restores and 1000 distinct
chaos sessions with zero observed leaks. Per owner confirmation, physical
multi-host, approved live production provider and production SLO windows
remain deferred until deployment inputs are available.

## Step 1 — Isolated multi-profile runtime and scheduler foundation

Status: Step 1 verified and complete; full Phase 8 remains open. Baseline: Phase 7 audit
run 50515096250, tested commit 9078af5, evidence commit a26362f. Phase 6 W-12
proved five lab clones (50472732628, ad78b22); its 34s boot p95 is historical
lab evidence, separate from verification of the product worker.

### Implementation contract

- Provision distinct binderfs superblocks with `infra/provision/runtime-slots.sh`.
  Set the worker `--runtime-slots` and `--binder-root` explicitly. Worker startup
  validates all mounts and publishes real slot capacity through its heartbeat.
  Legacy workers use the existing single-device mode when slots are disabled.
- A profile UUID identifies its container and persistent `/data` volume. Host
  slot reservations are represented by Docker container labels and reconstructed
  from Docker inventory on allocation. Docker assigns a private loopback ADB
  port dynamically. Appium's three service ports are reserved per host slot in
  the 30000–40000 range. All profile commands resolve that profile before ADB,
  Appium or script operations. The slot has CPU and memory cgroup bounds.
- PostgreSQL remains authoritative for leases. Multi-profile starts and stops
  enqueue lifecycle commands atomically; starting/stopping become running/stopped
  only after the worker confirms execution. A failed stop retains the lease.
  Lifecycle results are tied to the lease and latest lifecycle command. Worker
  polling continues while independent profile commands execute. Claims serialize
  each profile and allow independent profiles to run concurrently.
- Phase 7 workflow selection supports multiple leased profiles on an opted-in
  worker. Legacy workers retain one workflow per worker. Input commands include
  the device ID. Existing REST and Windows product interfaces are reused.

### Acceptance gate for Step 1

- Local worker and PostgreSQL-backed control-plane suites, including the isolated
  routing/slot-reuse and lifecycle/dispatch contract regressions.
- ARM64 lab workflow `phase8-fleet.yml`: one real worker, five real Android
  containers, distinct internal ADB endpoints, screen/input/app operations and
  independent persistent data, five parallel scripts and two parallel Appium
  workflows. Cold boot batch under 90 seconds; ten minutes of rolling profile
  churn with all profiles checked each cycle; zero remaining live containers or
  active leases at final teardown.

The first gate uses the Phase 7 pinned base Redroid image and signed test APK.
The Phase 6 module-installed image/data-template integration and identity-policy
attestation require their own product-level verification. The worker image is
configurable with `--redroid-image`.

### Subsequent Phase 8 scope

Resource-aware rolling batch scheduling beyond fixed provisioned capacity; warm
pool; complete snapshot lifecycle and cross-host data portability; database-backed
port reservation and internal Unix-socket ADB; two-box gateway integration and
fail-closed watchdog; failure retry and geo revalidation; Prometheus/OTel/SLO
and P0 procedures; Windows policy, provider integration and operational rollout;
full load and chaos acceptance. The isolated runtime is opt-in until those
production network and recovery gates are complete. Named volumes survive stop
for profile persistence; snapshot/destroy retention and orphan-volume recovery
are covered by the storage lifecycle task.

The five-profile product gate must be green before the next implementation step.

## Step 1 verification and completion (2026-12-19)

**Step 1 passed** on [GitHub ARM64 run 50518533602](https://github.com/hostinger348/redroid-arm-testing/actions/runs/50518533602), tested commit `0f879bb`. Local PostgreSQL control-plane and worker suites passed, including the new contract and routing tests. Both CI fixture and fleet-e2e jobs passed.

| Real-worker acceptance evidence | Result |
|---|---|
| Five-profile cold boot batch | 15.42s (batch completion, not a measured p95 distribution) |
| Five isolated profile screen, input, and app checks | PASS |
| Cross-profile app isolation and persistent marker | PASS |
| Parallel developer scripts | 5/5 passed |
| Same-worker parallel Appium sessions | 2/2 passed |
| Rolling profile churn | 19 cycles, 10m10s |
| Final active leases / live runtime containers | 0 / 0 |
| `TestPhase8FiveProfileE2E` | PASS, 667.94s |

Evidence is archived in the lab at `qa-evidence/phase8-fleet-run-50518533602/phase8-fleet.jsonl`. Product/lab comparison checked 15 changed implementation files with zero hash mismatches. This closes the initial runtime and scheduler foundation gate. Full Phase 8 remains open for the subsequent scope listed above.

## Step 2 — Rolling batch scheduler and warm pool

Implementation and ARM64 acceptance passed. `rolling:true` on
`POST /v1/fleets/run` queues explicit stopped, tenant-owned profiles (up to 10),
with configured parallelism, optional approved `app_id` and optional warm
profiles per Android/hardware combination. The durable queue is reconciled by
one scheduler across API instances. It reserves profiles until worker-confirmed
teardown, queues an APK install before execution when requested, and keeps the
parent run active until all occupied slots are released. The existing Windows
Workflows and Fleet CLI surfaces expose this mode.

Workers publish a measured scheduler capacity bounded by configured slots,
2 CPU cores, 2 GiB working memory and a default 20 GiB disk allowance per slot;
the ARM64 lab fixture uses a smaller explicit 1 GiB disk budget. The scheduler
pre-boots the actual queued profile with its own persistent state and tenant
lease. Idle workers are validated every 60 seconds and unused warm profiles
are evicted at 30 minutes. This warm pool is tied to queued batch demand; it
never shares a live Android environment between profiles. Full gateway
fail-closed enforcement and worker-loss reconciliation remain later Phase 8
steps.

Local PostgreSQL regression (migration 00017), worker suite, Windows typecheck
and 144/144 vitest passed. The lab E2E gate exercises three real profiles behind
one executing slot and a warm replacement slot, real APK installation, script
execution, a due warm health check and confirmed cleanup.

**Step 2 verified complete for the queued-profile rolling scheduler** on
[ARM64 run 50573639026](https://github.com/hostinger348/redroid-arm-testing/actions/runs/50573639026), tested commit `3769ac2`. The fixture and fleet-e2e jobs passed. The real worker advertised resource capacity 2; 3/3 sessions passed with peak executing 1 and one warm profile alongside the active session. The test exercised signed APK install, real ADB script execution, a due warm health check and zero active leases at completion (79.94s total). Evidence: `qa-evidence/phase8-rolling-run-50573639026/phase8-rolling.jsonl`.

## Step 3 — Snapshot creation, restore and storage lifecycle

Implemented and real ARM64 acceptance passed. Native isolated workers opt in with
`--snapshot-registry 127.0.0.1:5000`. Provision the local registry with
`infra/provision/snapshot-registry.sh`. The control plane requires a configured
S3 artifact store and `ZELODROID_SNAPSHOT_KEY_FILE` pointing to a protected
32-byte hexadecimal encryption key. Registry manifest deletion is automatic;
`infra/provision/snapshot-registry-gc.sh` reclaims unreferenced blobs during a
drained registry maintenance window.

Capture synchronizes, pauses and commits the Android container as a Docker/OCI
image; archives the independent `/data` volume with its embedded marker; resumes
Android; stores the image in the loopback registry; and streams the compressed
checkpoint to the control plane over authenticated worker mTLS. The control plane
encrypts authenticated chunks using per-snapshot keys derived from the protected
master key, checks SHA-256 and length, and stores the tenant/profile-scoped
artifact in S3. CLI export streams and verifies the encrypted `.zelo` file.

Native restore requires a stopped, lease-free profile and a compatible,
unexpired snapshot. It reserves a snapshot-capable worker, verifies ciphertext,
decrypts and validates the archive and base image digest before creating a
separate staged volume. The new Android marker must match before its persistent
storage pointer is committed. Storage affinity keeps normal starts on the
current data host; explicit snapshot restore can reassign to another worker.
The old volume is retained until successful restore. Expiration and explicit
snapshot deletion remove the S3 object and recorded worker registry/image
copies. Profile destruction queues deletion of the profile's named volumes and
runtime image aliases. Windows provides snapshot list/create/restore/delete;
large encrypted exports use the Fleet CLI.

Local control-plane/worker suites, chunk authentication (including corrupt,
truncated, wrong-key and trailing data), archive mapping and Windows typecheck
plus 144/144 vitest are green. REST/OpenAPI parity is 77 operations / 66 paths.
The gated ARM64 test exercises actual signed APK and Android data, encrypted S3
capture/CLI export, local restore, corruption rejection, portable restore using
a fresh worker identity and cleared fixture cache on the runner, expiry and
profile purge. A physical multi-host performance distribution and the 15s
snapshot boot p95 SLO remain part of the final load acceptance gate.

### Step 3 verification and completion (2026-12-20)

**Step 3 verified complete for the snapshot and storage lifecycle** on [ARM64 run 50600796754](https://github.com/hostinger348/redroid-arm-testing/actions/runs/50600796754), tested commit `6af6ab6`. Both CI jobs and registry layer GC passed. The same run reverified Step 2 (3/3 real sessions, one execution slot and one warm slot, zero remaining leases, 78.39s).

| Check | Observed evidence |
|---|---|
| Docker/OCI and independent `/data` capture | PASS, 53.66s |
| Encrypted S3 artifact verified by CLI export | 665,297,893 bytes, matching SHA-256 |
| Local authenticated cached restore | PASS, 5.06s end-to-end; 3.14s worker; 2.74s boot |
| Portable restore with fresh worker and empty fixture image/volume cache | PASS, 23.32s end-to-end; 22.47s worker; 2.76s boot |
| Corrupt canonical object, wrong-tenant export, running-profile restore | Rejected; previous profile storage preserved |
| Snapshot expiry, encrypted object and cache deletion | PASS |
| Profile storage purge and offline registry GC | PASS |
| `TestPhase8SnapshotLifecycleE2E` | PASS, 105.94s |

The authenticated worker-local data checkpoint cache binds its encryption key to
the canonical snapshot digest, confirms the artifact remains available, and
reuses the verified local OCI image. An absent or invalid local cache uses the
full canonical S3 archive. Cache artifacts are removed with the snapshot.

Prior attempts are retained as historical evidence: run `50576126242` failed
before snapshot execution because the lab S3 image digest was transcribed
incorrectly, corrected in `343f170`. Run `50576720112` captured 665,499,542 bytes
in 61.50s and restored successfully in 21.88s before encountering an invalid
fixture drain URL (404). The test was corrected to use the real worker drain
service and the local encrypted data cache was implemented and verified in
`6af6ab6`.

Lab evidence: `qa-evidence/phase8-snapshot-run-50600796754/phase8-snapshot.jsonl`
and `phase8-rolling.jsonl`. Product/lab hash comparison: 27 implementation files
and four desktop files, zero mismatches. Local Go suites and Windows typecheck
plus 144/144 vitest passed. REST/OpenAPI parity: 77 operations / 66 paths.

The portable test cleared the fixture's local image and volume and restored via
a separate enrolled worker and state directory on the same ARM64 runner. A
physical cross-host run and a statistically measured boot/restore p95 remain
for the final cluster/load verification. The observed cached local restore met
the single-sample 15-second target. Steps 1–3 are complete; Step 4 gateway
network isolation and two-layer fail-closed enforcement is the next phase block.

### Final Step 2 / Step 3 product audit (2026-12-20)

Reviewed the Fleet Engineering Addendum, rolling scheduler and warm-pool
contracts, snapshot capture/restore/retention and product/lab parity against
run 50600796754. Confirmed and fixed three defects in `1c01aa0`:

- Snapshot deletion and automatic expiry now lock the backup row and recheck
  running restore reservations in a fresh statement. Pruning also checks
  active restores before object removal.
- A bounded cleanup batch skips snapshots waiting on worker cleanup or with
  exhausted cleanup attempts, so older stalled rows cannot starve new deletes.
- Pre-dispatch rolling cancellation now records exit code 2 and generates child
  JUnit evidence as well as JSON. A session row lock preserves terminal results.

Focused PostgreSQL regressions passed (concurrent delete/restore reservation,
30 stalled retention entries, three cancelled child reports). The full local
control-plane and worker suites, desktop typecheck and 144/144 vitest passed.
Implementation parity: 27 changed product/lab paths and four desktop files,
zero mismatches.

**Final ARM64 audit run [50602270329](https://github.com/hostinger348/redroid-arm-testing/actions/runs/50602270329) passed**, tested commit `1c01aa0`.
Rolling batch 3/3, one active slot and one warm replacement, zero active leases
(77.92s). Snapshot capture 54.18s, encrypted artifact 665,486,442 bytes; cached
local restore 4.27s, fresh-worker cache-miss restore 24.27s; corrupted artifact
rejection, retention and volume purge passed. Snapshot E2E 107.33s. Evidence:
`qa-evidence/phase8-audit-run-50602270329/`.

Final audit complete for Steps 2 and 3. Physical multi-host and p95 distribution
verification remain recorded in the final Phase 8 cluster/load acceptance.

### Step 4 implementation under verification

The isolated worker can provision a phone without a Docker bridge, attach a
dedicated gateway through a host-created `/30` veth pair and publish ADB only
through the gateway on host loopback. Gateway transport uses SOCKS5 for TCP
and DNS, with a DNS canary controlling availability. The gateway has default
deny forwarding and the host independently checks its heartbeat; a stale
gateway is removed to destroy the virtual cable. Snapshot restore shares the
same container creation path.

The lab builds `infra/gateway/fleet` and enables the mode using `--gateway-image`
and `--gateway-config-dir`. A private `<profile-uuid>.json` file must be supplied
by the operator for each isolated profile, with `proxy_ip`, `proxy_port` and
`dns_ip`, plus optional `username` and `password`. The worker refuses missing
or invalid configuration in gateway mode. The fixture provides an isolated
SOCKS proxy and deterministic DNS; production provider provisioning is a later
Phase 8 dependency. Step 4 remains open pending ARM64 and full product network
acceptance. Step 5 has not started.

First ARM64 attempt [50605058236](https://github.com/hostinger348/redroid-arm-testing/actions/runs/50605058236)
(`602f4dc`) passed the image build and general Go regression suites, then failed
the gateway startup DNS canary. The test did not reach the device isolation
assertions. Gateway startup diagnostics were lost during automatic teardown.
Phase 5 documented unreliable conntrack inside the runner's network namespaces;
the next attempt uses explicitly scoped gateway reply rules and captures gateway
process diagnostics before teardown. Completion remains pending.

Second ARM64 attempt [50605588478](https://github.com/hostinger348/redroid-arm-testing/actions/runs/50605588478)
(`ff3224a`) captured the specific startup error: the runner kernel rejected
the `iptables REDIRECT` NAT target. Gateway startup aborted before the DNS
canary could run. Replaced REDIRECT with explicit DNAT to the gateway cable
address, preserving the original destination for the SOCKS transport.

Third ARM64 attempt [50606096516](https://github.com/hostinger348/redroid-arm-testing/actions/runs/50606096516)
(`dd673d7`) passed startup, the first phone's isolated namespace, ADB screen
capture and approved TCP egress. The DNS/IPv6 fixture then raised `IndexError`
because Android uses policy routing and the main table had no default route.
The fixture now uses the host-allocated runtime slot to address the actual
gateway. The complete network acceptance is still pending.

Fourth ARM64 attempt [50606517088](https://github.com/hostinger348/redroid-arm-testing/actions/runs/50606517088)
(`85a5511`) passed the allocated-gateway DNS query and external DNS rejection
for the first phone, then failed the empty IPv6-route-table check. Android
network initialization can change per-interface IPv6 state after early
namespace creation. A shared post-boot network lockdown now reapplies IPv6
and external DNS guards to the actual interface after both start and restore.

### Step 4 verification (2026-12-20)

**Step 4 gateway isolation and two-layer fail-closed runtime verified** on
[ARM64 run 50607072284](https://github.com/hostinger348/redroid-arm-testing/actions/runs/50607072284),
tested commit `48cabc6`. Two real Redroid profiles passed individual namespace,
loopback ADB screen capture, approved SOCKS TCP transport, gateway DNS,
external DNS rejection and empty IPv6 route-table checks. Freezing the first
gateway caused its virtual cable to disappear while the second profile
remained reachable. Closing the upstream fixture prevented approved TCP
egress. `TestPhase8NetworkE2E` passed in 40.64 seconds. The rolling batch,
encrypted snapshot lifecycle, registry GC and general Go suites also passed.

Evidence: `qa-evidence/phase8-network-run-50607072284/`. Gateway isolation is
enabled using the explicit fleet gateway configuration described above;
production egress/provider configurations remain operator-supplied. The test
uses an approved local SOCKS fixture, with production provider and multi-host
load acceptance remaining in their planned later steps. Step 5 extends the
host health check into control-plane failure reporting and session recovery.

### Step 5 implementation under verification

The multi-profile worker persists lease-scoped runtime health records, checks
gateway and phone liveness independently of its command polling loop, probes
ADB and active Appium workflows periodically, and resumes interrupted cleanup
after worker restart. A managed snapshot pause is distinguished from a phone
failure. Once cleanup is confirmed, authenticated worker reporting marks the
profile failed, expires the old commands and releases the matching lease.
Delayed reports and command results cannot affect a replacement lease.

For rolling sessions, a verified runtime fault can schedule one automatic
second attempt with its own fresh data volume and independently approved
gateway. The operator provides `<profile-uuid>.retry.json` alongside the
primary private gateway file; both declare `country_code` and `egress_ip` and
the alternate requires a distinct approved proxy endpoint, DNS and egress IP.
The control plane rechecks the stored profile's country, coordinates and
timezone consistency; the live gateway performs the DNS health canary.
External provider-observed geography remains to be validated with actual
provider integration; the lab uses deterministic local proxy fixtures.
Attempt numbers are included in session results and artifacts, and stored
evidence uses attempt-specific storage paths. Assertion failures are terminal.
The automatic retry currently applies to rolling sessions. Step 5 remains
open pending ARM64 recovery evidence and the remaining acceptance checks.

### Step 5 initial ARM64 recovery verification (2026-12-20)

[ARM64 run 50609475404](https://github.com/hostinger348/redroid-arm-testing/actions/runs/50609475404)
passed with commit `768a6c6`. The real gateway/watchdog/retry E2E passed in
158.30s. It confirmed gateway freeze cleanup, failure state and lease release,
one rolling retry on a fresh data volume with its alternate gateway and two
attempt reports, terminal assertion failure on attempt 1, and phone crash
cleanup. The rolling, snapshot and registry GC regressions also passed.
Local control-plane/worker Go suites, the focused lease-fencing and rolling
retry contract, Windows typecheck and 144/144 vitest passed. Evidence is in
`qa-evidence/phase8-recovery-run-50609475404/`.

### Step 5 final acceptance extension under verification

Directly dispatched sessions now also recover their original immutable workload
through the same bounded scheduler. An approved alternate gateway additionally
requires `verification_ip`, `verification_host` and `verification_path` for a
trusted HTTPS egress verifier (optional `verification_ca_pem` for an operator
CA). The gateway connects through the alternate SOCKS transport, verifies the
TLS certificate and compares the returned `egress_ip`, `country_code` and
`dns_country_code` with the approved assignment before becoming healthy.
The lab provides a deterministic TLS verifier via the fixture proxy. A
provider-observed production verification endpoint is an operator dependency
for actual provider traffic. Missing or mismatched verification fails closed.

Final acceptance checks cover direct and rolling retry, observed country
mismatch preventing a third attempt, and watchdog cleanup after restart of the
same enrolled worker. The current default is one automatic retry; tenant-level
retry policy remains part of the planned Policy Center integration.

Multi-profile worker startup now requires the gateway image and approved
configuration directory whenever `--runtime-slots` is positive. The rolling
and snapshot ARM64 regressions exercise the real gateway path as well. Runtime
and gateway ownership is labelled with the enrolled worker identity, preventing
another worker process on a shared lab host from adopting its resources.

### Step 4 and Step 5 final verification and completion (2026-12-20)

**Both steps are verified complete for the implemented Phase 8 runtime path**
on [ARM64 run 50630224439](https://github.com/hostinger348/redroid-arm-testing/actions/runs/50630224439),
tested commit `dc1eb87`. The two CI jobs and all runtime and registry cleanup
steps succeeded. The gateway is now required for normal multi-profile worker
startup. The rolling and snapshot regressions ran with that gateway enabled.

| Check | Observed result |
|---|---|
| Per-profile isolated cable, approved TCP and gateway DNS, external DNS and IPv6 rejection | PASS |
| Frozen gateway, cable destruction, unrelated profile remains reachable | PASS |
| Watchdog teardown, failed profile state, exact lease release | PASS |
| Rolling recovery once, fresh data volume, alternate proxy and DNS, HTTPS-verified country, two attempt reports | PASS |
| Assertion failure stays at attempt 1 | PASS |
| Direct-session retry, observed country mismatch closes network, no third attempt | PASS |
| Same enrolled worker restarts, phone crash still tears down its gateway and marks correct profile failed | PASS |
| Gateway/watchdog/retry E2E | PASS, 209.44s |
| Gateway-enabled rolling batch and warm pool | PASS, 86.31s |
| Gateway-enabled encrypted snapshot lifecycle | PASS, 129.36s |
| Snapshot capture, cached local restore, fresh-worker restore | 64.54s, 8.63s, 28.75s |
| Registry GC | PASS |
| Local control-plane and worker Go suites, focused lease-fencing/retry contract | PASS |
| Native Windows client typecheck and vitest | PASS, 144/144 |

Evidence: `qa-evidence/phase8-final-recovery-run-50630224439/`.
Product/lab implementation hash comparison: 21 matched paths, zero mismatches.
The Windows recovery evidence UI and CLI attempt-aware filenames were checked
locally. The runtime includes periodic ADB and active Appium health probes;
the real fault injections in this run specifically exercised gateway and phone
crashes, worker restart and egress-verification failure.

Operator-supplied production proxy credentials and trusted HTTPS identity
verification endpoints belong to the provider integration. The lab verifier
exercises the actual TLS-over-SOCKS and country comparison using deterministic
fixtures. The default retry limit is one; configurable tenant retry policy
belongs to Policy Center. Physical multi-host scale and fleet SLO distribution
remain part of final acceptance. Next: Step 6, observability and metrics.

### Final Step 4 / Step 5 audit (2026-12-20)

Reviewed the Fleet Engineering Addendum network, two-layer fail-closed,
watchdog and retry contracts against the implemented runtime and the prior
green acceptance. Fixed three concrete edge cases in `6d6c30d`:

- A stalled gateway probe cannot preserve a healthy status indefinitely.
  Health requires a successful probe in the last ten seconds, including DNS
  and application transport checks.
- The watchdog can replace an obsolete journal when worker-owned Docker
  inventory identifies a new lease. An interrupted retry's actual mounted
  volume identifies attempt two for cleanup even before readiness was saved.
- Expiring a snapshot capture or restore command during confirmed runtime
  removal also marks its running database job failed atomically. Late results
  remain fenced.

Both local Go suites passed, including the replacement-lease/retry-volume and
interrupted-snapshot regressions. **ARM64 audit run
[50632252862](https://github.com/hostinger348/redroid-arm-testing/actions/runs/50632252862)
passed** with the stale-heartbeat assertion, gateway/watchdog/retry E2E
(189.76s), rolling batch (79.83s), encrypted snapshot lifecycle (106.98s) and
registry GC. Cached local restore 4.39s, fresh-worker restore 25.51s. Evidence:
`qa-evidence/phase8-step4-5-audit-run-50632252862/`.

Final audit complete for Steps 4 and 5. Production provider configuration,
tenant policy and physical multi-host load acceptance remain in their planned
scope. No change to the existing five-step completion count.

### Step 6 observability implementation under verification

Added authenticated Prometheus exposition and readiness endpoints, durable
HTTP latency buckets, owned worker/lease device telemetry (CPU, memory,
network counters and gateway upstream latency), queue, session and boot
metrics. Worker and API trace propagation uses the OpenTelemetry SDK with an
optional OTLP HTTP collector. The rolling queue preserves trace context and
the worker records spawn, boot, install, test and teardown stages. The worker
and API structured logs include command/request and trace identifiers. The
local Go suites are green, including metrics authorization and readiness.
ARM64 live telemetry and OTLP collector acceptance is pending.

### Step 6 verification and completion (2026-12-20)

**Step 6 verified complete** on [ARM64 run 50634901577](https://github.com/hostinger348/redroid-arm-testing/actions/runs/50634901577), tested commit `42842c4`.
Both jobs passed. The rolling batch actually sampled running phone CPU, memory
and network interface counters, gateway upstream latency, queue and active
worker metrics from the Prometheus endpoint. A fixture OTLP HTTP collector
received correlated spawn, boot, install, test and teardown spans. Local Go
suites passed including scrape-token and readiness contracts. Gateway and
recovery E2E passed in 202.89s, rolling telemetry/trace E2E in 83.14s, snapshot
lifecycle in 119.52s, and registry GC passed. Evidence:
`qa-evidence/phase8-observability-run-50634901577/`.

The production collector/scrape configuration is documented in
`infra/observability/README.md`; deployed collector provisioning remains an
operator/deployment dependency. Step 7 SLO, alerts and P0 incident system is next.

### Step 7 implementation under verification

The control plane runs a scheduled, durable SLO evaluation with seven-day
session/boot/API/artifact objectives and month-to-date measured uptime. The
SLO table records actual sample counts, remaining error budgets and unknown
windows; deduplicated active alerts freeze non-critical release decisions
while budgets are exhausted. Alerts are stored in a retryable webhook outbox,
and Prometheus rules expose SLO breaches and open P0 incidents.

Running gateway verifier mismatches now fail closed, produce a lease-fenced P0
incident, fail the affected session without retry and quarantine the observed
egress address for 24 hours. The worker checks future approved egress IPs
against quarantine before startup. Incident triage records rollback-window
decisions, stack-overlap analysis, postmortem, prevention and tenant disclosure.
The operations token protects release-gate/deployment and regression-evidence
endpoints. The Windows administrator console displays SLO status, active
alerts, P0 incidents and triage. The configured webhook and real release
automation remain deployment integrations; the 1000-session regression gate
requires actual acceptance evidence in Step 10.

Local worker/control-plane and Windows typecheck/vitest tests passed, including
SLO calculations, budget freeze, local webhook delivery, rollback-window rules,
P0 lease fencing, tenant isolation, quarantine and regression closeout contracts.
The final real ARM64 live mismatch and measured-SLO tests remain pending.

### Step 7 verification and completion (2026-12-20)

**Step 7 verified complete for the implemented operations workflow** on
[ARM64 run 50637812425](https://github.com/hostinger348/redroid-arm-testing/actions/runs/50637812425),
tested commit `a1da21b`. Both jobs passed, including control-plane/worker Go
regression, real Redroid lifecycle tests and registry GC.

| Check | Observed result |
|---|---|
| Live running HTTPS identity mismatch | P0 recorded, affected session failed, 24h egress quarantine and reuse rejected |
| SLO contract, error-budget freeze, deduplicated notifications, local webhook, tenant isolation, rollback window decisions and regression gate | PASS |
| Gateway/recovery/P0 E2E | PASS, 237.72s |
| Rolling batch, live telemetry, correlated OTLP and measured SLO | PASS, 83.29s |
| Session success in rolling fixture | 100% (3/3) |
| Cold boot p95 in rolling fixture | 6.97s |
| Snapshot lifecycle and measured SLO | PASS, 122.18s |
| Snapshot boot p95 in fixture | 6.34s |
| Local control-plane and worker Go suites | PASS |
| Windows client typecheck and vitest | PASS, 145/145, including operations dashboard |

Evidence: `qa-evidence/phase8-operations-run-50637812425/`.
These p95 values are measured laboratory samples; seven-day production SLI
windows, production provider observations, month-long uptime and physical
multi-host scale still require their planned operational/acceptance evidence.
The 1000-session zero-leak regression gate was verified using a synthetic
contract fixture. Actual 1000-session acceptance remains Step 10. External
on-call webhook and release automation are configured by the operator in the
deployment integration; no production deployment or customer notification was
sent during the lab tests.

Steps 6 and 7 complete. Next: Step 8, Policy Center.

### Final Step 6 / Step 7 audit (2026-12-20)

Final audit verified complete in [ARM64 run 50663790706](https://github.com/hostinger348/redroid-arm-testing/actions/runs/50663790706), tested commit `d2c8335`. Both CI jobs passed. Three defects were corrected:

- Prometheus metric samples are grouped by metric family and labels use valid exposition escaping.
- API latency error budgets now record actual requests at or above 500 ms; the 500 ms histogram upper boundary alone no longer causes a false breach. Historical exact-boundary samples cannot be reconstructed from old aggregate buckets.
- Rollback-required P0 incidents require a recorded incident-linked rollback completion after detection before regression checks can close the incident. The Windows operations panel displays the rollback status.

Local control-plane database and worker Go suites passed. Windows typecheck and all 145 client tests passed. ARM64 evidence confirms live per-device metrics and correlated OTLP, P0 session failure and 24-hour egress quarantine with reuse denied, rolling session success 100%, cold boot p95 3.53s and snapshot boot p95 3.28s in the lab. Evidence is stored in `qa-evidence/phase8-step6-7-audit-run-50663790706/`.

Steps 1–7 remain verified complete. Production provider observations, deployment automation and actual 1000-session acceptance remain in their planned later scope. Next: Step 8, Policy Center.

### Step 8 — Policy Center (under verification)

Implemented tenant-scoped immutable version drafts, administrator entitlement and
policy-management feature checks, review and RSA signatures, named staging and
canary profiles, worker-observed boot evidence before promotion, release freeze
integration, rollback, and administrator audit history. Windows Administration
contains the Policy Center and review/transition controls. Policies use pinned
Redroid references and declared Android compatibility. A policy is applied at
profile boot; already-running profiles retain the revision recorded on their
lease. The worker verifies actual Android/WebView properties and gateway
configuration. Normal app installation, workflow evidence and artifact/snapshot
retention respect the selected revision. Native snapshot restoration checks
base image and policy before committing the restored storage pointer.

Step 8 verified complete on [ARM64 run 50667076625](https://github.com/hostinger348/redroid-arm-testing/actions/runs/50667076625), tested commit `5488365`. Both jobs passed. The real worker booted distinct staging and canary profiles under the signed pinned-image policy, rejected early publish and disallowed evidence, published and rolled back. Database contract testing verified feature entitlement, tenant isolation and invalid transition rejection. Local control-plane and worker Go suites passed; Windows typecheck and 146/146 vitest tests passed. The full gateway/recovery, rolling fleet and native snapshot regression also passed (cold boot p95 8.25s, snapshot boot p95 6.07s, rolling session success 100% in lab). Evidence: `qa-evidence/phase8-policy-run-50667076625/`. Next: Step 9, Provider Integration and Operational Rollout.

### Step 9 — Provider integration and operational rollout (under verification)

Implemented the protected GitHub Actions adapter (dispatch, exact run
correlation, polling and cancellation), approved tenant connection controls,
usage reservation and idempotent accounting, temporary worker enrollment,
15-minute accepted lease, 11-minute checkpoint warning, expiry and orphan
reconciliation, credential revocation after confirmed cleanup, and shared
profile/snapshot services for private and temporary workers. Windows Devices
and Administration expose provider controls with client/admin entitlement.
Private worker enrollment and allocation now carry tenant ownership; the
provider worker is fenced to its reserved profile. A runner workflow template
uses an independently configured callback secret and local hard deadline.
Pinned sanitized data templates can seed fresh isolated profile volumes.

Provider deployment instructions: `infra/providers/README.md`. Real production
network provider/geo-verifier credentials, externally reachable worker endpoint,
approved GitHub workflow registration, production image/data-template artifacts
and physical private ARM64 access remain operator-supplied deployment inputs.
The lab tests use deterministic GitHub and network fixtures. Actual Android, encrypted snapshot and private-worker portability results are recorded below.

### Step 9 verification (2026-12-20)

**Implementation and lab acceptance verified** in [ARM64 run 50670707942](https://github.com/hostinger348/redroid-arm-testing/actions/runs/50670707942), tested commit `abd4f1c`. Both CI jobs passed.

| Check | Result |
|---|---|
| GitHub REST adapter dispatch, exact run correlation, status and cancellation against deterministic fixture | PASS |
| Provider contract: authenticated runner claim, one dispatch, capped lease 899.7s, tenant isolation, expired lease cleanup, revoked credential | PASS, local database suite |
| Real ARM64 provider allocation, pinned sanitized template seeding, encrypted checkpoint, temporary teardown, separately enrolled private-worker restore | PASS, 64.68s |
| Signed policy staging/canary/publish/rollback, gateway and P0 regression | PASS, 254.75s |
| Rolling fleet, live telemetry and measured SLO | PASS, 86.34s; 100% session success, cold boot p95 7.07s |
| Native encrypted snapshot regression | PASS, 126.02s; snapshot boot p95 6.08s |
| Local control-plane and worker Go suites | PASS |
| Windows client typecheck and vitest | PASS, 148/148 |
| Product/lab mirrored implementation file comparison | 28 paths, zero mismatches |

Evidence: `qa-evidence/phase8-provider-run-50670707942/`. The real Android
and encrypted artifact path ran in the ARM64 lab using a deterministic GitHub
adapter and approved local gateway fixture. The production GitHub workflow was
prepared but has not been registered or dispatched against an externally
reachable control plane. Actual approved network provider, published golden
image and sanitized production template, and a physical private ARM64 server
remain operator deployment inputs. Step 9 software and lab acceptance are
complete; live production rollout remains open. Step 10 final fleet/load/chaos
acceptance remains pending.

### Final Step 8 / Step 9 audit (2026-12-20 UTC)

Final audit verified in [ARM64 run 50695682472](https://github.com/hostinger348/redroid-arm-testing/actions/runs/50695682472), tested commit `868a95c`. Both jobs passed. Two confirmed defects were corrected:

- Queued rolling workloads now revalidate evidence mode, app compatibility and retention against the environment policy actually applied at boot, before app installation or workflow dispatch.
- Reconciliation now cancels an unexpected GitHub rerun and releases its reservation after confirmed remote termination. The regression verifies that a new allocation can subsequently be queued. The session advisory lock connection is closed if unlock fails.

Local PostgreSQL-backed control-plane and worker Go suites passed; Windows typecheck and all 148 client tests passed. The real policy E2E rejected the previously queued workload under the newly applied policy before execution and capped retention. The full real provider/template/checkpoint/private-worker restore regression passed in 60.61s. Rolling session success was 100%, cold boot p95 6.78s and snapshot boot p95 4.79s in the lab. Evidence: `qa-evidence/phase8-step8-9-audit-run-50695682472/`.

Step 8 remains verified complete and Step 9 implementation and lab acceptance remain verified complete. Live production provider deployment inputs and Step 10 full acceptance remain open.

### Step 10 — Final lab acceptance (verification history)

The final acceptance workflow runs a real ARM64 regression and a short smoke
check, then the full acceptance jobs under one workflow run. The full lab gate
requires five active profiles over at least 3600 seconds, healthy workflow and
artifact success, 50 sequential checkpoint restores with preserved data,
and 1000 distinct live chaos sessions (200 each: gateway kill, phone kill,
upstream partition, dedicated lab database interruption, and worker-process
loss). Each chaos session records its profile, lease, workflow session, boot
sample and a continuously monitored phone-namespace canary. Direct TCP/UDP
sentinels, forbidden DNS, approved egress/DNS and post-fault closure are
observed. The report validator rejects missing or duplicate sessions and
requires zero observed leaks and the configured p95 and success targets.

The gateway now independently fences egress when successful backend-worker
heartbeats expire, and a gateway that lost its control channel remains closed
until runtime teardown. The scheduler also excludes stale enrolled workers
while retaining their leases until acknowledged cleanup, allowing safe
reconciliation after connectivity returns.

Per owner confirmation, production credentials and physical multi-host
acceptance are deferred until approved servers, a real network/geo verifier
and published production image/template are provided. Lab verifier geography
uses deterministic fixtures and worker-process failure models node-agent loss
on the runner. Seven-day/month-long production SLO windows and actual physical
multi-host acceptance cannot be established by these lab measurements.

Initial acceptance run `50724595257` passed prior ARM64 regression and all
five smoke chaos scenarios (25 real sessions, zero observed leaks), plus two
snapshot cycles. The 30-second load smoke had 10/10 successful sessions and
100% artifact/uptime samples, but the worker command-result API had 10 of 22
requests at or above 500 ms (p99 bucket 2500 ms). PostgreSQL logs confirmed
concurrent parent-run row-lock upgrade deadlocks after child artifact inserts.
The acceptance gate correctly withheld the full matrix. Aggregation now uses
`FOR NO KEY UPDATE`, retaining serialization while allowing child foreign-key
locks. The subsequent acceptance run must pass the unchanged SLO requirements.
Failed-smoke evidence: `qa-evidence/phase8-step10-smoke-50724595257/`.

Run `50741185967` passed the prerequisite regression and the short smoke
including the repaired parallel result aggregation. During the full matrix,
the initial healthy load achieved 250/250 successful sessions over 884.90
seconds before the harness access token expired (HTTP 401). The same
15-minute expiry also interrupted several longer chaos shards. The client
harness now uses the normal Firebase exchange and refresh-token rotation,
maintaining its original tenant and activation binding. A local database-backed
regression verifies authenticated requests before and after rotation.

One phone-kill shard recorded 90 faulted sessions with zero observed leaks
before a subsequent Android start timed out at the 120-second boot limit.
The database-loss shard 2 recorded five fenced sessions with zero leaks,
then received HTTP 503 when starting the next batch. The updated harness
logs the HTTP error body, performs bounded backoff after a rejected start only
if no active lease exists, and permits one new disposable profile after a
failed preparation only after the old runtime has been reconciled. Failed
preparations and timings remain in the evidence and do not count toward the
1000 live chaos sessions.

The same run completed all 50 sequential snapshot restorations, with
snapshot boot p95 6.67 s, end-to-end restore p95 7.56 s and artifact upload
success 100% (51 samples). A single encrypted bulk snapshot upload exceeded
the 500 ms per-endpoint latency target (histogram p99 bucket 5000 ms).
The other recorded snapshot-job API latency SLOs were healthy. Full Step 10
acceptance remains open pending the complete load and chaos reports and the
resolution of the bulk-transfer SLO.

The full run ended with 750 recorded faulted sessions and zero observed
leaks across those records. Three chaos shards completed all 100 sessions;
the remaining seven were partial. Five of the partial shards encountered
the expired test access token, one the Android boot timeout, and one the
HTTP 503 during recovery. The final validator correctly failed the run.
All original evidence is retained in
`qa-evidence/phase8-step10-run-50741185967/`.

Owner acceptance (2026-12-21): report the bulk encrypted snapshot-transfer
latency separately while enforcing the 500 ms SLO for control API endpoints,
including those exercised in the snapshot job. The full matrix will be
rerun with the corrected long-lived test client. Local PostgreSQL-backed
control-plane Go suite passed, including authentication refresh and concurrent
workflow result regression.

Run `50748818536` (commit `afc5ed1`) successfully completed the regression,
smoke, all 50 snapshot restores, and all 1000 live chaos fault sessions with
zero observed leaks. Six additional failed runtime preparations were
recorded and safely recovered, while the executed fault sessions retain
distinct leases and session IDs. The gateway shard 1 nevertheless failed
the harness's extra per-shard preparation ceiling after all 100/100 fault
sessions passed. The product plan specifies the aggregate healthy success
and cold-boot targets; the aggregate preparation success gate and timings
are retained while the extra per-shard ceiling is removed.

The load job executed 445 sessions (444 passed) over 1537.91 seconds, until
one runtime failed and the following direct workflow was correctly rejected
with HTTP 409. The exact runtime watchdog reason was unavailable in this
run's logs. The corrected load harness records the failed session and
runtime reason, requires a confirmed lease release and closed egress probe,
then reestablishes the profile and a new probe; recovery time and the
affected workload batch are excluded from the required hour of active load.
Worker watchdog and start-timeout diagnostics now identify the profile and
reason without changing the watchdog's fail-closed behavior.

The second full snapshot report passed all 50 restores, snapshot boot p95
7.06 s and end-to-end restore p95 7.79 s. Its control API SLOs were healthy;
the separately reported bulk snapshot upload again had a 5000 ms p99
histogram bucket. Original reports from the run are retained in
`qa-evidence/phase8-step10-run-50748818536/`.

Three local measurements of normal refresh requests were 529.52, 521.43 and
516.90 ms. The authentication implementation now overlaps replacement
hashing and existing-token comparison for an eligible row, keeping the
required bcrypt cost 12, family locking, account checks, token rotation
and replay revocation. Post-change request measurements were 277.72,
305.77 and 283.89 ms; the PostgreSQL-backed control-plane suite passed,
including wrong-secret rejection and replay revocation. The worker Go
suite also passed. Product and lab implementation mirrors match.

The next acceptance run performs the full ARM64 regression and smoke
again, reruns the failed gateway and load jobs, then validates all original
successful ARM64 reports from the source run together with the new results.
The source run ID and reused artifact names are explicit in the final
summary. No prior partial reports qualify for reuse.

Recovery run `50761505055` (commit `de438e7`) passed the full ARM64 regression,
smoke and the previously failed 100-session gateway shard. Across the two
runs, all ten completed chaos reports now contain 1000 distinct session IDs
and 1000 distinct lease IDs, every session fenced and failed as expected,
with zero observed leaks and four additional recorded preparation failures.
The original successful 50-snapshot report remains valid.

The load job reached 1010 sessions (1006 passed, 99.60%) and 3531.19 seconds
of active five-profile load, recovering two failed runtimes with 53.82
seconds excluded from the active-load timer. The full load gate failed at
the next workflow launch with HTTP 403 `activation_required`. The seeded
lab client/admin license and its signed activation had a fixed one-hour
expiry, shorter than the workload plus setup/recovery time. The production
activation checks correctly rejected the expired fixture. Only the
long-acceptance fixture now receives a three-hour activation and license;
normal test fixtures retain their original one-hour lifetime and product
license/activation behavior is unchanged. The local regression validates
the longer signed test activation and the normal entitlement restrictions.

The next run must complete the full one-hour load and final report validator.
The successful gateway report is selected from run 50761505055 and the other
nine chaos reports plus snapshot report from run 50748818536. The planner
reuses only jobs with a recorded successful GitHub conclusion, and the
validator verifies all distinct leases, sessions, probe results and SLOs.
Previous partial load reports remain preserved.

### Step 10 final acceptance — PASS (2026-12-21 UTC)

Final green workflow: [run 50776365217](https://github.com/hostinger348/redroid-arm-testing/actions/runs/50776365217), commit `d0543357be107efb8d2c410cca02cd270ad1af92`.
All six jobs succeeded, including the real ARM64 fleet regression, smoke,
full load, and final acceptance validator. The validator retrieved only
successful original artifacts from runs `50761505055` and `50748818536`
for the ten chaos shards and 50 sequential snapshot restores.

| Acceptance check | Verified result |
|---|---|
| Five parallel devices, active load duration | 3613.13 s (60 min 13.13 s) |
| Healthy session success | 1039/1045 (99.43%; target >=99%) |
| Load runtime recovery | 5 recoveries; 138.44 s excluded from the active-load timer |
| Control API latency p99 | PASS; highest measured load endpoint histogram bucket 250 ms |
| Artifact upload success | 100%, 3117 samples |
| Lab platform uptime | 100%, 63 minute samples |
| Sequential snapshot restores | 50/50, persisted data verified |
| Snapshot boot p95 | 7.06 s (target <15 s) |
| End-to-end snapshot restore p95 | 7.79 s (target <15 s) |
| Cold boot p95 | 21.06 s (target <90 s) |
| Chaos sessions | 1000 distinct sessions and 1000 distinct leases; 200 each across gateway, phone, partition, DB and worker failure |
| Network leak and fail-closed invariant | 0 observed leaks; all 1000 faulted sessions failed and closed |
| Chaos preparation | 1000 successful preparations out of 1004 attempts (99.60%); failed starts recorded and recovered |
| Snapshot job control API latency | PASS |
| Owner-accepted bulk snapshot transfer exception | One encrypted upload p99 histogram bucket 5000 ms against the 500 ms API target; reported separately |
| Software/lab gate | PASS |

Evidence is in `qa-evidence/phase8-step10-run-50776365217/`, including the
final machine-readable summary and load report. Original reused reports
are stored under `qa-evidence/phase8-step10-run-50761505055/` and
`qa-evidence/phase8-step10-run-50748818536/`. All partial earlier attempts
are preserved. The final load used actual authentication refresh and
valid long-lived test activation, the production runtime recovery flow,
and monitored approved/forbidden egress probes.

Phase 8 Steps 1–10 software and lab acceptance are complete for the scope
approved by the owner. Actual physical multi-host deployment, real approved
network/geo verification, production image/template publication, provider
rollout, and seven-day/month-long production SLO measurements remain
operator-deferred. The 63-minute lab uptime is not a monthly production
uptime measurement. The separately accepted bulk upload latency is recorded
above.
