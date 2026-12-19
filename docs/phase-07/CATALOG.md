# Phase 7 app catalog — sourcing, verification and install

Status: 2026-12-19. The catalog *software* is complete and CI-proven; the 57
publisher APK *binaries* are deployment assets supplied by the operator (see
"Owner-supplied binaries" below).

## What is built

- `control-plane/internal/httpapi/catalog_manifest.json` pins the 57 operator
  titles in five categories (display metadata only, no binaries in the repo).
- `infra/catalog/provenance.json` records, per app, the researched official
  package name, a pinned stable version, the publisher signing-certificate
  SHA-256 and candidate download sources. 48 of 57 signers were verified from
  APKMirror certificate blocks cross-checked against publisher
  `.well-known/assetlinks.json` or a second mirror; the remainder are listed
  with `signature_sha256: null` and must be confirmed before pinning.
- `infra/catalog/fetch.sh provenance.json <asset-dir> <manifest-out> <report-out>`
  downloads each candidate, cryptographically verifies the publisher signature
  with `apksigner`, reads package/version with `aapt`, and emits the deployment
  manifest (`ZELODROID_CATALOG_MANIFEST`) plus a per-app provenance report.
  Split-only apps are kept as a zip of base+config APKs and installed with
  `adb install-multiple`; single APKs use `adb install`.
- The control plane re-verifies the pinned file SHA-256 and the publisher signer
  before queuing an install; the worker re-verifies the downloaded bytes against
  the command's SHA-256 before installing.

## Verification

- `TestCatalogInstallE2E` (lab, ARM64) pins a signed laboratory fixture in the
  deployment catalog, verifies its metadata and publisher-signer field, and
  proves the catalog installation path on a running Redroid profile. Run
  `50513615608` confirmed the install in 1.918 seconds after device readiness.
  Actual publisher APKs are supplied by the operator under the accepted scope.
- `TestAppsE2E` proves custom APK upload, metadata extraction, install,
  uninstall and per-profile app state on a real device.
- `TestBundleInstallUsesInstallMultiple` (worker unit) proves split-bundle
  install and tamper rejection.

## Owner-supplied binaries (accepted limit)

Mirror sites (APKMirror/APKPure/Uptodown) enforce bot protection, so automated
bulk download of all 57 publisher APKs from CI is not reliable; the
`catalog-source` CI job therefore reports per-app sourcing status rather than
guaranteeing 57/57. The catalog install mechanics use a signed laboratory
fixture; the full 57-binary set is an operator deployment asset,
exactly like the Phase 6 keybox material. An operator runs `fetch.sh` from a
network the mirrors accept (or supplies approved APKs), verifies signatures, and
points `ZELODROID_CATALOG_MANIFEST` at the resulting manifest. Until then the
affected catalog entries report `available: false` and install fails closed.

Accepted by owner on 2026-12-19: catalog binaries are operator-supplied; the
catalog software, provenance research and install verification are complete.
