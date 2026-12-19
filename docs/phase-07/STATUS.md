# Phase 7 status — Apps Tab, CLI, REST, workflows

Date: 2026-12-19. Lab repo: `hostinger348/redroid-arm-testing`, branch
`phase7-apps`. Product tree: `C:\Users\pc\Downloads\new`.

## Ledger (done / partial / pending)

| # | Work block | State | Evidence |
|---|---|---|---|
| 1 | App catalog (57 titles, 5 categories) + custom APK/AAB library + per-profile app state | Done | `catalog_manifest.json`, `handlers_custom_apps.go`, `profile_apps.go`, worker `apps.go`; CI `TestAppsE2E`; live Windows e2e |
| 2 | Split-bundle catalog install (`adb install-multiple`) | Done | worker `apps.go` bundle branch; `TestBundleInstallUsesInstallMultiple`; `TestCatalogInstallE2E` |
| 3 | AAB upload → universal APK via bundletool | Done | `aab.go`; `TestAABUploadConverts`, ARM64 run 50513615608 |
| 4 | Appium YAML workflows, 3 parallel levels, 3 evidence modes | Done | CI `TestWorkflowParallel`, `TestAppsE2E` evidence-policy assertions |
| 5 | Developer script runs (Python/JS), same lease/evidence/retention | Done | worker `script.go`; `TestScriptExecutor*`; `TestScriptRunContract`; `TestScriptE2E`, ARM64 run 50513615608 |
| 6 | Fleet CLI: 8 groups, ~32 commands incl. `snapshot export`, `script run`, `logs --type`, `app update` alias | Done | `cmd/fleet/main.go`; live Windows e2e drives the compiled CLI |
| 7 | REST parity: 9 endpoint groups, 76 operations / 65 paths | Done | `TestOpenAPIRouterDrift`, `TestOpenAPISchemaConformance` |
| 8 | JSON + JUnit reports, tenant-scoped S3 artifacts, retention | Done | `workflow_results.go`, `artifact_storage.go`, migration 00015; CI evidence artifacts |
| 9 | Snapshot export surface (REST + CLI), fail-closed until worker capture | Done | migration 00016, `handlers_backups.go` export; `TestSnapshotExportRoundTrip` |
| 10 | Windows client Apps / Workflows / ProfileApps / ProfileAccount tabs | Done | typecheck + 144 vitest; live native Windows e2e 9/9 |

## Partial / owner-accepted

- **Catalog publisher binaries (57).** Operator-supplied deployment assets,
  accepted 2026-12-19 (see `CATALOG.md`). Provenance researched for all 57
  (48 signers verified); `infra/catalog/fetch.sh` + `provenance.json` provide
  download/verify/pin tooling; install mechanics CI-proven. Mirror bot
  protection prevents reliable bulk CI download; entries stay `available:false`
  until an operator supplies verified APKs.
- **Worker-side snapshot capture / restore / cross-host.** Phase 8 (README
  Phase 8 "snapshot creation and restore"). Phase 7 exposes the export surface
  and fails closed until a worker reports a storage reference + digest.
- **Per-profile storage layout (Addendum 11.4).** Phase 8 multi-profile runtime.
- **Generated SDK clients (Addendum 11.2).** OpenAPI is published; client
  generation/publish belongs to the release pipeline (Phase 10).

## Pending (Phase 8, not Phase 7)

Multi-profile worker runtime, five-profile ten-minute churn, port pool,
scheduler/warm pool, full snapshot lifecycle.

## Verification record

- Local: control-plane + worker `go build`/`go test` green against real
  PostgreSQL (migrations to 00016); client vitest 144/144.
- Live native Windows e2e: `qa-evidence/phase7-live-windows.json` 9/9
  (stack migrate, API live, machine activation, operator exchange, 57-title
  catalog, signed APK upload + library, workflow fail-closed, snapshot export
  fail-closed).
- ARM64 CI (`phase7-apps.yml`): fixture build (APK+AAB), catalog-source report,
  apps-e2e (apps, workflows, script, AAB, catalog install, snapshot export).
  Green anchor runs: 50477874720, 50478836409, 50479274849, 50480900823,
  50481414850, 50482043429; Phase 5 regression 50482529339.
- Final close-out run: [50513615608](https://github.com/hostinger348/redroid-arm-testing/actions/runs/50513615608), commit `ce5bb9e` — success, 13 test passes, zero test failures or skips. The optional catalog sourcing job was skipped in accordance with the owner-accepted deployment boundary. Evidence is in `qa-evidence/phase7-apps-run-50513615608/phase7-apps.jsonl`.

## Close-out verification (2026-12-19)

Phase 7 **core is complete and verified**: local Go suites green (migrations to
00016), client vitest 144/144, live native Windows e2e 9/9, and the earlier green
ARM64 runs prove apps install/uninstall, workflows + parallel + evidence modes,
snapshot export contract, script-run contract and OpenAPI/REST parity.

The three failures in run `50510584338` were traced to two concrete causes.

1. `TestAABUploadConverts` — the pinned bundletool 1.17.2 archive includes an
   x86-64 Linux `aapt2` (ELF machine 62) while the runner is AArch64.
   `ZELODROID_AAB_AAPT2` now allows an explicit native executable. CI uses the
   official Google Maven `9.5.0-alpha08-16409357-linux_arm64` artifact, verified
   as ELF machine 183 and SHA-256 pinned. The same override passed conversion
   of the downloaded CI fixture on the local Windows JDK 21 host.
2. `TestScriptE2E` and `TestCatalogInstallE2E` — the shared lab worker fixture
   called `defer cancel()` inside the setup helper, terminating the worker as
   soon as it returned. The fixture now owns the process until test cleanup,
   waits for the actual start command result and completes its stop before
   releasing the fixed ADB port. Script stdout is retained even when it
   contains only structured steps, and the CLI test uses fixture authentication.

Fix commit `f96da84` and earlier status commit `b10bb72` were pushed. Run
`50513118815` stopped at setup because a 63-character transcription of the
pinned SHA-256 was rejected. The exact 64-character checksum was set directly
from the independently downloaded artifact in commit `ce5bb9e`; the owner
approved one further CI run.

The approved run `50513615608` completed successfully. The final evidence
contains the following real end-to-end results:

| Test | Result |
|---|---|
| `TestAABUploadConverts` | PASS, 1.05s |
| `TestScriptE2E` | PASS, 10.22s; REST and CLI script executions passed, each with two steps including an actual ADB boot-state check |
| `TestCatalogInstallE2E` | PASS, 9.18s overall; signed fixture catalog installation confirmed in 1.918s after the device was ready |

Local verification passed both Go suites against PostgreSQL migration 00016,
the downloaded AAB fixture conversion (JDK 21, explicit Windows AAPT2), and
desktop vitest 144/144. The final ARM64 run also retained the 76-operation /
65-path OpenAPI parity, Appium evidence policies, S3 artifact retention,
snapshot export, two-worker dispatch contract, and service-account lifecycle.

## Completion mark (2026-12-19)

**Phase 7 is complete for the owner-agreed scope.** All three deferred
real-device close-out tests are green in run `50513615608`, and there are zero
pending Phase 7 close-out E2E tests. Publisher APK assets remain an
owner-accepted deployment responsibility. Phase 8 work remains in Phase 8,
and generated SDK publication remains in the Phase 10 release pipeline.

Owner-accepted limit: the 57 publisher APK binaries are operator-supplied
deployment assets (see CATALOG.md).

## Final product audit (2026-12-19)

Reviewed the Phase 7 product plan, catalog, implementation, lab evidence and
product/lab source parity. Fixed two script executor defects in `9078af5`:
running scripts now poll for cancellation and stop the interpreter, and an
oversized stdout line now produces a failed step and stops the interpreter
instead of waiting for the execution deadline. Added focused regression tests
for both cases in the lab worker suite.

- Local control-plane Go suite with PostgreSQL, worker Go suite, desktop
  typecheck and 144/144 vitest passed. Existing native Windows evidence is 9/9.
- Final ARM64 CI run [50515096250](https://github.com/hostinger348/redroid-arm-testing/actions/runs/50515096250)
  passed on `9078af5`. The 13 control-plane tests passed, including AAB
  conversion (1.14s), REST/CLI script E2E (9.85s), and catalog install E2E
  (9.02s). Worker suite passed in the same run.
- Lab evidence: `qa-evidence/phase7-apps-run-50515096250/`.

Final audit complete. Zero pending Phase 7 close-out tests for the agreed
product scope. The owner-accepted deployment assets and later-phase work
listed above remain as recorded.
