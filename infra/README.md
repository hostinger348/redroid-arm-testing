# ZeloDroid worker infrastructure (Phase 5)

ARM64 Ubuntu 24.04 host provisioning, Redroid runtime pools, per-profile network
isolation and backup scripts. These are the host-side counterparts to the Go
worker agent (`../android-fleet-worker`).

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

## Intended first-boot order

```text
host.sh → kernel.sh → docker.sh
         → storage/encrypt-volume.sh
         → compose/base.yml (+ redroid images)
         → network/sysctl.conf → network/veth-pair.sh → network/phone-iptables.sh → network/dns.sh
         → lifecycle/* → deploy/worker-agent.service → backup/*
```