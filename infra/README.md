# ZeloDroid worker infrastructure (Phase 5 + Phase 6)

ARM64 Ubuntu 24.04 host provisioning, Redroid runtime pools, per-profile network
isolation and backup scripts. Phase 6 adds the Magisk-enabled golden image,
module integration and the six-step identity injection. These are the host-side
counterparts to the Go worker agent (`../android-fleet-worker`).

> **Verification status: hardware-pending.** These scripts target a bare-metal
> ARM64 host running Ubuntu 24.04. They cannot be executed on this x86_64
> Windows development machine, so their acceptance checks below have **not** been
> run live. They follow the Fleet Engineering Addendum Part 3 and the Execution
> Playbook tasks T-032…T-045/T-071 and are ready for first-boot on real hardware;
> re-verify each step on the target host before sign-off.

## Layout

| Path | Task | Purpose |
|---|---|---|
| `provision/host.sh` | T-032 | Base install, non-root admin user, SSH key auth, UFW, unattended-upgrades |
| `provision/kernel.sh` | T-033 | Enable `CONFIG_ANDROID_BINDERFS`, load `binder_linux`, mount binderfs |
| `provision/docker.sh` | T-034 | Install Docker CE, configure daemon, add worker user to `docker` group |
| `compose/base.yml` | T-041 | Base compose template with `--cap-add=NET_ADMIN` and `network_mode: none` |
| `compose/redroid-{11,12,14}.yml` | T-035/36/37 | Redroid image pools (digest-pinning instructions included) |
| `compose/gateway.yml` | Part 3.1 | Fail-closed per-profile gateway container |
| `network/sysctl.conf` | T-040 | TTL/MTU/IPv6 host sysctls |
| `network/veth-pair.sh` | Part 3.4 | Point-to-point veth pair into the gateway/phone netns |
| `network/phone-iptables.sh` | Part 3.4 | Fail-closed phone iptables (gateway-only egress, DNS-only-via-gateway, no IPv6) |
| `network/dns.sh` | T-045 | Per-container resolver pinned to the gateway |
| `storage/encrypt-volume.sh` | T-038 | LUKS2 encrypted per-profile volume + quota |
| `lifecycle/{create,start,stop,destroy}.sh` | T-039 | Idempotent container lifecycle |
| `deploy/worker-agent.service` | T-025/T-066 | systemd unit for the Go worker agent |
| `backup/{backup,restore}.sh` | T-071 | Encrypted backup job + restore + marker verification |
| `modules/modules.lock.json` | T-046…T-055 | Pinned third-party modules, release URLs and SHA256 |
| `modules/{fetch,install,verify}.sh` | T-046…T-055 | Download, install and audit the module stack |
| `images/redroid-patched/` | T-055 / golden image | Redroid + Magisk 31.1 + SwiftShader patch tooling |
| `identity/inject.sh` | T-056…T-064 / 10.3b | Generate the per-profile identity Magisk module |
| `config/*.sh` | T-057…T-063 | Keybox, PIF, bootloader, locale, carrier, screen emitters |
| `profiles/` | T-060 | Checked-in Pixel 7 (A14) and Pixel 6a (A12) templates |

## Intended first-boot order

```text
host.sh → kernel.sh → docker.sh
         → storage/encrypt-volume.sh
         → compose/base.yml (+ redroid images)
         → network/sysctl.conf → network/veth-pair.sh → network/phone-iptables.sh → network/dns.sh
         → lifecycle/* → deploy/worker-agent.service → backup/*
```

## Phase 6 first-boot order

```text
images/redroid-patched/build.sh
  → docker run --privileged (profile volume at /data)
  → identity/inject.sh (writes zelodroid_identity into /data)
  → modules/fetch.sh → modules/install.sh (installs stack, reboots)
  → modules/verify.sh (post-boot identity + module audit)
```

See [docs/phase-06/README.md](../docs/phase-06/README.md) for the task map,
upstream corrections and the current verification status.