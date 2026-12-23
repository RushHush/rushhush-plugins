#!/usr/bin/env python3
"""Deterministic .rhplugin packer and optional Ed25519 signer (spec §4.6).

Usage:
    python scripts/pack_plugin.py <staging_dir> <output.rhplugin>
    python scripts/pack_plugin.py <staging_dir> <output.rhplugin> --seed-env RUSHHUSH_PLUGIN_SIGNING_SEED
    python scripts/pack_plugin.py <staging_dir> <output.rhplugin> --seed-file path/to/seed.hex
"""
from __future__ import annotations

import argparse
import base64
import hashlib
import os
import sys
import zipfile
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import _spec_lib as sl


def collect_files(src_dir: Path) -> dict[str, bytes]:
    if not src_dir.is_dir():
        raise sl.SpecError(f"staging directory does not exist: {src_dir}")
    files: dict[str, bytes] = {}
    for path in sorted(src_dir.rglob("*")):
        if not path.is_file():
            continue
        rel = path.relative_to(src_dir).as_posix()
        if rel in ("hashes.json", "signature.json"):
            continue
        if not sl._PATH_RE.search(rel):
            raise sl.SpecError(f"unsafe relative path in staging dir: {rel!r}")
        files[rel] = path.read_bytes()
    if "manifest.json" not in files:
        raise sl.SpecError("staging directory must contain manifest.json")
    return files


def read_seed(seed_env: str | None, seed_file: Path | None) -> bytes | None:
    if seed_env and seed_file:
        raise sl.SpecError("specify at most one of --seed-env or --seed-file")
    raw_hex: str | None = None
    if seed_env:
        raw_hex = os.environ.get(seed_env)
        if not raw_hex:
            raise sl.SpecError(f"environment variable {seed_env!r} is not set or empty")
    elif seed_file:
        raw_hex = seed_file.read_text(encoding="utf-8").strip()
    if raw_hex is None:
        return None
    raw_hex = raw_hex.strip()
    try:
        seed = bytes.fromhex(raw_hex)
    except ValueError as exc:
        raise sl.SpecError(f"signing seed must be 64 hex chars: {exc}") from exc
    if len(seed) != 32:
        raise sl.SpecError(f"signing seed must be 32 bytes (64 hex chars), got {len(seed)} bytes")
    return seed


def pack(
    src_dir: Path,
    output_path: Path,
    *,
    seed: bytes | None = None,
    signed_at: str | None = None,
) -> dict:
    schemas = sl.load_schemas()
    files = collect_files(src_dir)

    manifest = sl.strict_loads(files["manifest.json"])
    api = manifest.get("apiVersion") if isinstance(manifest, dict) else None
    if api not in (1, 2):
        raise sl.SpecError(f"unsupported manifest apiVersion: {api!r}")
    sname = "manifest-v2" if api == 2 else "manifest-v1"
    merrs = sl.validate(manifest, schemas[sname], schemas[sname])
    if merrs:
        raise sl.SpecError(f"invalid manifest.json: {'; '.join(merrs[:5])}")

    hashes_obj = {
        "algorithm": "sha256",
        "files": {
            rel: {
                "sha256": hashlib.sha256(content).hexdigest(),
                "size": len(content),
            }
            for rel, content in sorted(files.items())
        },
        "schemaVersion": 1,
    }
    herrs = sl.validate(hashes_obj, schemas["hashes"], schemas["hashes"])
    if herrs:
        raise sl.SpecError(f"generated invalid hashes.json: {'; '.join(herrs[:5])}")
    files["hashes.json"] = sl.dump_json(hashes_obj).encode("utf-8")

    trusted: dict[str, bytes] = {}
    if seed is not None:
        pub = sl.ed25519_public_key(seed)
        kid = sl.compute_key_id(pub)
        ts = signed_at or sl.utc_now_rfc3339()
        msg = sl.signing_message(manifest, hashes_obj, kid, ts)
        sig = sl.ed25519_sign(seed, msg)
        sig_obj = {
            "algorithm": "ed25519",
            "keyId": kid,
            "publicKey": base64.b64encode(pub).decode("ascii"),
            "schemaVersion": 1,
            "signature": base64.b64encode(sig).decode("ascii"),
            "signedAt": ts,
        }
        serrs = sl.validate(sig_obj, schemas["signature"], schemas["signature"])
        if serrs:
            raise sl.SpecError(f"generated invalid signature.json: {'; '.join(serrs[:5])}")
        files["signature.json"] = sl.dump_json(sig_obj).encode("utf-8")
        trusted[kid] = pub

    output_path.parent.mkdir(parents=True, exist_ok=True)
    with zipfile.ZipFile(output_path, "w", zipfile.ZIP_STORED) as zf:
        for rel in sorted(files):
            zi = zipfile.ZipInfo(rel, date_time=(1980, 1, 1, 0, 0, 0))
            zi.filename = rel
            zi.compress_type = zipfile.ZIP_STORED
            zi.create_system = 3
            zi.external_attr = 0o100644 << 16
            zf.writestr(zi, files[rel])

    result = sl.verify_package(
        output_path.read_bytes(),
        schemas,
        trusted_keys=trusted,
        dev_mode=(seed is None),
    )
    return result


def main() -> int:
    parser = argparse.ArgumentParser(description="Pack a staging directory into a deterministic .rhplugin archive.")
    parser.add_argument("staging_dir", type=Path, help="Directory containing manifest.json and payload files.")
    parser.add_argument("output", type=Path, help="Destination .rhplugin path.")
    parser.add_argument("--seed-env", help="Environment variable containing 64-hex-char Ed25519 seed.")
    parser.add_argument("--seed-file", type=Path, help="File containing 64-hex-char Ed25519 seed.")
    parser.add_argument("--signed-at", help="Fixed UTC timestamp YYYY-MM-DDTHH:MM:SSZ (default: now).")
    args = parser.parse_args()

    try:
        seed = read_seed(args.seed_env, args.seed_file)
        res = pack(args.staging_dir, args.output, seed=seed, signed_at=args.signed_at)
    except Exception as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1

    print(
        f"packed {args.output} "
        f"(id={res['manifest']['id']}, version={res['manifest']['version']}, "
        f"size={res['size']}, sha256={res['sha256']}, signatureStatus={res['signatureStatus']})"
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
