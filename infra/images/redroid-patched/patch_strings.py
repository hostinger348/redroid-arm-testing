#!/usr/bin/env python3
"""Replace SwiftShader renderer strings in an ELF shared library in place.

The replacement must not be longer than the original. The remaining bytes are
NUL-padded, which is safe for C strings: the string ends at the first NUL and the
following bytes are simply unreachable.
"""
import argparse
import json
import pathlib
import sys

def patch(path: pathlib.Path, renderer: str, vendor: str, dry_run: bool) -> dict:
    data = path.read_bytes()
    replacements = [
        (b"Google SwiftShader", renderer.encode()),
        (b"SwiftShader Device", (renderer + " ").encode()),
        (b"Android Emulator OpenGL ES Translator", f"{vendor} {renderer} OpenGL ES 3.2".encode()),
        (b"SwiftShader", renderer.encode()),
        (b"Google Inc.", vendor.encode()),
    ]
    result = {"path": str(path), "changed": False, "replacements": []}
    for original, replacement in replacements:
        if len(replacement) > len(original):
            continue
        count = data.count(original)
        if count == 0:
            continue
        padded = replacement + b"\0" * (len(original) - len(replacement))
        data = data.replace(original, padded)
        result["changed"] = True
        result["replacements"].append({
            "from": original.decode("utf-8", "replace"),
            "to": replacement.decode("utf-8", "replace"),
            "count": count,
        })
    if result["changed"] and not dry_run:
        path.write_bytes(data)
    return result


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--renderer", default="Adreno (TM) 730")
    parser.add_argument("--vendor", default="Qualcomm")
    parser.add_argument("--dry-run", action="store_true")
    parser.add_argument("libraries", nargs="+", type=pathlib.Path)
    args = parser.parse_args()

    results = [patch(path, args.renderer, args.vendor, args.dry_run) for path in args.libraries]
    print(json.dumps({"dry_run": args.dry_run, "results": results}, indent=2))
    return 0 if any(item["changed"] for item in results) else 1


if __name__ == "__main__":
    sys.exit(main())