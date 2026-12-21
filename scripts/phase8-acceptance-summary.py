#!/usr/bin/env python3
"""Verify actual lab reports. Missing, duplicated or partial sessions are failures."""
import json
import math
import os
import pathlib
import sys

root = pathlib.Path(sys.argv[1])
reports = [json.loads(path.read_text()) for path in root.rglob("*.json")]
assert len(reports) == 12, f"expected 12 complete job reports, got {len(reports)}"
for report in reports:
    summary = report["summary"]
    assert summary["completed"], summary
    assert summary["sessions"] == len(report["sessions"]), summary
    assert summary["leaks"] == 0, summary

load, = [r for r in reports if r["summary"]["mode"] == "load"]
snapshots, = [r for r in reports if r["summary"]["mode"] == "snapshots"]
chaos = [r for r in reports if r["summary"]["mode"] == "chaos"]
assert len(chaos) == 10
assert load["summary"]["duration_seconds"] >= 3600
assert len({r["profile"] for r in load["sessions"]}) == 5
assert all(len([r for r in load["sessions"] if r["round"] == round_id]) == 5 for round_id in {r["round"] for r in load["sessions"]})
healthy = load["sessions"]
assert len(healthy) > 0 and len({r["session"] for r in healthy}) == len(healthy)
success = sum(r["state"] == "passed" for r in healthy) / len(healthy)
assert success >= .99
slis = load["summary"]["slo"]
artifact, = [row for row in slis if row["indicator"] == "artifact_upload_success"]
uptime, = [row for row in slis if row["indicator"] == "platform_uptime"]
assert artifact["samples"] > 0 and artifact["value"] >= 99.5
assert uptime["samples"] >= 60 and uptime["value"] >= 99.9
assert all(row["status"] != "breached" for row in slis if row["indicator"] == "api_latency_p99")
assert len(snapshots["sessions"]) == 50
assert all(r["state"] == "passed" for r in snapshots["sessions"])
assert len({r["session"] for r in snapshots["sessions"]}) == 50
assert len({r["lease"] for r in snapshots["sessions"]}) == 50
snapshot_slis = snapshots["summary"]["slo"]
snapshot_artifact, = [row for row in snapshot_slis if row["indicator"] == "artifact_upload_success"]
assert snapshot_artifact["samples"] > 0 and snapshot_artifact["value"] >= 99.5
bulk_snapshot_endpoint = "POST /v1/workers/{id}/commands/{command_id}/snapshot"
snapshot_bulk_transfers = [row for row in snapshot_slis if row["indicator"] == "api_latency_p99" and row["dimension"] == bulk_snapshot_endpoint]
assert len(snapshot_bulk_transfers) == 1 and snapshot_bulk_transfers[0]["samples"] > 0
assert all(row["status"] != "breached" for row in snapshot_slis if row["indicator"] == "api_latency_p99" and row["dimension"] != bulk_snapshot_endpoint)

faults = [r for report in chaos for r in report["sessions"]]
preparation_failures = [failure for report in chaos for failure in (report.get("preparation_failures") or [])]
assert len(preparation_failures) <= 10
assert len(faults) == 1000
assert len({r["session"] for r in faults}) == 1000
assert len({r["lease"] for r in faults}) == 1000
assert all(r["state"] == "failed" and r["closed"] and r["probe_checks"] >= 2 and r["leaks"] == 0 for r in faults)
by_scenario = {scenario: sum(r["scenario"] == scenario for r in faults) for scenario in ("gateway", "phone", "partition", "database", "worker")}
assert all(count == 200 for count in by_scenario.values()), by_scenario
assert len({(r["scenario"], r["shard"]) for r in faults}) == 10
for report in chaos:
    assert len(report["sessions"]) == 100
    assert all(len([r for r in report["sessions"] if r["round"] == round_id]) == 5 for round_id in range(1, 21))

def p95(values):
    assert values and min(values) > 0
    return sorted(values)[math.ceil(.95 * len(values)) - 1]

cold = p95([r["boot_seconds"] for r in faults] + list({r["lease"]: r["boot_seconds"] for r in healthy}.values()) + [r["elapsed_seconds"] for r in preparation_failures])
snapshot_boot = p95([r["boot_seconds"] for r in snapshots["sessions"]])
snapshot_restore = p95([r["restore_seconds"] for r in snapshots["sessions"]])
assert cold < 90 and snapshot_boot < 15 and snapshot_restore < 15
result = {
    "lab_acceptance": "pass", "load_duration_seconds": load["summary"]["duration_seconds"],
    "parallel_devices": 5, "healthy_sessions": len(healthy), "healthy_success_rate": success,
    "load_runtime_recoveries": load["summary"].get("runtime_recoveries", 0),
    "load_recovery_seconds": load["summary"].get("recovery_seconds", 0),
    "lab_artifact_upload_success_percent": artifact["value"], "lab_artifact_upload_samples": artifact["samples"],
    "lab_uptime_percent": uptime["value"], "lab_uptime_minutes": uptime["samples"], "lab_api_latency_slo": "pass",
    "snapshot_artifact_upload_success_percent": snapshot_artifact["value"],
    "snapshot_job_control_api_latency_slo": "pass",
    "snapshot_bulk_transfer_latency": snapshot_bulk_transfers,
    "snapshot_sessions": 50, "chaos_sessions": 1000, "chaos_scenarios": by_scenario,
    "network_leaks_observed": 0, "cold_boot_p95_seconds": cold,
    "chaos_preparation_failures": preparation_failures,
    "chaos_preparation_success_rate": 1000 / (1000 + len(preparation_failures)),
    "snapshot_boot_p95_seconds": snapshot_boot, "snapshot_restore_p95_seconds": snapshot_restore,
    "identity_verifier": "approved deterministic lab fixture",
    "physical_multi_host_and_production_provider": "operator-deferred; not claimed",
    "reused_successful_runs": (os.getenv("PHASE8_PRIOR_RUN") or "").split(",") if os.getenv("PHASE8_PRIOR_RUN") else [],
    "reused_successful_artifacts": json.loads(os.getenv("PHASE8_REUSED_ARTIFACTS") or "[]"),
}
print(json.dumps(result, indent=2))
