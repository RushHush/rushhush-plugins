#!/usr/bin/env python3
"""Validate RushHush official plugin registry (spec §4.5, §6.2, §7.2)."""
from __future__ import annotations

import sys
from pathlib import Path
from typing import Any

sys.path.insert(0, str(Path(__file__).resolve().parent))
import _spec_lib as sl
import build_index


def check_index_semantics(index: dict[str, Any]) -> list[str]:
    errs: list[str] = []
    seen: set[tuple[str, str]] = set()
    for i, p in enumerate(index["plugins"]):
        key = (p["id"], p["version"])
        if key in seen:
            errs.append(f"plugins[{i}]: duplicate (id, version) {key}")
        seen.add(key)
        if p["kind"] == "web-extension" and p["platforms"] != ["desktop"]:
            errs.append(f"plugins[{i}]: web-extension must target desktop only")
        if p["kind"] == "sidecar" and "targets" not in p:
            errs.append(f"plugins[{i}]: sidecar entries must list targets")
        if p["kind"] != "sidecar" and "targets" in p:
            errs.append(f"plugins[{i}]: targets only valid for sidecar")
    return errs


def verify_source_manifests(schemas: dict[str, dict[str, Any]]) -> int:
    count = 0
    if not sl.SOURCES_DIR.is_dir():
        return 0
    for manifest_path in sorted(sl.SOURCES_DIR.glob("*/manifest.json")):
        manifest = sl.load_json(manifest_path)
        api = manifest.get("apiVersion") if isinstance(manifest, dict) else None
        if api not in (1, 2):
            raise sl.SpecError(f"{manifest_path}: unsupported apiVersion {api!r}")
        sname = "manifest-v2" if api == 2 else "manifest-v1"
        errs = sl.validate(manifest, schemas[sname], schemas[sname])
        if errs:
            raise sl.SpecError(f"{manifest_path}: {'; '.join(errs[:5])}")
        dir_id = manifest_path.parent.name
        if manifest.get("id") != dir_id:
            raise sl.SpecError(
                f"{manifest_path}: directory name {dir_id!r} != manifest.id {manifest.get('id')!r}"
            )
        count += 1
    return count


def main() -> int:
    try:
        schemas = sl.load_schemas()
        trusted, revoked, signing_keys = sl.load_key_files(sl.KEYS_DIR)
        source_count = verify_source_manifests(schemas)

        if not sl.INDEX_PATH.is_file():
            raise sl.SpecError("missing index.json; run `python scripts/build_index.py`")
        existing = sl.load_json(sl.INDEX_PATH)
        schema_errs = sl.validate(existing, schemas["registry-index"], schemas["registry-index"])
        if schema_errs:
            raise sl.SpecError(f"index.json schema invalid: {'; '.join(schema_errs[:5])}")
        sem_errs = check_index_semantics(existing)
        if sem_errs:
            raise sl.SpecError(f"index.json semantic invalid: {'; '.join(sem_errs[:5])}")

        regenerated = build_index.build_index_obj(existing_index=existing)
        expected_bytes = sl.dump_json(regenerated).encode("utf-8")
        actual_bytes = sl.INDEX_PATH.read_bytes()
        if actual_bytes != expected_bytes:
            raise sl.SpecError("index.json does not match build_index.py output; run `python scripts/build_index.py`")

        print(
            "OK: "
            f"schemas={len(schemas)}, "
            f"active_keys={len(trusted)}, "
            f"revoked_keys={len(revoked)}, "
            f"signing_keys={len(signing_keys)}, "
            f"source_manifests={source_count}, "
            f"published_plugins={len(regenerated['plugins'])}"
        )
        return 0
    except Exception as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
