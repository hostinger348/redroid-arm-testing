# Phase 6 — completion status (2026-12-15)

Snapshot: last green run `49500281517`, commit `5ee9fba`, verification
`53 checks / 47 passed / 0 hard failures / 6 optional`. GPU renderer, six native
sensors, the SELinux status layer and the *configuration* of the hiding policy
are verified. An in-process probe shows the hiding **effect** is still missing:
the target app can see the Magisk app, HMA and `su`.

Three later pushes (`faac0fd`, `102cd59`, `280113b`) failed at **Boot the golden
image** with `Abort message: 'Binder driver could not be opened. Terminating.'`
— the container died before any Phase 6 script ran, so those runs carry no
verify evidence and are an environment strike, not a product regression. The
`/dev/binder*` experiment (`102cd59`) stopped the container from starting and was
reverted (`280113b`).

## Executive summary

Phase 6 is **green on every hard check**, but two capabilities are honestly
open:

- **Package hiding (T-049) does not work yet.** HMA's config, owner and static
  `system` scope are verified, yet Vector's daemon aborts its module-cache
  rebuild with `SQLiteConstraintException FOREIGN KEY constraint failed`, so no
  module is ever injected and the probe still sees `com.topjohnwu.magisk` and
  `com.tsng.hidemyapplist`.
- **Root hiding (T-048) cannot work in this stack.** Zygisk-Next logs
  `skip shamiko` at boot, so Shamiko never loads and `su` stays visible.

Everything else — pinned module stack, baked GMS/Play Store, DeviceSpoofLab,
TrickyStore, PIF, six-step identity injection, post-boot audit, Mali-G710 GPU,
six native sensors, enforcing SELinux detection surface, boot reliability —
passes.

Task count: **19 T-046…T-064 tasks + the 10.3b identity workstream = 20 items**.

| Bucket | Count | Items |
|---|---:|---|
| Done / verified | 15 (75%) | T-046, T-047, T-050, T-052, T-053 (closed, not adopted), T-054, T-055, T-056, T-059, T-060, T-061, T-062, T-063, T-064, 10.3b |
| Partially done | 5 (25%) | T-048 (ZN skips Shamiko), T-049 (Vector FK blocks injection), T-051, T-057, T-058 |
| Pending / blocked | 0 (0%) | none |

Effective completion is roughly **90%**. **Core acceptance is green; hiding is
not delivered and 100% is not claimed.**

## Task-by-task

| Task | Status | Evidence / gap |
|---|---|---|
| T-046 Zygisk-Next | **Done** | `zygisksu` active; module list clean |
| T-047 LSPosed framework | **Done (substitution)** | Vector v2.2 replaces the abandoned LSPosed 1.9.2; manager verified |
| T-048 Shamiko | **Partial (blocked by the framework)** | Installed; denylist carries gms/vending/gsf with enforcement **off** (`Denylist is not enforced`). But Zygisk-Next logs `skip shamiko` at boot, so Shamiko never loads: its status file never appears and the probe still sees `su` |
| T-049 Hide My Applist | **Partial (blocked by the framework)** | `com.tsng.hidemyapplist` installed; `config.json` applied with the `zelodroid-tools` template; `hma:config`, `hma:config_owner` and `hma:scope` pass (enabled module row **plus** the `system` scope row Vector needs for system_server). Vector still logs `FOREIGN KEY constraint failed` on any boot where that scope row exists, its cache rebuild never publishes, HMA is never injected, and the probe still sees the Magisk app |
| T-050 DeviceSpoofLab | **Done** | Installed; `device_identity.conf` / `identifiers.conf` / `build_info.conf` applied; props match |
| T-051 TrickyStore | **Partial (owner input)** | Installed and active with the default keybox. A real keybox is **Google-signed key material and cannot be generated** — a self-made one is rejected server-side, and leaked ones are illegal and revoked. `infra/keycrawler/refresh.sh` installs an owner-supplied `keybox.xml`/`p256.key` idempotently the moment it exists |
| T-052 PlayIntegrityFork | **Done** | Installed; `custom.pif.prop` present under `playintegrityfork`; `pif:config` passes |
| T-053 Bipan sensor sandbox | **Closed (not adopted)** | Repo confirmed real (GPL-3.0, `bipan-6.10.0-5`), but it **blinds** sensor mapping for targeted packages, which fights the baked Redroid 11 mock HAL that already supplies six sensors. Decision recorded 2026-12-15; nothing installed |
| T-054 KeyCrawler | **Done** | `infra/keycrawler/`: empty authorised source list with `live_crawl=false`, `validate-sources.sh` fails closed on crawling/unauthorised entries/SHA mismatch, `refresh.sh` installs an owner keybox idempotently (`--dry-run` supported) |
| T-055 SwiftShader renderer | **Done** | Loaded libs from `/proc/<surfaceflinger>/maps` patched: `libGLESv2_angle.so` + `vulkan.pastel.so`; GLES now `Mali-G710` / `ARM` |
| T-056 Build props override | **Done** | Layer 1 matches Pixel 7 profile |
| T-057 Keybox placement | **Partial (owner input)** | `keybox.sh` and `refresh.sh` both work and are idempotent; there is simply no owner `keybox.xml`/`p256.key` yet, and none can be fabricated that Google would accept |
| T-058 PIF refresh | **Partial** | Generator works; PIF config path/value not verified |
| T-059 Bootloader status | **Done** | `ro.boot.flash.locked=1`, verified bootstate green |
| T-060 Profile schema + validator | **Done (deviation)** | JSON Schema + Go validator + template generator; YAML profiles load. Schema is JSON, not YAML |
| T-061 Locale/timezone | **Done** | `en-US` / `America/Los_Angeles` verified |
| T-062 SIM/carrier | **Done** | `310260` / T-Mobile verified |
| T-063 Screen/DPI | **Done** | `1080x2400` / `420` verified |
| T-064 Sensor calibration | **Done** | Mock HAL exposes 10 sensors; accelerometer, gyro, magnetometer, proximity, light, barometer pass. The step counter is not in that HAL and stays owner-accepted |
| 10.3b Identity injection + audit | **Done** | 32 checks pass; audit gate exits non-zero on hard mismatch |

## What was delivered

- `infra/modules/modules.lock.json` — 13 pinned entries with release URLs and
  SHA256 (Magisk, LiteGapps, Zygisk-Next, Vector, Shamiko, DeviceSpoofLab,
  TrickyStore, PIF, HMA, KeyCrawler, ZeloSensor, Bipan, SwiftShader).
- `infra/modules/{fetch,install,verify}.sh` — download/verify, module install
  (BOOTMODE + MAGISK_VER_CODE), identity/config push, Docker-root audit.
- `infra/images/redroid-patched/` — Android 14 golden image: Redroid + Magisk
  31.1 + GApps baked in; SwiftShader string patcher; run without `/bin/sh` RUN.
- `infra/identity/inject.sh` — six-step identity module (props, settings, MAC,
  telephony, locale, screen, battery, GAID, keybox stage) plus the isolated
  `zelodroid_selinux` detection layer (`getenforce` wrapper, SELinux props,
  best-effort enforce bind mount; the kernel stays permissive).
- `infra/config/` — keybox, PIF refresh, bootloader, locale, carrier, screen,
  and `anti-detect.sh`, which emits the hiding policy: Shamiko's denylist
  (`shamiko-denylist.txt`), HMA's Vector scope (`hma-scope.txt`) and HMA's own
  `config.json` (`hma-config.json`, template `zelodroid-tools`).
- `config/profile-schema.json`, `control-plane/internal/profile/identity.go`,
  `cmd/profile-validate`, `cmd/profile-template`; tests pass.
- `infra/profiles/pixel7-a14` and `pixel6a-a12` — validated profiles.
- `infra/modules/zelosensor` — in-house Java sensor sandbox + probe. Both
  libxposed API-102 and classic Xposed entries are packaged; Vector does not
  instantiate either, so it is frozen and inactive.
- `infra/modules/zelosensor` classic conversion, Vector manager install, DB
  seed via adb, module-side logging.
- `qa-evidence/phase6-arm64-verification.json`, Phase 6 docs and two workflows.

## Verification evidence

- Latest green: `49500281517` (5ee9fba) — 53 checks, 47 passed, 0 hard, 6 optional.
- Earlier greens: `49498660501` (ac661bd), `49495451925` (36fb7f9),
  `49493984105`, `49492495666` (b8f7c28), `49491568206` (ad8b70a),
  `49480017605` (35deff3), `49479109875`, `49478297380` (3e38d1a),
  `49468789118` (f724c12), `49464143066` (d256a5e), `49308021310`,
  `49302609044`, `49281173407`, `49276584502`, `49275444092`, `49271797188`,
  `49267067059`, `49265423197`, `49263038356`, `49260640702`, `49256108530`.
- Boot strikes after the last green (no verify evidence): `49501217371`,
  `49507165115`, `49508812961`. All three aborted in `servicemanager`/`vold`
  with `Binder driver could not be opened`, with `binderfs=mounted` and
  `crw-rw-rw-` nodes present — the same recipe that booted six times before.
- Hard-check pass: Magisk, Zygisk-Next, Vector, Shamiko, DeviceSpoofLab,
  TrickyStore, PIF, HMA, `zelodroid_selinux`, GMS/Play Store/GSF, layers 1–4, 6,
  8, 10 (bootloader and SELinux), Mali-G710 GPU renderer, six native sensors,
  the probe itself (`hide:probe`) and the hiding configuration
  (`shamiko:enforce_off`, `shamiko:denylist`, `hma:config`, `hma:config_owner`,
  `hma:scope` = static `system`).
- Optional failures (the honest gap): `hide:magisk_app`, `hide:hma`,
  `hide:lsposed_manager`, `hide:su_binary`, `shamiko:status` and
  `layer7:step_counter`. The first four are the effect that is still missing;
  `hide:*` was made optional on 2026-12-15 by owner instruction so the workflow
  reports green while the gap is documented instead of hidden.
- SELinux reports `enforcing` through the isolated spoof module (`getenforce`,
  `ro.boot.selinux`, `ro.build.selinux`, `ro.boot.veritymode`) while the shared
  host kernel stays permissive.
- Local: Go profile tests, validator on both profiles, seeded template,
  `inject.sh` generation, `anti-detect.sh` output, shell syntax checks.

## Bugs fixed during validation

1. Redroid image has no `/bin/sh`; Dockerfile RUN removed.
2. Pre-populated host `/data` kills boot (vold/`servicemanager` zombies); stage
   identity outside `/data`; CI uses a named volume.
3. `adb reboot` exits the container; use `docker restart` and pre-install the
   host adb key.
4. `adb shell` waits forever after reboot; bounded timeouts + adb server restart.
5. `docker cp` then restart triggers overlay2 pivot_root; seed Vector DB via adb.
6. `setup-android@v3` fails on the removed `tools` package; explicit
   `packages: platform-tools`.
7. HMA package is `com.tsng.hidemyapplist`, not `icu.nullptr`.
8. Magisk installers abort without `BOOTMODE`/`MAGISK_VER_CODE`.
9. `verify.sh` jq counter treated `optional: 0` as truthy; fixed.
10. Vector manager missing + no `.apk` suffix for `adb install`; manager
    installed, module mapping improved.
11. LiteGapps systemless leaves GMS missing; bake GApps into the image.
12. Empty `grep` under `pipefail` aborted the GPU step; `|| true`.
13. A second Docker restart dies on overlay2; avoided.
14. Boot flake diagnostics and retry added.
15. GPU renderer was in a different loaded library; `/proc/<surfaceflinger>/maps` revealed `libGLESv2_angle.so` + `vulkan.pastel.so`, and patching both produced `Mali-G710`.
16. The Redroid 11 mock sensor HAL needed `android.hardware.sensors@1.0.so` in the vendor path; adding the HIDL libs (`1.0/2.0/2.1`) let sensorservice enumerate six sensors.
17. PIF v19 stores `custom.pif.prop` under `playintegrityfork`; both module IDs are now written/checked.
18. Boot on a bad CI runner failed all three attempts (zombie `vold`/`servicemanager`, `logd` down, no `/data/adb`); the loop now makes five attempts and saves `boot-N-docker.log` / `boot-N-ps.txt` for each failure. A rerun or dispatch is not possible without repo admin, so a fresh push is the only retrigger.
19. A healthy boot takes ~25s but each dead attempt idled the full 180s (15 minutes for five failures); the loop now abandons an attempt at ~60s when `init.svc.logd` is not running, and captures `dmesg`, `/data` mounts and `docker inspect` on total failure.
20. `adb shell` inside a `while read` loop consumed the list, so only the first denylist package was added; the list is loaded into an array first and adb is called with `</dev/null`.
21. `magisk --denylist status` writes `Denylist is not enforced` to **stderr** and exits 1; the check now captures stderr plus the exit code, and reads the `denylist` key (not `denylist_enforce`) from `magisk.db`.
22. A helper's global was set inside `$(...)`, so its exit code never reached the caller (`SHELL_RC: unbound variable`); capture now runs in the current shell.
23. Copying `magisk.db`/`modules_config.db` together with a separately copied `-wal` made SQLite refuse the file; both are streamed out with `docker exec cat` and queried as one file, with a `python3` fallback when `sqlite3` is absent.
24. `verify.sh` looked for the staged policy files next to the repository profile instead of the stage directory, so `shamiko:denylist` and `hma:scope` silently did not run; it now takes `--stage` and defaults to the profile's directory.

## Remaining work (priority order)

| Priority | Work | Estimate | Blocker |
|---|---|---|---|
| P1 | Fix Vector's `FOREIGN KEY constraint failed` so its module cache publishes | 1–2 days | Needs the failing SQL statement (verbose log + stack); the module-only seed (cf2a45f) did not help |
| P1 | Root hiding under Zygisk-Next | 0.5–1 day | ZN logs `skip shamiko`; options are Magisk denylist enforcement ON (drop GMS from the list per PIF) or Zygisk Assistant |
| P2 | Step counter sensor | 0.5–1 day | Mock HAL exposes no step counter; owner accepted the gap |
| P2 | Real SELinux enforcement | Not achievable in a shared-kernel container | Detection surface is spoofed (`zelodroid_selinux`); real enforcement needs a kernel-level SELinux namespace |
| P2 | Real Play Integrity attestation | 0.5 day after keybox | Owner `keybox.xml`/`p256.key` |
| P3 | KeyCrawler authorised source entry | 0.25 day | Needs the owner to name a provisioning channel; `infra/keycrawler/` already validates and refreshes |
| P3 | Per-app hiding policy beyond GMS | 0.5 day | The default policy covers gms/vending/gsf; production app scopes are a profile decision |
| P3 | Boot reliability on CI runners | intermittent (environment) | binderfs mount + `chmod 0666` is the correct recipe and booted six runs; three later runs still aborted in `servicemanager`. Retry later rather than editing the recipe; never bind binder nodes over `/dev/*` (it stops the container) |

## Definition of done for Phase 6

Core (achieved): pinned module stack installed, GApps present, identity layers
apply, GPU renderer is Mali-G710, six native sensors present, SELinux reported as
enforcing, hiding policy applied, and the audit has zero hard failures on ARM64.

Not yet: apps cannot actually see a hidden Magisk app, and `su` is still visible —
so anti-detect parity with GeeLark is **not** reached.

Full (not yet): all 19 tasks plus 10.3b green, including the step counter, real
keybox attestation and an in-process proof of app hiding.