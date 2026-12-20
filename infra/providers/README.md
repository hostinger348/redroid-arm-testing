# ZeloDroid provider deployment

The local Windows control plane and the worker agent use the same profile,
lease, snapshot, app and workflow services for dedicated private ARM64 workers
and temporary GitHub Actions workers. The GitHub adapter dispatches an approved
workflow, correlates the run by session UUID, and reconciles run status. A
temporary worker accepts a single profile and the lease is capped at 15 minutes.
The backend reserves minutes when the runner accepts the allocation, warns at
11 minutes, requests a checkpoint, and revokes the worker certificate after
confirmed remote cleanup. The profile's encrypted checkpoint remains portable.

The adapter uses the GitHub Actions REST API version `2026-03-10`, including
the dispatch response's run identifier and the workflow-run status and cancel
operations. [GitHub workflow API](https://docs.github.com/en/rest/actions/workflows?apiVersion=2026-03-10)
and [workflow-run API](https://docs.github.com/en/rest/actions/workflow-runs?apiVersion=2026-03-10).

## Operator configuration

The control-plane process requires the following protected configuration for
the GitHub provider. Use the deployment's secret manager or protected process
environment for secrets.

- `ZELODROID_GITHUB_PROVIDER_TOKEN`: backend-only token with Actions read/write
  permission on the approved repository.
- `ZELODROID_GITHUB_PROVIDER_REPOSITORY`: approved `owner/repository`.
- `ZELODROID_GITHUB_PROVIDER_WORKFLOW`: approved workflow filename.
- `ZELODROID_GITHUB_PROVIDER_REF`: approved protected branch or tag.
- `ZELODROID_GITHUB_PROVIDER_CALLBACK_TOKEN`: independently generated random
  credential of at least 32 characters, shared only with the approved runner.
- The encrypted S3 artifact store and snapshot key configuration must be ready.

Install `github-session.yml` as the approved `.github/workflows` workflow and
`github-session.sh` in the repository at `infra/providers/github-session.sh`.
The runner requires a reachable HTTPS worker endpoint and its trusted worker
CA. Configure these repository secrets:

- `ZELODROID_WORKER_URL`, `ZELODROID_WORKER_CA`,
  `ZELODROID_PROVIDER_CALLBACK_TOKEN`.
- `ZELODROID_PROVIDER_GATEWAY_CONFIG`: per-profile approved network assignments,
  keyed under `profiles` by profile UUID, with `primary` and optional `retry`
  gateway configuration objects. A primary Internet assignment must include
  approved egress IP, country, DNS and HTTPS verifier fields. Each profile uses
  its assigned private gateway configuration.
- Optional `ZELODROID_PROVIDER_TEMPLATE_URL`: private HTTPS location of the
  reviewed, sanitized `/data` tar template.

Repository variables `ZELODROID_PROVIDER_IMAGE` and optional
`ZELODROID_PROVIDER_TEMPLATE_SHA256` pin the approved image and template.
The worker validates the template digest and seeds only fresh profile volumes.
The template must contain reusable installation state without customer or
profile-specific data. A snapshot restore uses its own verified storage.

Enable the connection in Windows Administration after the protected backend is
configured. A client with allocated GitHub minutes can select a stopped profile
from Devices / Temporary GitHub sessions. Existing profile storage requires a
completed portable checkpoint. The runner exchanges its run ID and callback
credential on the worker TLS listener at `POST /v1/providers/github/{id}/claim`.
The one-time enrollment code remains on that runner. A lost or expired
allocation is reconciled instead of dispatching another run blindly.

## Private ARM64 deployment

Use the existing Windows worker enrollment, per-worker CA and outbound mTLS
connection. Provision independent Binder slots on the approved ARM64 host with
`infra/provision/runtime-slots.sh`, configure the pinned image, a private
gateway configuration directory, the local snapshot OCI registry and an
approved sanitized template where supplied. Start the worker with
`--runtime-slots`, `--binder-root`, `--redroid-image`, `--gateway-image`,
`--gateway-config-dir`, `--snapshot-registry`, and optional `--data-template`
and `--data-template-sha256`. The worker must report network isolation,
snapshot and runtime capacities before temporary allocations can proceed.
The existing Windows enrollment code authorizes the new tenant-owned worker;
the operator should run an approved disposable smoke profile before using
customer workloads. A profile restored from a temporary worker uses the
normal snapshot restore action on the private provider.

The lab verifies the provider API contract against a deterministic GitHub
transport fixture and the real worker against a local approved network fixture.
An actual customer provider rollout requires the operator's reachable endpoint,
approved GitHub workflow, pinned product artifacts, real network assignments,
verification service and private server access. These are deployment inputs.
