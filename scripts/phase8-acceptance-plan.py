#!/usr/bin/env python3
"""Plan the full acceptance matrix or recover failed jobs from a specific run."""
import json
import os
import re
import subprocess


matrix = [
    {"mode": "load", "scenario": "load", "shard": 1},
    {"mode": "snapshots", "scenario": "snapshots", "shard": 1},
]
matrix.extend(
    {"mode": "chaos", "scenario": scenario, "shard": shard}
    for scenario in ("gateway", "phone", "partition", "database", "worker")
    for shard in (1, 2)
)

prior_run = ""
reused = []
recovery = re.search(r"\[phase8-recover:([0-9]+(?:,[0-9]+)*)\]", os.getenv("PHASE8_COMMIT_MESSAGE", ""))
if recovery:
    prior_run = recovery.group(1)
    for run in prior_run.split(","):
        source = json.loads(subprocess.check_output([
            "gh", "run", "view", run,
            "--json", "status,conclusion,headBranch,headSha,jobs",
        ], text=True))
        assert source["status"] == "completed" and source["headBranch"] == "phase8-fleet"
        assert source["conclusion"] == "failure", "Recovery expects a completed failed acceptance run"
        successful_jobs = {job["name"] for job in source["jobs"] if job["conclusion"] == "success"}
        pending = []
        for entry in matrix:
            name = f'acceptance-e2e ({entry["mode"]}, {entry["scenario"]}, {entry["shard"]})'
            if name in successful_jobs:
                reused.append({"run": run, "name": f'phase8-final-{entry["scenario"]}-{entry["shard"]}'})
            else:
                pending.append(entry)
        matrix = pending
        print(f"Original successful acceptance jobs from run {run} at {source['headSha']}")
    assert len(reused) + len(matrix) == 12
    assert matrix, "Full acceptance jobs already passed; use their original run"

print(f"New jobs: {matrix}; original successful artifacts: {reused}")
with open(os.environ["GITHUB_OUTPUT"], "a", encoding="utf-8") as output:
    print("matrix=" + json.dumps({"include": matrix}), file=output)
    print("prior_run=" + prior_run, file=output)
    print("reused=" + json.dumps(reused, separators=(",", ":")), file=output)
