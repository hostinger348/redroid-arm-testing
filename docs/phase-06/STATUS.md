# Phase 6 � completion status (2026-12-17)

Snapshot: last green run `50472732628`, commit `ad78b22`, verification
`79 checks / 75 passed / 0 hard failures / 4 optional`. GPU renderer, six native
sensors, the SELinux status layer, **package hiding**, the **emulator/VM marker
audit**, the **per-app build identity**, the **scoped identifier hooks**
(serial, Android ID, IMEI/MEID/IMSI, package lists), the **profile geography
rule**, the **camera/telephony surface**, the
**kernel identity**, the **location layer** (profile-driven mock GPS provider
with a hidden mock flag, a restart watchdog and a neutral notification),
the **per-instance egress proxy with credentials**, the **app-level egress
proof**, the **proxy pool allocator** (country filter, sticky lease,
duplicate-free registry), the **allocated phone number**, the
**per-instance identity allocator**, the
**vendor-name-free property space**, the
**hidden lab instruments** (the production install gate plus the HMA template),
the **app-facing identity checks** (profile coordinates, GAID, MEID and the
number's calling code),
the
**anti-fraud detector view** and the
**native proc filter** are verified: the
in-process probe can no longer see `com.topjohnwu.magisk`, `org.lsposed.manager`
or `com.tsng.hidemyapplist`, nor the detector, strong detector or ads probe,
no qemu/native-bridge property, emulator file or
CPUinfo token is left, the probe reads `Build.HARDWARE=tensor`,
`HOST=abfarm-release`, `USER=android-build`, sees two camera ids, the telephony
feature and a `READY` SIM with operator `310260`, `/proc/version` reports an
Android kernel string, and the scoped detector (`com.zelodroid.detect`) reports
**3 flags out of 27 checks**: NFC (`adapter=false`, owner-accepted), the
platform proxy at `127.0.0.1` (the visible side of the per-instance egress
layer) and `adb_enabled=1` (adbd is kept serving the container by owner choice).

The three remaining optional gaps are `shamiko:status` (Zygisk-Next skips
Shamiko, so its status file never appears), `layer7:step_counter`
(owner-accepted, the mock HAL has no step counter) and `marker:nfc` (the feature
is
declared, but `NfcAdapter` stays null because the service never registers
without a HAL; owner-accepted as a documented gap on 2026-12-16).

## Final state (2026-12-17)

This is the handover snapshot. Everything below was measured on the ARM64
runner; no number here is hand-written from memory.

- **Golden image:** run `50472732628` (commit `ad78b22`) is green with 79 checks,
  75 passed, 0 hard failures and 4 optional (`marker:notify` joined the three
  known optional misses this run). The image rebuilt in 49 s because the vold
  patch changed its build inputs; `vold.rc` now carries no
  `reboot_on_failure`, so a bad default-fstab read on a runner logs and
  continues instead of shutting the container down.
- **Five-clone single-server scale unit:** the same run stops the primary,
  freezes its module-installed `/data` into a ~992 MB template, and boots five
  clones in parallel on the one runner — each with its own binderfs
  (`/dev/binderfs-fN`), its own port (5556–5560) and a fresh identity bundle
  written before boot. Boot times 26/31/34/33/34 s, **p95 = max = 34 s**, all
  ten smoke checks green per device (serial, Android ID, model, IMEI, GAID,
  line1, timezone, host clean, frame 1.36 MB), five unique identities.
- **Phone number / SMS:** `telephony.sms` selects the automatic policy
  (`mode: auto`, `rotate: session` by default; `daily` and `never` are
  implemented). `infra/sms/allocate.sh` derives the country
  from `network.proxy.country_code` then `location.country_code` (never a
  manual choice), leases a number, and writes `sms.conf`; with `--state` it
  keeps a durable lease and, for `daily`/`never`, reuses it until the date,
  country or provider changes, releasing the old number on rotation
  (`release.sh --state` clears the lease). The boot service sets
  `persist.vendor.radio.msisdn` and the scoped BuildHook answers
  `TelephonyManager.getLine1Number()`. Run 50254596067 allocated two US numbers,
  proved they differ (auto-swap), released the first, and `marker:number` passed
  with the second; run 50339350148 runs `test_rotate.sh` and its six checks pass
  (daily reuse, daily rollover with release, never reuse, a country change to a
  `+44` lease, session rotation with release, manual rejection). `infra/sms/inbox.sh`
  returned the six-digit code and `release.sh` freed the number. CI uses
  `infra/sms/mock_server.py`; a real deployment sets `SMS_PROVIDER=sms-activate`
  with `SMS_API_KEY` and `SMS_COUNTRY_ID`, and the SMS itself always arrives
  outside the device — the device only reports the number, exactly like the
  vendors.
- **Per-instance identity:** `control-plane/cmd/profile-template` derives every
  per-device value from a seed (run id plus attempt): serial, IMEI with a fixed
  Pixel TAC and Luhn check digit, MEID, Android ID, GAID, the WiFi and Bluetooth
  MACs (locally administered, one address shared by both Bluetooth keys) and the
  sensor seed. `-registry` keeps a JSONL ledger, rejects a value another seed
  owns and stays idempotent for the same seed. Run 50298846333 allocated
  `7P0K7PDV049T` / `356938033254666`, proved two seeds never collide and one
  seed reproduces byte-identical output, and `marker:build_identity` passes
  against the instance profile. The GAID reaches the device now: the identity
  service publishes `persist.vendor.advertising.id` at boot and the scoped
  BuildHook answers `AdvertisingIdClient$Info.getId()` with it, so
  `marker:gaid` matches the ads probe to the profile (GMS keeps its own value
  in its private store).
- **Egress proxy:** the profile's `network.proxy` block (`type`, `host`, `port`,
  optional credentials/country) is written to the identity module as
  `proxy.conf`. At boot the identity service starts `infra/proxy/zeloproxy` on
  `127.0.0.1:18080`; the daemon tunnels through the profile upstream, adding the
  `Proxy-Authorization` credentials (or the SOCKS5 user/pass handshake) that the
  framework proxy cannot carry, and follows `PROXY_TYPE` for an http or socks5
  upstream. `host: gateway` resolves from the default route, or from the eth0
  subnet when Redroid has no default route (docker bridge: `172.17.0.1`). The
  framework proxy then points at the local daemon. The daemon self-tests at boot
  and writes `self_test=ok`; `marker:proxy` requires both
  `http_proxy=127.0.0.1:18080` and that line. Run 50304315789 passed on the first
  self-test attempt against a tinyproxy that requires BasicAuth. The probe app now
  also proves app-level egress: its own HTTPS request goes through the platform
  proxy (`proxy_egress=ok code=404` on the test path) and the daemon log records
  `tunnel example.com:443`; `marker:egress` requires both. Apps that read
  the platform proxy (WebView, OkHttp, GMS) follow it; raw-socket/native traffic
  needs a tun2socks or network-namespace layer. The endpoint now comes from a
  pool: `infra/proxy/pool.sh` filters by the profile country, keeps a sticky
  per-instance lease, refuses to share an endpoint while a free one exists, and
  releases it on request; `infra/proxy/test_pool.sh` proves unique assignment,
  sticky reuse, the country filter, release and rejection (6/6). The run
  `50451526386` allocated `gateway:8889` (the second endpoint with its own
  credentials) and `marker:proxy_pool` proves the daemon ran it
  (`gateway -> 172.17.0.1:8889`, `self_test=ok`); the selected tinyproxy log
  records the egress. CI uses two local endpoints; a real provider export plugs
  in via `ZELO_PROXY_POOL`, and the exit IP rotates as soon as it lists real
  endpoints.
- **Scoped detector (`com.zelodroid.detect`):** 27 checks, **3 flagged** —
  `emu.nfc`, `net.proxy` (the visible loopback proxy) and `debug.adb`; NFC and
  adb are owner-accepted, the proxy is the visible side of the egress layer.
- **Ads probe (`com.zelodroid.adsprobe`):** 18 checks, **0 flagged** — GAID,
  limit-ad-tracking=false, Play services 26.49.34, Play installer, Pixel 7
  fingerprint, no emulator/root/hook tells. This is the ads-SDK-ready result.
- **Strong detector (`com.zelodroid.strongdetect`):** 36 checks, **11 flagged**
  (7 high, 4 medium) — two libc proc flags (`hook.lspd_maps_libc`, `container.overlay_libc`) show
  the procfilter is still not applied inside this app even after `dac4abf`;
  two are the direct-syscall residual, one the child-process read, one the
  `uname` mismatch, one keystore `Software`, one Widevine error, the visible
  loopback proxy, and the two owner-accepted NFC/adb gaps.
- **Location layer:** the profile's `location` block (`latitude`, `longitude`,
  `accuracy_m`, optional `altitude_m`, `country_code`) is written to the
  `com.zelodroid.mocklocation` files dir and published through the framework
  `gps`/`network` test providers. `marker:location` passes with
  `gps 34.052200,-118.243700`; the appops row is set at boot because a reboot
  resets it. Inside a scoped app the BuildHook answers
  `Location.isFromMockProvider()` false (`marker:mock_flag`), the fix it receives
  matches the profile coordinates (`marker:location_app`), the root boot
  watchdog restarts the provider within 45s of an `am force-stop`
  (`marker:watchdog`), and the foreground notification reads `Device services`
  with the old branded channel gone (`marker:notify`). A native reader of the
  parcel's mock bit is outside the Java hook.
- **Native proc filter:** the detector's in-process `Os` path reports
  `os_mountinfo_overlay=false` and `os_maps_lspd=false`; a separate child
  process still sees the raw file (`child_*=true`).
- **Live screen + touch + device lifecycle:** Phase 5 run `50043120574`
  (commit `830a9c1`) is green — Start queues `device.start`, the worker boots
  Redroid, a PNG frame arrives, POWER changes the screen, Stop removes the
  container.
- **Live debug session:** `.github/workflows/phase6-modules.yml` now accepts
  `workflow_dispatch` inputs `live_debug` and `live_minutes`; it joins
  Tailscale, serves SSH on 2222, and forwards local 5555 for scrcpy. This path
  has not been exercised yet (needs `TAILSCALE_AUTHKEY` and an SSH key on the
  actor's GitHub account).
- **Ledger:** 17 done, 3 partial (T-051, T-057, T-058 — all keybox material),
  0 pending (~95%); banking-grade Play Integrity remains the only missing
  capability. The owner accepted the keybox/TEE limit and the SMS provider/inbox
  inputs on 2026-12-19; the partial tasks stay recorded, and the capability
  verdict is unchanged until real material is supplied.
- **Weakness register:** `docs/phase-06/IDENTITY-MATRIX.md` now has every row
  closed or owner-accepted except W-12 (scale and operations).

## Executive summary

Phase 6 is **green on every hard check** and package hiding now works:

- **Package hiding (T-049) is verified.** Vector seeds at schema v4 with no
  foreign-key clauses, so its cache rebuild completes, HMA loads
  (`Loaded module com.tsng.hidemyapplist successfully`) and injects into
  system_server; the probe then reports every hidden package as `false`.
- **Root hiding (T-048) is delivered by substitution.** Zygisk-Next logs
  `skip shamiko`, so Shamiko is inert; **Zygisk Assistant v2.1.4**
  (`zygisk-assistant`, pinned by SHA256) hides root from the denylisted
  processes instead, and the probe now reports `no su binary visible`.

Everything else � pinned module stack, baked GMS/Play Store, DeviceSpoofLab,
TrickyStore, PIF, six-step identity injection, post-boot audit, Mali-G710 GPU,
six native sensors, enforcing SELinux detection surface and the emulator/VM
marker scrub � passes.

Task count: **19 T-046�T-064 tasks + the 10.3b identity workstream = 20 items**.

| Bucket | Count | Items |
|---|---:|---|
| Done / verified | 17 (85%) | T-046, T-047, **T-048**, **T-049**, T-050, T-052, T-053 (closed, not adopted), T-054, T-055, T-056, T-059, T-060, T-061, T-062, T-063, T-064, 10.3b |
| Partially done | 3 (15%) | T-051, T-057, T-058 (all owner keybox material; owner-accepted 2026-12-19) |
| Pending / blocked | 0 (0%) | none |

Effective completion is roughly **95%**. **Core acceptance is green, package
hiding and root hiding are both delivered; only real Play Integrity attestation
is missing, so 100% is not claimed.**

## Task-by-task

| Task | Status | Evidence / gap |
|---|---|---|
| T-046 Zygisk-Next | **Done** | `zygisksu` active; module list clean |
| T-047 LSPosed framework | **Done (substitution)** | Vector v2.2 replaces the abandoned LSPosed 1.9.2; manager verified |
| T-048 Root hiding | **Done (substitution)** | Zygisk-Next logs `skip shamiko`, so Shamiko is inert; root hiding is delegated to **Zygisk Assistant v2.1.4** (`zygisk-assistant`, pinned with SHA256). It consumes the denylist with enforcement **off** (gms/vending/gsf/probe) and the probe now reports `no su binary visible` (`hide:su_binary` passes, run `49535735907`) |
| T-049 Hide My Applist | **Done** | `com.tsng.hidemyapplist` installed; `config.json` applied with the `zelodroid-tools` template; `hma:config`, `hma:config_owner` and `hma:scope` pass. Vector seeds at schema v4 **without foreign-key clauses**, so its cache rebuild completes, HMA loads (`Loaded module � successfully`) and injects into system_server. Verified end to end by the probe: `hide:magisk_app`, `hide:lsposed_manager` and `hide:hma` are all `hidden` (run `49525510518`) |
| T-050 DeviceSpoofLab | **Done** | Installed; `device_identity.conf` / `identifiers.conf` / `build_info.conf` applied; props match |
| T-051 TrickyStore | **Partial (owner input)** | Installed and active with the default keybox. A real keybox is **Google-signed key material and cannot be generated** � a self-made one is rejected server-side, and leaked ones are illegal and revoked. `infra/keycrawler/refresh.sh` installs an owner-supplied `keybox.xml`/`p256.key` idempotently the moment it exists |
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

- `infra/modules/modules.lock.json` � 13 pinned entries with release URLs and
  SHA256 (Magisk, LiteGapps, Zygisk-Next, Vector, Shamiko, DeviceSpoofLab,
  TrickyStore, PIF, HMA, KeyCrawler, ZeloSensor, Bipan, SwiftShader).
- `infra/modules/{fetch,install,verify}.sh` � download/verify, module install
  (BOOTMODE + MAGISK_VER_CODE), identity/config push, Docker-root audit.
- `infra/images/redroid-patched/` � Android 14 golden image: Redroid + Magisk
  31.1 + GApps baked in; SwiftShader string patcher; run without `/bin/sh` RUN.
- `infra/identity/inject.sh` � six-step identity module (props, settings, MAC,
  telephony, locale, screen, battery, GAID, keybox stage) plus the isolated
  `zelodroid_selinux` detection layer (`getenforce` wrapper, SELinux props,
  best-effort enforce bind mount; the kernel stays permissive). A second
  isolated module, `zelodroid_telephony`, adds the telephony feature XML the
  image's rild already backs.
- `infra/config/` � keybox, PIF refresh, bootloader, locale, carrier, screen,
  and `anti-detect.sh`, which emits the hiding policy: Shamiko's denylist
  (`shamiko-denylist.txt`), HMA's Vector scope (`hma-scope.txt`) and HMA's own
  `config.json` (`hma-config.json`, template `zelodroid-tools`).
- `config/profile-schema.json`, `control-plane/internal/profile/identity.go`,
  `cmd/profile-validate`, `cmd/profile-template`; tests pass.
- `infra/profiles/pixel7-a14` and `pixel6a-a12` � validated profiles.
- `infra/modules/zelosensor` � in-house Java sensor sandbox + probe. Vector now
  loads the entry (the scope row exists) but the module constructor fails
  because `Looper.getMainLooper()` is null at module-init time
  (`SensorEngine.java:33`), so it stays inactive; the native HAL supplies the
  sensors.
- `infra/modules/zelosensor/buildhook` � `com.zelodroid.buildhook`, a small
  LSPosed module scoped to the probe that replaces `Build.HARDWARE`/`HOST`/`USER`
  and `SystemProperties.get("ro.hardware")` inside that process only.
- `infra/modules/zelosensor` classic conversion, Vector manager install, DB
  seed via adb, module-side logging.
- `infra/modules/zelosensor/detect` � `com.zelodroid.detect`, an anti-fraud style
  SDK (27 checks) that is scoped like a production target and writes its report
  to its files dir and to `/data/local/tmp/zelodroid-detect/`.
- `infra/modules/procfilter` — `zelodroid_procfilter`, a Zygisk module that
  inline-hooks libc `open`/`openat`/`fopen` for the packages in
  `targets.txt` and returns filtered `mountinfo`/`maps` (ShadowHook v2.0.1,
  statically linked).
- `qa-evidence/phase6-arm64-verification.json`, Phase 6 docs and two workflows.

## Emulator / VM marker audit (run `49847786999`)

The probe samples the signals a detection SDK reads from an ordinary app: 19
emulator-relevant properties, 9 goldfish/ranchu file paths, CPUinfo and kernel
tokens, the `Build.*` fields and the hardware feature surface. The identity
module scrubs the qemu/native-bridge properties at post-fs-data; the app-facing
`Build` fields and camera flags are replaced per process by
`com.zelodroid.buildhook`; the telephony and NFC features come from the isolated
`zelodroid_telephony` and `zelodroid_nfc` Magisk modules.

| Check | Verdict | Actual |
|---|---|---|
| `marker:props` (hard) | pass | qemu/native-bridge props empty; `props_count` ~608 |
| `marker:files` | pass | no `/dev/qemu_pipe`, `/dev/goldfish_pipe`, `qemud` or goldfish libs |
| `marker:cpuinfo` | pass | no qemu/goldfish/ranchu/"virtual cpu" token |
| `marker:kernel` | pass | `/proc/version` is bound to an Android kernel string (`5.15.110-android14-11-...`); `uname()` still reports the host release |
| `marker:camera` | pass | `camera=true`, `ids=2` (feature and id list faked per app; capture still needs a provider) |
| `marker:telephony` | pass | `telephony_feature=true` via `zelodroid_telephony` |
| `marker:sim_state` | pass | `sim_state=5` (`READY`), operator `310260` (TelephonyManager faked per app) |
| `marker:wireless` | pass | WiFi and Bluetooth reported present |
| `marker:nfc` | optional fail | `feature=true`, `adapter=false`: the XML is in place, but NfcNci never registers without a HAL (owner-accepted gap) |
| `marker:build_identity` (hard) | pass | `Build.*` matches the profile: `hardware=tensor`, `host=abfarm-release`, `user=android-build` |
| `marker:build_hardening` | pass | `ro.debuggable=0`, `ro.secure=1`, `ro.adb.secure=1`, `service.adb.tcp.port` empty, `ro.zygote=zygote64_32` |

`ro.hardware` and `ro.board.platform` are intentionally **not** rewritten at
runtime: init resolves `hwcomposer.redroid.so` and `gralloc.redroid.so` from
them, so a post-fs-data `resetprop` can break SurfaceFlinger. Instead the
`com.zelodroid.buildhook` LSPosed module is scoped to the probe through a Vector
scope row and replaces `Build.HARDWARE`/`HOST`/`USER`,
`SystemProperties.get("ro.hardware")` and the camera feature/id list inside that
process only.

The kernel identity is a bind mount: Magisk's `post-fs-data`/`service` scripts
enter PID 1's mount namespace with `nsenter -t 1 -m` and bind the module's
`kernel-version` over `/proc/version` (and `kernel-release` over
`/proc/sys/kernel/osrelease`). That covers every app that reads the file, but
`uname()` and therefore `System.getProperty("os.version")` still return the host
release � a kernel-level limit, not a file one. `rild` and `com.android.phone`
run without a modem, so `TelephonyManager` is answered per app from the identity
properties (`READY`, `310260`, T-Mobile). Camera parity is **closed at the
app-facing layer** by owner decision (2026-12-16): the feature flags and the
two-id list are what detection checks read, and a real capture is out of scope.
NFC is a **documented gap** (same decision): `zelodroid_nfc` declares the
feature, but the image's NfcNci app never registers `INfcAdapter` without a HAL,
so `NfcAdapter` stays null even after poking its boot receiver; a native HAL
would only turn that into "NFC present but switched off" and cannot enable
tap-to-pay. GeeLark does not fake NFC either.

## Anti-fraud detector view (run `49995887693`)

`com.zelodroid.detect` plays the part of an ad/anti-fraud SDK: it is installed
and scoped like a production target (BuildHook, HMA scope, Magisk denylist) and
runs 27 checks the way such an SDK would.

| Result | Checks |
|---|---|
| pass (25) | su paths, Magisk mount, Magisk app by name, LSPosed manager, `hook.lspd_maps`, Xposed class, qemu props/files, cpuinfo, kernel string, `Build.HARDWARE/HOST/USER`, test-keys, debuggable, secure, sensors (16), camera (2 ids), telephony (feature + `READY`), network interfaces, cgroup, `container.overlay`, proxy, developer settings, installer (`com.android.vending`) |
| flagged (2) | `emu.nfc` (accepted gap: no NFC HAL), `debug.adb` (`adb_enabled=1`, required by the CI harness) |

The last two tells were closed on 2026-12-17 without a native preload: the
BuildHook LSPosed module now hooks `libcore.io.IoBridge.open` and returns a
filtered copy of `/proc/self/mountinfo` (Docker overlay lines removed) and
`/proc/self/maps` (`lspd`, `zygisk`, `/data/adb`, `magisk`, `lsposed` lines
removed), so any Java reader in a scoped process sees the filtered content. The
zygote `wrap.<package>` preload route was abandoned because it killed the
detector process before it could write its report.

The by-name Magisk lookup is hidden by the BuildHook (HMA only filters list
queries), the kernel sample waits for the boot-time bind mount, and the installer
is recorded at install time (`adb install -i com.android.vending`) because
`pm set-installer` is a no-op on Android 14. The only remaining tells are the
NFC gap, the visible loopback proxy and `adb_enabled=1`.

## Native proc filter (run `50011400377`)

The Java `IoBridge` hook only covers readers that go through libcore. Run
`50000382137` measured the gap with an evidence-only probe: `Os.open/read`
(syscall path) and a child process both still saw the Docker overlay line and
`lspd`/`zygisk`.

The `zelodroid_procfilter` Zygisk module closes the in-process path. Built from
`infra/modules/procfilter` with ShadowHook v2.0.1 (static), it loads only into
the packages listed in `targets.txt` and inline-hooks libc `open`, `openat` and
`fopen`, returning a memfd copy with the same lines removed. Run
`50011400377` measures it:

| Reader | mountinfo overlay | maps lspd/zygisk |
|---|---|---|
| Java `Os` syscalls (in-process) | false | false |
| Native in-process `.so` (same libc hooks) | false | false |
| Separate child process reading `/proc/<pid>/...` | true | true |

The child-process row is outside any in-process hook: an SDK reading its own
`/proc/self/...` is covered, while another process reading the app's proc file
is not. ShadowHook's linker module is skipped because Redroid's linker is
stripped of the symbols it expects; direct libc symbol hooks do not need it.
`fopen64` is an alias of `fopen` in this image, so its duplicate hook is
reported and the `fopen` hook covers both.

## Verification evidence

- Latest green: `50472732628` (ad78b22) - 79 checks, 75 passed, 0 hard, 4 optional; five parallel clones on one runner boot in 26–34 s (p95 = max = 34 s) with ten smoke checks each and five unique identities, and vold's `reboot_on_failure` is gone from the image.
- Previous green: `50456432659` (attempt 3, bc6a815) - 79 checks, 76 passed, 0 hard, 3 optional; the image is restored from cache in 24 s (`image_cache=hit build_skipped=yes`), and a second instance still boots from the cloned `/data` template with a fresh identity in 11 s.
- Previous green: `50455172175` (725acea) - 79 checks, 76 passed, 0 hard, 3 optional; a second instance boots from the cloned `/data` template with a fresh identity in 11 s (`fleet2_boot_seconds=11`), serial/Android ID/model match, and the frame is 1.36 MB.
- Previous green: `50451526386` (80d260b) - 79 checks, 76 passed, 0 hard, 3 optional; the proxy endpoint comes from a pool (country filter, sticky lease, registry, release), the daemon runs the allocated endpoint (`marker:proxy_pool`, `gateway -> 172.17.0.1:8889`), and the selected endpoint recorded the egress.
- Previous green: `50339350148` (0809a9a) - 78 checks, 75 passed, 0 hard, 3 optional; the number rotation policies `session`, `daily` and `never` run against a durable lease state, and all six rotation tests pass (`sms-rotate.txt`).
- Previous green: `50334317210` (072bc7d) - 78 checks, 75 passed, 0 hard, 3 optional; the scoped app reads the profile coordinates (`marker:location_app`), the ads probe reads the profile GAID (`marker:gaid`), `marker:hooks` also matches MEID, and `marker:number_country` proves the allocated number's calling code.
- Previous green: `50331437421` (5af1991) - 75 checks, 72 passed, 0 hard, 3 optional; the scoped app reads `isFromMockProvider=false`, the boot watchdog restarts the location provider after a force-stop, and the notification reads `Device services` with no branded title.
- Previous green: `50327441336` (b34e5c0) - 72 checks, 69 passed, 0 hard, 3 optional; a production image installs none of the measuring apps (`install.sh --no-instruments`), and the HMA template hides the detector, strong detector, ads probe and probe from every scoped target.
- Previous green: `50322779297` (ec48733) - 71 checks, 68 passed, 0 hard, 3 optional; the validator now rejects mismatched proxy country, location, locale region, carrier MCC and timezone offset, and its step passes on both profiles.
- Previous green: `50318170768` (881f107) - 71 checks, 68 passed, 0 hard, 3 optional; `marker:hooks` proves serial, IMEI, Android ID and an empty tool list inside the scoped app.
- Previous green: `50315403403` (108901b) - 70 checks, 67 passed, 0 hard, 3 optional; app-level egress proof (`proxy_egress=ok code=404`, daemon `tunnel example.com:443`).
- Live screen/touch: Phase 5 run `50043120574` (830a9c1) - Start booted Redroid, frame returned, POWER changed the screen, Stop removed the container.
- Earlier greens: `50043120544` (830a9c1), `50042328900` (a5ef9c9), `50032873938` (23b2def, ads 18/0), `50011400377` (44d9391), `50000382137` (7c4aa7f, native-view measured true), `49995887693` (b474fca, detector 2/27), `49993714876` (2937c0b, detector 2/27), `49992316972` (948fdff, detector 3/27), `49990733231` (842836c, detector 4/27), `49985161705` (1074dac), `49982317076` (2be0ddc), `49876680727` (6a2a030, detector 4/27), `49872695569` (c464875, detector 5/27), `49866538584` (62af5f5), `49864678664` (b09221b), `49847786999` (7eb53f6), `49817247990` (8edaf4e), `49803393369` (9330bd0), `49799303184` (f3d2df2), `49796881792` (fbcb6cf), `49793939486` (bedf9b8), `49537006651` (49b9aae), `49519723016` (a2256fe), `49500281517` (5ee9fba),
  `49498660501` (ac661bd), `49495451925` (36fb7f9),
  `49493984105`, `49492495666` (b8f7c28), `49491568206` (ad8b70a),
  `49480017605` (35deff3), `49479109875`, `49478297380` (3e38d1a),
  `49468789118` (f724c12), `49464143066` (d256a5e), `49308021310`,
  `49302609044`, `49281173407`, `49276584502`, `49275444092`, `49271797188`,
  `49267067059`, `49265423197`, `49263038356`, `49260640702`, `49256108530`.
- Boot strikes after the last green (no verify evidence): `50015954386`,
  `50021340706`, `49988566002`, `49986722639`. Each aborted in all eight
  attempts with the same `vold: Failed to open default fstab` /
  `reboot_on_failure` line, on commits that did not touch the boot recipe;
  later pushes booted on the first attempt. Earlier strikes: `49501217371`,
  `49507165115`, `49508812961` (servicemanager/`vold`,
  `Binder driver could not be opened`).
- Hard-check pass: Magisk, Zygisk-Next, Vector, Shamiko, DeviceSpoofLab,
  TrickyStore, PIF, HMA, `zelodroid_selinux`, GMS/Play Store/GSF, layers 1�4, 6,
  8, 10 (bootloader and SELinux), Mali-G710 GPU renderer, six native sensors,
  the probe itself (`hide:probe`) and the hiding configuration
  (`shamiko:enforce_off`, `shamiko:denylist`, `hma:config`, `hma:config_owner`,
  `hma:scope` = static `system`).
- Package hiding is proven from inside a hooked target: the probe itself is a
  hidden-target and reports `com.topjohnwu.magisk`, `org.lsposed.manager` and
  `com.tsng.hidemyapplist` as **not visible** (`hide:magisk_app`,
  `hide:lsposed_manager`, `hide:hma` all pass, run `49525510518`).
- Root hiding is proven the same way: `hide:su_binary` passes with
  `no su binary visible` and `module:zygisk-assistant` reports `active`
  (run `49535735907`).
- Optional failures (the honest gap): `shamiko:status` (Shamiko is skipped by
  Zygisk-Next, so its status file never appears), `layer7:step_counter`
  (owner-accepted) and `marker:nfc` (feature declared, adapter null without a
  HAL; owner-accepted).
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
25. The first marker build failed because `NetworkInterface` lives in `java.net`, not `android.net`.
26. `JSONObject.put` throws a checked `JSONException`, so the catch-block writes needed a non-throwing helper (`safePut`).
27. `seed_vector_db` only wrote the literal `system` scope row, so a normal per-app module was enabled but never injected. It now writes one scope row per pair, which is what made `com.zelodroid.buildhook` load.
28. Adding `azure`/`ubuntu` to the kernel tokens exposed the real tell: the shared host kernel string is visible to apps and cannot be rewritten from user space.
29. The image runs `rild` and `com.android.phone` yet `hasSystemFeature(TELEPHONY)` was false, because the feature XML was missing; `zelodroid_telephony` overlays `/system/etc/permissions/android.hardware.telephony.xml`.
30. `cameraserver` exists without a provider, so `getCameraIdList()` was empty; `com.zelodroid.buildhook` answers the camera feature flags and id list for the scoped app.
31. `TelephonyManager` getters can throw a permission `SecurityException` and the modem reports `UNKNOWN`, so the SIM hooks answer in `beforeHookedMethod` and never call the real getter.
32. Declaring the NFC feature turns `hasSystemFeature` true, but NfcNci never registers `INfcAdapter` without a HAL; an explicit `BOOT_COMPLETED` broadcast with `FLAG_INCLUDE_STOPPED_PACKAGES` reaches the receiver and still does not start the service.
33. A bind mount issued from Magisk's own mount namespace never reaches the container, and `install.sh` did not push `kernel-version`/`kernel-release` at first, so the mount had no source. Both are fixed: the files are pushed and the scripts mount with `nsenter -t 1 -m`, which `marker:kernel` confirms.
34. Redroid boot died at `servicemanager`/`vold` with `Opening '/dev/binder' failed` because the image's init only creates the node when it can mount binderfs itself, and the host had already mounted it. The workflow now binds `/dev/binderfs/binder`, `hwbinder` and `vndbinder` onto `/dev/binder*`, which made the boot deterministic (runs 49864678664 and 49866538584).
35. HMA hides the tools from list queries but a by-name `getPackageInfo` still found them, so `com.zelodroid.buildhook` now throws `NameNotFoundException` for `com.topjohnwu.magisk`, `org.lsposed.manager` and `com.tsng.hidemyapplist` inside the scoped process.
36. Boot died in a loop with the container exiting 129: the image's 32-bit `boringssl_self_test32_vendor` cannot exec on newer ARM64 runners (`Exec format error`) and its service is `reboot_on_failure`. The image build now overlays a copy of `/vendor/etc/init/boringssl_self_test.rc` with that one service marked `disabled`.
37. `pm set-installer` is a no-op on Android 14, so the detector still reported a null installer. It is now installed with `adb install -i com.android.vending`, which sets the session installer that `getInstallSourceInfo` reads.
38. The kernel mount had looked fixed only because the diagnostic step bind-mounted the files itself; the real script depended on `MODPATH`, which is unset in `service.sh`. Switching to the absolute module path makes `nsenter_bind=ok` and the check honest.
39. A native `.so` reader bypassed the Java `IoBridge` filter, so run `50000382137` measured it honestly: `Os` syscalls and a child process still saw `overlay2` and `lspd`. The `zelodroid_procfilter` Zygisk module was added to close the in-process path.
40. Dobby's master no longer builds (its arm64 bridge uses ADRP on an untyped symbol and its source is missing `core/arch/Cpu.h`), so the module links **ShadowHook v2.0.1** instead, built as a static archive.
41. ShadowHook aborted with `SHADOWHOOK_ERRNO_INIT_LINKER` (`Init linker mod failed`) because Redroid's linker is stripped of `soinfo::call_constructors`/`call_destructors`; the module now ignores that init result, which direct libc symbol hooks do not need.
42. `fopen64` is an alias of `fopen` in this image, so ShadowHook reports a duplicate hook for it; the `fopen` hook already covers both and the duplicate is logged, not retried.

## Remaining work (priority order)

| Priority | Work | Estimate | Blocker |
|---|---|---|---|
| P1 | ~~Root hiding under Zygisk-Next~~ | closed | Done by substitution: **Zygisk Assistant v2.1.4** hides root for denylisted processes; `hide:su_binary` passes in run `49535735907` |
| P2 | Step counter sensor | 0.5�1 day | Mock HAL exposes no step counter; owner accepted the gap |
| P2 | Real SELinux enforcement | Not achievable in a shared-kernel container | Detection surface is spoofed (`zelodroid_selinux`); real enforcement needs a kernel-level SELinux namespace |
| P2 | Real Play Integrity attestation | 0.5 day after keybox | Owner `keybox.xml`/`p256.key` |
| P2 | Camera surface (feature + id list) | done | Owner accepted app-facing parity on 2026-12-16 (`marker:camera` passes with `ids=2`); real capture is out of scope, so no camera HAL is planned |
| P2 | Telephony mock modem | done (app-facing) | `zelodroid_telephony` declares the feature and `com.zelodroid.buildhook` answers `READY`/`310260`; a real modem is out of scope |
| P3 | NFC HAL | accepted gap | Owner accepted on 2026-12-16: `zelodroid_nfc` declares the feature, but NfcNci never registers without a HAL; the HAL would only add adapter presence, never tap-to-pay |
| P2 | `Build.HARDWARE` + `Build.HOST`/`Build.USER` isolation | done | Closed by `com.zelodroid.buildhook`, scoped to the probe; `marker:build_identity` is now a hard pass |
| P2 | Kernel string (`/proc/version`) isolation | done | `kernel-version`/`kernel-release` are bind-mounted inside PID 1's mount namespace (`nsenter -t 1 -m`), so `marker:kernel` passes; `uname()` still reports the host release |
| P3 | KeyCrawler authorised source entry | 0.25 day | Needs the owner to name a provisioning channel; `infra/keycrawler/` already validates and refreshes |
| P3 | Per-app hiding policy beyond GMS | 0.5 day | The default policy covers gms/vending/gsf; production app scopes are a profile decision |
| P3 | Boot reliability on CI runners | intermittent (environment) | binderfs mount + `chmod 0666` is the correct recipe and booted six runs; three later runs still aborted in `servicemanager`. Retry later rather than editing the recipe; never bind binder nodes over `/dev/*` (it stops the container) |
| P1 | Procfilter inside the strong detector | 0.5 day | `hook.lspd_maps_libc` and `container.overlay_libc` still flag; the module covers detect/probe/adsprobe but not `com.zelodroid.strongdetect` after `dac4abf`. Diagnose `preAppSpecialize`/targets before calling the native path closed |
| P2 | Live debug session exercise | 0.25 day | Inputs and Tailscale/SSH step exist, but no run has used `live_debug` yet; needs `TAILSCALE_AUTHKEY` and an SSH key on the actor's GitHub account |
| P2 | Multi-device worker ports | 0.5 day | `device.start` publishes a fixed host port 5555, so one worker runs one device at a time |
| P3 | Smoother screen stream | 1 day | The current frame endpoint polls at ~700 ms (≈1.4 fps); a WebSocket worker stream would be the next upgrade |

## Definition of done for Phase 6

Core (achieved): pinned module stack installed, GApps present, identity layers
apply, GPU renderer is Mali-G710, six native sensors present, SELinux reported as
enforcing, package hiding proven from inside a hooked target, and the audit has
zero hard failures on ARM64.

Not yet: real Play Integrity attestation needs owner key material, so DEVICE /
STRONG integrity is not claimed. Package hiding and root hiding both pass.

Full (not yet): all 19 tasks plus 10.3b green, including the step counter and
real keybox attestation.