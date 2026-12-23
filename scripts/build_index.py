#!/usr/bin/env python3
"""Scan plugins/ and keys/ to generate index.json (spec §6–§7)."""
from __future__ import annotations

import argparse
import sys
from pathlib import Path
from typing import Any

sys.path.insert(0, str(Path(__file__).resolve().parent))
import _spec_lib as sl


def scan_packages(
    plugins_dir: Path,
    schemas: dict[str, dict[str, Any]],
    trusted_keys: dict[str, bytes],
    revoked_keys: frozenset[str],
) -> list[dict[str, Any]]:
    entries: list[dict[str, Any]] = []
    if not plugins_dir.is_dir():
        return entries

    for pkg_path in sorted(plugins_dir.rglob("*.rhplugin")):
        rel = pkg_path.relative_to(plugins_dir)
        parts = rel.parts
        if len(parts) != 3:
            raise sl.SpecError(
                f"package path must be plugins/<id>/<version>/<id>-<version>.rhplugin, got plugins/{rel.as_posix()}"
            )
        dir_id, dir_ver, filename = parts
        expected_name = f"{dir_id}-{dir_ver}.rhplugin"
        if filename != expected_name:
            raise sl.SpecError(
                f"package filename mismatch: expected {expected_name!r}, got {filename!r}"
            )
        sl.parse_semver(dir_ver)

        res = sl.verify_package(
            pkg_path.read_bytes(),
            schemas,
            trusted_keys=trusted_keys,
            revoked_keys=revoked_keys,
            dev_mode=False,
        )
        raw = res["rawManifest"]
        nm = res["manifest"]
        if nm["id"] != dir_id or nm["version"] != dir_ver:
            raise sl.SpecError(
                f"package {rel.as_posix()} path does not match manifest ({nm['id']}, {nm['version']})"
            )

        entry: dict[str, Any] = {
            "apiVersion": res["apiVersion"],
            "downloadUrl": f"plugins/{rel.as_posix()}",
            "id": nm["id"],
            "keyId": res["keyId"],
            "kind": nm["kind"],
            "name": nm["name"],
            "platforms": list(nm["platforms"]),
            "sha256": res["sha256"],
            "size": res["size"],
            "version": nm["version"],
        }
        if nm["kind"] == "sidecar":
            entry["targets"] = sorted(nm["entrypoints"].keys())
        if res["signedAt"]:
            entry["publishedAt"] = res["signedAt"]
        if raw.get("description"):
            entry["description"] = raw["description"]
        if raw.get("license"):
            entry["license"] = raw["license"]
        if raw.get("homepage"):
            entry["homepage"] = raw["homepage"]
        if raw.get("permissions"):
            entry["permissions"] = list(raw["permissions"])
        if raw.get("minDesktopVersion"):
            entry["minDesktopVersion"] = raw["minDesktopVersion"]
        if raw.get("minServerVersion"):
            entry["minServerVersion"] = raw["minServerVersion"]
        author = raw.get("author")
        if isinstance(author, dict) and author.get("name"):
            entry["author"] = author["name"]
        elif isinstance(author, str) and author:
            entry["author"] = author

        entries.append(entry)

    entries.sort(key=lambda e: (e["id"], sl.parse_semver(e["version"])))
    return entries


def build_index_obj(
    *,
    updated_at: str | None = None,
    existing_index: dict[str, Any] | None = None,
) -> dict[str, Any]:
    schemas = sl.load_schemas()
    trusted, revoked, signing_keys = sl.load_key_files(sl.KEYS_DIR)
    plugins = scan_packages(sl.PLUGINS_DIR, schemas, trusted, revoked)

    # Preserve existing updatedAt when signingKeys and plugins are unchanged so CI --check is deterministic.
    chosen_updated_at = updated_at
    if chosen_updated_at is None:
        if (
            existing_index is not None
            and existing_index.get("signingKeys", []) == signing_keys
            and existing_index.get("plugins", []) == plugins
            and isinstance(existing_index.get("updatedAt"), str)
        ):
            chosen_updated_at = existing_index["updatedAt"]
        else:
            chosen_updated_at = sl.utc_now_rfc3339()

    index_obj: dict[str, Any] = {
        "homepage": sl.REGISTRY_HOMEPAGE,
        "plugins": plugins,
        "registryName": sl.REGISTRY_NAME,
        "schemaVersion": 1,
        "signingKeys": signing_keys,
        "updatedAt": chosen_updated_at,
    }
    errs = sl.validate(index_obj, schemas["registry-index"], schemas["registry-index"])
    if errs:
        raise sl.SpecError(f"generated index.json failed schema validation: {'; '.join(errs[:5])}")
    return index_obj


def main() -> int:
    parser = argparse.ArgumentParser(description="Build index.json for rushhush-plugins.")
    parser.add_argument("--output", type=Path, default=sl.INDEX_PATH, help="Output index.json path.")
    parser.add_argument("--updated-at", help="Explicit UTC timestamp YYYY-MM-DDTHH:MM:SSZ.")
    parser.add_argument("--check", action="store_true", help="Verify existing index.json matches generated output.")
    args = parser.parse_args()

    existing: dict[str, Any] | None = None
    if args.output.is_file():
        existing = sl.load_json(args.output)

    try:
        index_obj = build_index_obj(updated_at=args.updated_at, existing_index=existing)
        rendered = sl.dump_json(index_obj)
    except Exception as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1

    if args.check:
        if not args.output.is_file():
            print(f"error: {args.output} does not exist", file=sys.stderr)
            return 1
        current = args.output.read_bytes().decode("utf-8")
        if current != rendered:
            print(f"error: {args.output} is out of date; run `python scripts/build_index.py`", file=sys.stderr)
            return 1
        print(f"index.json is up to date ({len(index_obj['plugins'])} plugins, {len(index_obj['signingKeys'])} keys)")
        return 0

    args.output.write_bytes(rendered.encode("utf-8"))
    print(f"wrote {args.output} ({len(index_obj['plugins'])} plugins, {len(index_obj['signingKeys'])} keys)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
