# Phase 7 status — Apps Tab, CLI, REST, workflows

Date: 2026-12-19. Lab repo: `hostinger348/redroid-arm-testing`, branch
`phase7-apps`. Product tree: `C:\Users\pc\Downloads\new`.

## Ledger (done / partial / pending)

| # | Work block | State | Evidence |
|---|---|---|---|
| 1 | App catalog (57 titles, 5 categories) + custom APK/AAB library + per-profile app state | Done | `catalog_manifest.json`, `handlers_custom_apps.go`, `profile_apps.go`, worker `apps.go`; CI `TestAppsE2E`; live Windows e2e |
| 2 | Split-bundle catalog install (`adb install-multiple`) | Done | worker `apps.go` bundle branch; `TestBundleInstallUsesInstallMultiple`; `TestCatalogInstallE2E` |
| 3 | AAB upload → universal APK via bundletool | Done (code) | `aab.go`; `TestAABUploadConverts` (CI, Java 21) |
| 4 | Appium YAML workflows, 3 parallel levels, 3 evidence modes | Done | CI `TestWorkflowParallel`, `TestAppsE2E` evidence-policy assertions |
| 5 | Developer script runs (Python/JS), same lease/evidence/retention | Done (code+unit) | worker `script.go`; `TestScriptExecutor*`; `TestScriptRunContract`; `TestScriptE2E` (CI) |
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
- Final close-out run: 50510584338 (commit 5d3dc93).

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

The targeted changes await one final ARM64 close-out run. Local verification
passed both Go suites against PostgreSQL migration 00016, the downloaded AAB
fixture conversion (JDK 21, explicit Windows AAPT2), and desktop vitest 144/144.

Owner-accepted limit: the 57 publisher APK binaries are operator-supplied
deployment assets (see CATALOG.md).
