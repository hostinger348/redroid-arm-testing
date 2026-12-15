# Redroid 11 sensor HAL payload

Redroid 12+ dropped the stock sensor HAL; the Phase 6 image therefore reports
"No Sensors on the device". This directory carries the AOSP mock sensor HAL from
the Redroid 11 ARM64 image so the Android 14 image can expose plausible sensors.

Source image:
`redroid/redroid@sha256:f070231146ba5043bdb225a1f51c77ef0765c1157131b26cb827078bf536c922`
(Redroid 11, exported through `docker cp` on 2026-12-14).

| File | SHA256 |
|---|---|
| `vendor/bin/hw/android.hardware.sensors@2.1-service.mock` | `46ce5e17fd9f1aa9e1cf75c9732255c68da12f2dd0cc8682635c8894e239af15` |
| `vendor/etc/init/android.hardware.sensors@2.1-service-mock.rc` | `e1599c3c619cc7218b5e940817901ea7e24ca24f24e2c2f982aa54ade4dbb002` |
| `vendor/etc/vintf/manifest/android.hardware.sensors@2.1.xml` | `eef321f4878b942bad58b714e5ccaf9c2f82b6986afc60828b07a9e8800457b6` |
| `vendor/lib64/android.hardware.sensors@1.0.so` | `c428bc677bb5acbcf37c7299ecab54ac7ddbf19713f90553a31237dba735d357` |
| `vendor/lib64/android.hardware.sensors@2.0.so` | `5e768e5ac898b578497907d5a4af960493efed92493b59a50f71e065d83665df` |
| `vendor/lib64/android.hardware.sensors@2.1.so` | `4270915d139466f2e02df9747708b5eec5c33c3f0ee9f60174d204a1b238a64b` |

`build.sh --with-sensors` copies this tree into the Docker build context as
`sensors/`; without the flag only `sensors/.keep` is copied. The Dockerfile then
copies it over `/`. The service is:
`vendor.sensors-hal-2-1-mock` → `android.hardware.sensors@2.1-service.mock`,
registered as `android.hardware.sensors@2.1::ISensors/default`.

The HAL binary needs `android.hardware.sensors@1.0.so` in the vendor linker
path; without it hwservicemanager retries the lazy HAL forever and boot never
completes. The `vendor/lib64` entries above supply that dependency. If the
service fails to start, check `logcat -b all -s sensors-hal` and the VINTF
manifest.

This payload is AOSP-derived (Apache-2.0); it is a verification fixture, not a
replacement for real hardware sensors.