# Phase 6 — Module integration

Phase 6 turns the Phase 5 Redroid runtime into a profile that looks like a real
retail phone. It is the public-repository integration phase from
`ZeloDroid_Coding_Guide.md` (tasks T-046…T-064), not the Windows dashboard phase
in the Windows-First product plan (that dashboard shipped in Phase 4).

## Scope

| Task | Deliverable | Where |
|---|---|---|
| T-046 | Zygisk-Next | `infra/modules/modules.lock.json`, `install.sh` |
| T-047 | LSPosed-compatible hook framework | Vector v2.2 (maintained LSPosed fork) |
| T-048 | Shamiko | `install.sh` |
| T-049 | Hide My Applist | `install.sh` (LSPosed APK, not a Magisk module) |
| T-050 | DeviceSpoofLab-Magisk | `install.sh` + generated configs |
| T-051 | TrickyStore | `install.sh` + `infra/config/keybox.sh` |
| T-052 | PlayIntegrityFork | `install.sh` + `infra/config/pif-refresh.sh` |
| T-053 | Bipan sensor sandbox | **Closed (not adopted)** 2026-12-15: Bipan blocks sensor mapping for targeted apps, which fights the baked mock HAL; six native sensors already pass |
| T-054 | KeyCrawler | Pinned tool; never runs live crawling. `infra/keycrawler/` ships the authorised source list, a fail-closed validator and an idempotent keybox refresh |
| T-055 | SwiftShader renderer patch | `infra/images/redroid-patched/patch-gpu.sh` |
| T-056 | Build props override | `infra/identity/inject.sh` |
| T-057 | Keybox placement | `infra/config/keybox.sh` |
| T-058 | pif.prop refresh | `infra/config/pif-refresh.sh` |
| T-059 | Bootloader status | `infra/config/bootloader.sh` |
| T-060 | Profile schema + validator | `config/profile-schema.json`, `control-plane/cmd/profile-validate` |
| T-061 | Locale/timezone | `infra/config/locale.sh` |
| T-062 | SIM/carrier | `infra/config/carrier.sh` |
| T-063 | Screen/DPI | `infra/config/screen.sh` |
| T-064 | Sensor calibration | `infra/profiles/*`, `infra/modules/zelosensor` |
| 10.3b | Six-step identity injection + audit | `infra/identity/inject.sh`, `infra/modules/verify.sh` |

## Corrections to the planning documents

These were verified against the live repositories on 2026-12-14:

1. **T-046's URL is not a repository.** `remote-android/redroid-doc/issues/514`
   is a file attachment. The pipeline pins `LSPosed/ZygiskNext` v1.5.3 instead.
2. **LSPosed v1.9.2 is from 2023 and is the last upstream release.** Android 14
   support and the modern libxposed API need the maintained fork
   `JingMatrix/Vector` v2.2 (Android 8.1–17, legacy Xposed API plus libxposed
   API 102). The lock file records this substitution.
3. **Hide My Applist is an LSPosed APK, not a Magisk module.** It has
   `META-INF/xposed/module.prop`; `install.sh` uses `pm install`, not
   `magisk --install-module`.
4. **PlayIntegrityFork reads `custom.pif.prop`, not `pif.prop`.** The generated
   file uses the current upstream format.
5. **`OmarMesqq/Bipan` exists but is a sensor-blinding sandbox, not an injector.**
   It is GPL-3.0, ships `bipan-6.10.0-5.zip` + `Bipan-Manager-1.1.1.apk`, installs
   as the Magisk module `bipan` and **blocks** sensor mapping for the packages
   listed in `/data/adb/modules/bipan/targets/`. That is the opposite of what
   Phase 6 needs, so T-053 is closed as "not adopted": sensors come from the
   baked Redroid 11 mock HAL (`android.hardware.sensors@2.1-service.mock`) and
   `zelosensor` stays an optional in-house layer.
6. **Redroid has no Magisk.** `adb root` is not Magisk. The golden image adds the
   Redroid-patched Magisk 31.1 build (the official APK lacks `--auto-selinux`
   and `--setup-sbin`, which the container boot recipe requires).

## Golden image

`infra/images/redroid-patched/build.sh` produces:

```
redroid/<version> + Magisk 31.1 + /system/etc/init/bootanim.rc hooks
```

The image must run with `--privileged` (Magisk mounts and SELinux policy
changes). The per-profile network isolation from Phase 5 remains the outer
boundary: veth + iptables + gateway, not the container runtime.

## Identity injection

`infra/identity/inject.sh` writes a `zelodroid_identity` Magisk module into the
profile's `/data` volume before the next boot. Its `post-fs-data.sh` applies
Layer 1, 3, 5, 10 and 11 properties through `resetprop` before zygote starts;
`service.sh` applies Layer 2, 4, 6 and 8 after `sys.boot_completed`. Layer 7 is
provided by `zelosensor`. Layer 9 (GAID) is written to the GMS shared-prefs file
when GMS is present.

Two boot cycles are intentional: the first boot installs the module stack, the
second boot applies the identity and is audited. A mismatch fails the session at
the orchestrator boundary (`verify.sh` exits non-zero), which is the Phase 6
acceptance gate.

## Native proc filter

`infra/modules/procfilter` builds `zelodroid_procfilter`, a Zygisk module loaded
by Zygisk-Next. It reads `/data/adb/modules/zelodroid_procfilter/targets.txt`
and, only in those processes, inline-hooks libc `open`, `openat` and `fopen` so
`/proc/self/mountinfo` and `/proc/self/maps` return the same filtered view the
Java `IoBridge` hook gives (Docker lines and `lspd`/`zygisk`/`magisk` paths
removed). ShadowHook v2.0.1 is fetched at build time, built as a static archive
and linked in; its linker module is skipped because Redroid's linker is stripped
of the symbols it looks up. Build with:

```bash
ANDROID_NDK_ROOT=<ndk> infra/modules/procfilter/build.sh
```

The evidence probe writes `native-view.txt`; in run `50011400377` the in-process
`Os` path reports `false` for both files while a separate child process reading
`/proc/<pid>/...` still sees the real content (outside any in-process hook).

## Live debug session

The Phase 6 workflow also accepts manual inputs:

- `live_debug` (boolean) — after the run's verification, keep the golden device online
- `live_minutes` (1–20) — how long to keep the session open

It joins Tailscale, starts a restricted sshd on the runner (port 2223, only
`127.0.0.1:5555` forwarding allowed), publishes it on Tailscale TCP 2222, and
sleeps for the requested minutes. From a machine on the same tailnet:

```bash
ssh -N -L 5555:127.0.0.1:5555 -p 2222 <runner-user>@<tailscale-ip>
scrcpy -s 127.0.0.1:5555
```

Requires the `TAILSCALE_AUTHKEY` repository secret and an SSH public key on the
actor's GitHub account. The path is wired but has not been exercised yet.

## Detectors

Three scoped test apps measure the image from inside a target:

- `com.zelodroid.detect` — 27 checks, 3 flags (`emu.nfc`, `net.proxy`, `debug.adb`; NFC and adb owner-accepted, the loopback proxy is the visible side of the egress layer)
- `com.zelodroid.adsprobe` — 18 checks, **0 flags** (GAID, limit tracking, Play services, installer, fingerprint, WebView UA)
- `com.zelodroid.strongdetect` — 36 checks, 11 flags (7 high, 4 medium: 2 libc procfilter scope, 2 direct syscall, 1 child process, 1 uname, 1 keystore `Software`, 1 Widevine, 1 loopback proxy, 2 accepted)

Run `50456432659` (attempt 3) is the current baseline. The strong detector's two libc flags
mean the procfilter is still not applied inside that app; this is recorded as an
open item, not as a passing result.

## Verification status (2026-12-14)

Local, this machine:

- `go test ./internal/profile/...` — pass.
- `profile-validate` accepts both checked-in profiles — pass.
- `profile-template -seed demo` output validates — pass.
- `inject.sh` generates the identity module and configs — pass.
- Shell syntax checks for every new script — pass.

ARM64 hardware run:

- Workflow: `.github/workflows/phase6-modules.yml` (Redroid 14, Magisk image,
  module install, identity injection, audit, probe).
- Workflow: `.github/workflows/phase6-sensors.yml` (ZeloSensor build).
- **Not yet executed.** The commit is staged in the verification repository but
  the push to `main` needs manual approval. Do not record this phase as
  hardware-verified until the workflow evidence is attached.

## Known deferrals

| Item | Reason | Owner action |
|---|---|---|
| Real Play Integrity attestation | Needs `keybox.xml` / `p256.key`; must never enter the repository | Supply through the secret store, then rerun with `--keybox`/`--p256` |
| ~~Bipan sensor sandbox~~ | Closed 2026-12-15: Bipan blinds sensors instead of injecting them, and the native mock HAL already supplies six sensors | None; revisit only if a sensor-blinding mode is ever wanted |
| SwiftShader binary patch | String layout differs per image; script is best-effort | Run `patch-gpu.sh --dry-run` on the built image, then verify `dumpsys SurfaceFlinger` |
| LSPosed scope for production apps | `staticScope=true` covers the probe; real target apps need their package names in `scope.list` or the manager UI | Add target packages to the profile policy |
| KeyCrawler live crawling | Legal/provenance risk; keyboxes must come from an authorised channel | Never enable live crawling in CI |

## Commands

```bash
# 1. Build the golden image
infra/images/redroid-patched/build.sh --android 14 --tag zelodroid/redroid:14-p6

# 2. Boot it (privileged is required for Magisk)
docker run -d --privileged --name rd-p6 -p 127.0.0.1:5555:5555 \
  -v "$PWD/phase6-data":/data zelodroid/redroid:14-p6 \
  androidboot.use_memfd=true androidboot.redroid_gpu_mode=guest \
  androidboot.redroid_width=1080 androidboot.redroid_height=2400 \
  androidboot.redroid_dpi=420

# 3. Inject the profile identity and install the stack
infra/identity/inject.sh --profile infra/profiles/pixel7-a14/profile.json \
  --data "$PWD/phase6-data" --validator ./profile-validate \
  --schema config/profile-schema.json
infra/modules/fetch.sh --android 14
infra/modules/install.sh --serial 127.0.0.1:5555 --android 14 \
  --profile "$PWD/phase6-data/zelodroid/identity"

# 4. Audit
infra/modules/verify.sh --serial 127.0.0.1:5555 --android 14 \
  --profile infra/profiles/pixel7-a14/profile.json \
  --json-out evidence/phase6-verify.json --allow-optional
```

## Reference documents

- `docs/phase-06/STATUS.md` — verified state, tracked gaps and evidence pointers.
- `docs/phase-06/IDENTITY-MATRIX.md` — every device identity value with its benefit,
  its loss, how the ad layer reads it, how the banking layer reads it, and what our
  own built system does and where it is weak. Update it in the same commit as any
  identity change; the maintenance rules are at the end of that file.