#!/usr/bin/env bash
# Catalog APK sourcing: download each pinned app from its candidate sources,
# cryptographically verify the publisher signature, and emit the deployment
# manifest plus a per-app provenance report. Binaries stay outside the repo.
#
# usage: fetch.sh provenance.json asset-dir manifest-out.json report-out.json
# requires: curl, aapt, apksigner, python3, unzip
set -euo pipefail

PROVENANCE="${1:?provenance.json required}"
ASSETS="${2:?asset directory required}"
MANIFEST="${3:?manifest output required}"
REPORT="${4:?report output required}"
mkdir -p "$ASSETS"
UA="Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36"

python3 - "$PROVENANCE" "$ASSETS" "$MANIFEST" "$REPORT" "$UA" <<'PY'
import hashlib, json, os, subprocess, sys, tempfile, zipfile

provenance, assets, manifest_out, report_out, ua = sys.argv[1:6]
entries = json.load(open(provenance))
manifest, report = {}, []

def run(*args):
    return subprocess.run(args, capture_output=True, text=True)

def signer_of(path):
    out = run("apksigner", "verify", "--print-certs", path)
    if out.returncode != 0:
        return None
    import re
    hits = re.findall(r"certificate SHA-256 digest: ([0-9a-fA-F]{64})", out.stdout)
    return hits[0].lower() if len(hits) == 1 else None

def badging(path):
    out = run("aapt", "dump", "badging", path)
    if out.returncode != 0:
        return None
    import re
    m = re.search(r"^package: name='([^']+)' versionCode='[^']+' versionName='([^']*)'", out.stdout, re.M)
    return (m.group(1), m.group(2)) if m else None

for entry in entries:
    app_id = entry["app_id"]
    expected_signer = (entry.get("signature_sha256") or "").lower()
    status, reason, chosen = "failed", "no candidate source verified", None
    if not expected_signer:
        report.append({"app_id": app_id, "status": "failed", "reason": "publisher signer not verified by research"})
        continue
    for url in entry.get("urls", []):
        with tempfile.TemporaryDirectory() as tmp:
            download = os.path.join(tmp, "download.bin")
            fetched = run("curl", "-fsSL", "--retry", "2", "--max-time", "600", "-A", ua, "-o", download, url)
            if fetched.returncode != 0 or not os.path.exists(download) or os.path.getsize(download) == 0:
                continue
            raw = open(download, "rb").read()
            is_zip = raw[:4] == b"PK\x03\x04"
            members = []
            if is_zip and zipfile.is_zipfile(download):
                with zipfile.ZipFile(download) as archive:
                    names = [n for n in archive.namelist() if n.lower().endswith(".apk")]
                    if not names:
                        continue
                    base = next((n for n in names if os.path.basename(n).lower() == "base.apk"), names[0])
                    for name in names:
                        target = os.path.join(tmp, os.path.basename(name))
                        with archive.open(name) as src, open(target, "wb") as dst:
                            dst.write(src.read())
                        members.append((os.path.basename(name).lower(), target))
            else:
                members = [("single.apk", download)]
            base_path = next((p for n, p in members if n == "base.apk"), members[0][1])
            meta = badging(base_path)
            if not meta or meta[0] != entry["package_name"]:
                reason = f"manifest mismatch from {url}"
                continue
            if entry.get("version") and not entry.get("rolling") and meta[1] != entry["version"]:
                reason = f"version mismatch from {url}"
                continue
            bad = [n for n, p in members if signer_of(p) != expected_signer]
            if bad:
                reason = f"signer mismatch in {bad} from {url}"
                continue
            ext = ".zip" if len(members) > 1 else ".apk"
            final = os.path.join(assets, app_id + ext)
            with open(final, "wb") as dst:
                dst.write(raw)
            digest = hashlib.sha256(raw).hexdigest()
            manifest[app_id] = {
                "package_name": entry["package_name"],
                "version": meta[1],
                "signature_sha256": expected_signer,
                "file_sha256": digest,
                "file": final,
            }
            status, reason, chosen = "verified", "", url
            break
    report.append({"app_id": app_id, "status": status, "reason": reason, "source": chosen,
                   "file_sha256": manifest.get(app_id, {}).get("file_sha256")})
    print(f"{app_id}: {status} {reason}", flush=True)

json.dump(manifest, open(manifest_out, "w"), indent=2)
json.dump(report, open(report_out, "w"), indent=2)
verified = sum(1 for r in report if r["status"] == "verified")
print(f"verified {verified}/{len(report)} catalog apps")
PY