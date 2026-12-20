# ZeloDroid observability

The control plane exposes Prometheus format telemetry from `/v1/health/metrics`.
The sample scrape configuration assumes Prometheus runs on the same host as the
loopback control plane. For a remote collector, configure the API's network
access separately and set `ZELODROID_METRICS_TOKEN` on the control plane. Set
the corresponding Prometheus `authorization.credentials_file` to a protected
file containing the token. A token is required for each scrape once configured.

The API and worker export OpenTelemetry traces over OTLP HTTP when
`OTEL_EXPORTER_OTLP_ENDPOINT` or `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` is set.
Point both processes at the same approved collector configured to receive
OTLP HTTP (for example, a local Jaeger or Tempo deployment). Existing OpenTelemetry
environment variables configure exporter TLS and authentication. Trace context is
carried in worker commands through the persisted rolling queue. Worker logs carry
device, session, request and trace IDs without including command contents.

`GET /v1/health/ready` checks database schema, reporting workers and the configured
artifact bucket. Metrics include per-device cgroup v2 CPU and memory usage and
network interface counters, gateway DNS canary latency, queue and worker counts,
HTTP histograms and workflow and boot duration histograms. The worker samples
running owned containers every ten seconds; an out-of-date sample reports the
device down. Counters are accumulated across observed runtime leases.
