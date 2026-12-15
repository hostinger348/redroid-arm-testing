# Phase 6 module integration

`modules.lock.json` is the single source of truth for every third-party pin.
Nothing here regenerates a community module; each archive is downloaded at a
tagged release or commit and verified by SHA256.

## Pins

| Name | Version | Module id / package | Notes |
|---|---|---|---|
| Magisk | v31.1 (Redroid fork) | runtime | Official APK lacks `--auto-selinux` / `--setup-sbin` |
| LiteGapps | lite-build-20260709-3 | `litegapps` | arm64 asset per Android version; supplies GMS |
| Zygisk-Next | v1.5.3 | `zygisksu` | T-046 replacement for the issue-attachment URL |
| Vector (LSPosed fork) | v2.2 | `zygisk_vector` | Android 8.1–17, legacy + libxposed API 102 |
| Shamiko | v1.2.5 (414) | `zygisk_shamiko` | Root hiding |
| DeviceSpoofLab | v3.1 | `devicespooflab` | Use the release zip, not a source archive |
| TrickyStore | v1.4.1 | `tricky_store` | Source closed since 1.1.0 |
| PlayIntegrityFork | v19 | `playintegrityfix` | Config is `custom.pif.prop` |
| Hide My Applist | v3.8.3 | `icu.nullptr.hidemyapplist` | LSPosed APK, not Magisk |
| KeyCrawler | commit ea3c0b2 | tool | Pinned; never runs live crawling — see `infra/keycrawler/` |
| ZeloSensor | 0.1.0 | `com.zelodroid.zelosensor` | In-house Bipan replacement |
| Bipan | — | blocked | Upstream repository does not exist |

## Provenance policy

1. Every pin is a release tag or a commit hash, never `main`/`latest`.
2. Every archive is checked by SHA256 before it is pushed to a device.
3. The Magisk fork is the only non-official build. It is required because the
   Redroid boot recipe calls `--auto-selinux` and `--setup-sbin`, which the
   official `topjohnwu/Magisk` v31.1 binary does not implement. Its provenance
   and checksum are recorded in `modules.lock.json`; review the fork diff before
   a production release.
4. Keyboxes, `p256.key`, proxy credentials and service-account keys never enter
   the repository. `keybox.sh` writes an auditable `deferred` marker when the
   owner has not supplied one.

## Install order

```
LiteGapps -> Zygisk-Next -> Vector -> Shamiko -> DeviceSpoofLab
           -> TrickyStore -> PlayIntegrityFork -> HMA APK -> ZeloSensor
```

The order follows the Execution Playbook §3.5: property override first, then the
Zygisk framework, then the hook framework and hiding modules, then the keystore
path, then sensors/GPU.

## Commands

```bash
./fetch.sh --android 14
./install.sh --serial 127.0.0.1:5555 --android 14 \
  --profile /path/to/profile-data/zelodroid/identity
./verify.sh --serial 127.0.0.1:5555 --android 14 \
  --profile /path/to/profile.json --json-out evidence/phase6.json --allow-optional
```

`fetch.sh` writes to `cache/` (git-ignored). Do not commit archives.