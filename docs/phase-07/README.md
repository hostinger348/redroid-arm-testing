# Phase 7 — Apps and workflows

The Windows Apps and Workflows tabs and the Fleet CLI use the Go control plane. The worker fetches signed APKs and dispatches Appium actions through its private authenticated connection.

## Operator setup

- Install Android build tools `aapt` and `apksigner` on the control-plane host and make both commands available on its PATH.
- For AAB uploads, install `java` and a pinned `bundletool` jar, then configure `ZELODROID_BUNDLETOOL_JAR`, `ZELODROID_AAB_KEYSTORE`, `ZELODROID_AAB_KEYSTORE_PASSWORD`, `ZELODROID_AAB_KEY_ALIAS` and optionally `ZELODROID_AAB_KEY_PASSWORD`. The control plane converts the bundle to a universal APK signed by that deployment keystore before the normal APK verification runs. Without this configuration AAB uploads fail closed with `aab_tools_unavailable`. On Linux ARM64, configure `ZELODROID_AAB_AAPT2` with a native executable path when the bundletool release embeds an x86-64 binary.
- Install and run Appium with the UiAutomator2 driver on each worker intended for workflows. Its default endpoint is `http://127.0.0.1:4723`, configurable through `ZELODROID_APPIUM_URL`.
- Apply the embedded control-plane migrations before starting the updated API.
- Configure the S3-compatible bucket and endpoint for workflow evidence using `ZELODROID_ARTIFACT_S3_ENDPOINT`, `ZELODROID_ARTIFACT_S3_BUCKET`, `ZELODROID_ARTIFACT_S3_ACCESS_KEY`, and `ZELODROID_ARTIFACT_S3_SECRET_KEY`. Keep the credentials in runtime configuration, outside the product repository.

## Catalog material

The versioned [catalog manifest](../../control-plane/internal/httpapi/catalog_manifest.json) lists 57 approved titles in five categories. Entries are initially unavailable pending the owner's APK material. The catalog keeps the package version, signing certificate SHA-256, and APK SHA-256 separate from the displayed title.

Set `ZELODROID_CATALOG_MANIFEST` to a deployment-owned JSON file keyed by the corresponding catalog app ID. Each approved entry follows this format. Replace the placeholder values with the approved APK metadata.

```json
{
  "example-app-id": {
    "package_name": "<approved Android package>",
    "version": "<approved versionName>",
    "signature_sha256": "<verified signer SHA-256>",
    "file_sha256": "<verified APK SHA-256>",
    "file": "<path to the approved signed APK>"
  }
}
```

Relative file paths resolve from the approved manifest's directory. The control plane verifies the original APK before queuing an install. The worker verifies its downloaded bytes again.

## Fleet CLI

The CLI entry point is `control-plane/cmd/fleet`. Its command groups are `auth`, `device`, `app`, `snapshot`, `test`, `logs`, `account`, and `sa`. Commands support JSON and YAML output and use the same API as the Windows client.

For authenticated CI operations, provide a scoped `FLEET_API_KEY` through the environment. Human sessions obtained with `fleet auth login` are stored in the OS credential manager; the CLI uses `FLEET_FIREBASE_ID_TOKEN` for the exchange and supports `FLEET_ACTIVATION` for licensed operations. Service-account administration may require `FLEET_ADMIN_ACTIVATION`.

## Workflow example

```yaml
name: Verify the home screen
app_package: com.example.testapp
app_activity: .MainActivity
requires_unbound: true
steps:
  - action: wait
    duration_ms: 1000
  - action: assert
    using: accessibility id
    locator: welcome-label
    text: Welcome
```

Use a customer-owned test application and its actual package, activity, and locator. The worker accepts the `tap`, `swipe`, `wait`, `type`, and `assert` workflow actions. A run can use `logs-only`, `assigned-capture`, or `failure-capture` evidence mode.

## Script runs

`fleet script run ./scripts/custom.py --profile <profile-id>` (also `fleet test script run`) executes a developer-owned Python or JavaScript script on the leased worker with the same lease, parallel, evidence-mode and retention rules as `fleet test run`. The worker runs `python3`/`python` or `node` and fails closed when the interpreter is missing. Scripts report steps by printing one JSON object per step on stdout — `{"step":"name","status":"passed|failed","message":"..."}` — and everything else on stdout/stderr is stored as redacted log evidence. A non-zero exit code fails the run. The worker exposes `ZELODROID_DEVICE_ID` and `ZELODROID_ADB_SERIAL` to the script. Evidence artifacts include `script-stdout.log`, `script-stderr.log`, `logcat.log`, per-step screenshots and `screen.mp4` under the selected evidence mode, plus the same `report.json` and `junit.xml` as workflow runs.

## Snapshot export

`fleet snapshot export <profile-id> --output ./backup.zelo` downloads the encrypted checkpoint artifact of the newest completed snapshot (or `--snapshot <id>`). The REST equivalents are `GET /v1/devices/{id}/snapshots/{backup_id}/export` and the `/backups/` alias. Export verifies the stored SHA-256 before streaming and fails closed while the snapshot is running, while no worker has captured the artifact, or when the S3 store is unavailable. Worker-side checkpoint capture and cross-host restore remain Phase 8 work.

The product worker currently drives one Android profile at a time. Parallel workflow assignments require separate leased workers. The multi-profile worker runtime, rolling scheduler, and full snapshot lifecycle belong to Phase 8.

Testing and CI evidence are maintained in the separate `hostinger348/redroid-arm-testing` lab repository.
