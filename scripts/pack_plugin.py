#!/usr/bin/env python3
"""Standalone deterministic .rhplugin packer and optional Ed25519 signer (spec §4.6).

Zero external dependencies and no local schemas/ directory required.

Usage:
    python scripts/pack_plugin.py <staging_dir> <output.rhplugin>
    python scripts/pack_plugin.py <staging_dir> <output.rhplugin> --seed-env RUSHHUSH_PLUGIN_SIGNING_SEED
    python scripts/pack_plugin.py <staging_dir> <output.rhplugin> --seed-file path/to/seed.hex
"""
from __future__ import annotations

import argparse
import base64
import datetime
import hashlib
import json
import os
import re
import sys
import zipfile
from pathlib import Path
from typing import Any

SIGNING_DOMAIN = b"RushHush-Plugin-Signature-v1\n"
_PATH_RE = re.compile(
    r"^(?![A-Za-z]:)(?!/)(?!.*\\)(?!.*(?:^|/)\.\.?(?:/|$))(?!.*//)[^\u0000-\u001F]{1,240}\Z"
)


class PackError(Exception):
    pass


def _no_dupes(pairs: list[tuple[str, Any]]) -> dict[str, Any]:
    out: dict[str, Any] = {}
    for k, v in pairs:
        if k in out:
            raise PackError(f"duplicate JSON key {k!r}")
        out[k] = v
    return out


def _bad_const(name: str) -> Any:
    raise PackError(f"non-finite number {name} is not allowed")


def _bad_float(text: str) -> Any:
    raise PackError(f"floating point number {text} is not allowed in plugin metadata")


def strict_loads(data: bytes) -> Any:
    try:
        text = data.decode("utf-8")
    except UnicodeDecodeError as exc:
        raise PackError(f"invalid UTF-8: {exc}") from exc
    if text.startswith("\ufeff"):
        raise PackError("UTF-8 BOM is not allowed")
    try:
        return json.loads(
            text,
            object_pairs_hook=_no_dupes,
            parse_constant=_bad_const,
            parse_float=_bad_float,
        )
    except json.JSONDecodeError as exc:
        raise PackError(f"invalid JSON: {exc}") from exc


def dump_json(obj: Any) -> str:
    return json.dumps(obj, indent=2, sort_keys=True, ensure_ascii=False) + "\n"


def _jcs_string(s: str) -> str:
    out = ['"']
    for ch in s:
        o = ord(ch)
        if ch == '"':
            out.append('\\"')
        elif ch == "\\":
            out.append("\\\\")
        elif ch == "\b":
            out.append("\\b")
        elif ch == "\f":
            out.append("\\f")
        elif ch == "\n":
            out.append("\\n")
        elif ch == "\r":
            out.append("\\r")
        elif ch == "\t":
            out.append("\\t")
        elif o < 0x20:
            out.append("\\u%04x" % o)
        elif 0xD800 <= o <= 0xDFFF:
            raise PackError("lone surrogate in string")
        else:
            out.append(ch)
    out.append('"')
    return "".join(out)


def canonicalize(value: Any) -> bytes:
    """RFC 8785 (JCS) restricted to integers."""

    def enc(v: Any) -> str:
        if v is None:
            return "null"
        if v is True:
            return "true"
        if v is False:
            return "false"
        if isinstance(v, int):
            if abs(v) > 2**53 - 1:
                raise PackError("integer outside the I-JSON safe range")
            return str(v)
        if isinstance(v, float):
            raise PackError("floating point numbers are not allowed in signed documents")
        if isinstance(v, str):
            return _jcs_string(v)
        if isinstance(v, list):
            return "[" + ",".join(enc(i) for i in v) + "]"
        if isinstance(v, dict):
            keys = sorted(v.keys(), key=lambda k: k.encode("utf-16-be"))
            return "{" + ",".join(_jcs_string(k) + ":" + enc(v[k]) for k in keys) + "}"
        raise PackError(f"unsupported type {type(v)}")

    return enc(value).encode("utf-8")


# Ed25519 (RFC 8032 section 6, pure Python)
_P = 2**255 - 19
_Q = 2**252 + 27742317777372353535851937790883648493
_D = -121665 * pow(121666, _P - 2, _P) % _P
_SQRT_M1 = pow(2, (_P - 1) // 4, _P)


def _inv(x: int) -> int:
    return pow(x, _P - 2, _P)


def _recover_x(y: int, sign: int) -> int | None:
    if y >= _P:
        return None
    x2 = (y * y - 1) * _inv(_D * y * y + 1) % _P
    if x2 == 0:
        return None if sign else 0
    x = pow(x2, (_P + 3) // 8, _P)
    if (x * x - x2) % _P != 0:
        x = x * _SQRT_M1 % _P
    if (x * x - x2) % _P != 0:
        return None
    if (x & 1) != sign:
        x = _P - x
    return x


_GY = 4 * _inv(5) % _P
_GX = _recover_x(_GY, 0)
_G = (_GX, _GY, 1, _GX * _GY % _P)


def _add(P, Q):
    A = (P[1] - P[0]) * (Q[1] - Q[0]) % _P
    B = (P[1] + P[0]) * (Q[1] + Q[0]) % _P
    C = 2 * P[3] * Q[3] * _D % _P
    D = 2 * P[2] * Q[2] % _P
    E, F, G, H = B - A, D - C, D + C, B + A
    return (E * F % _P, G * H % _P, F * G % _P, E * H % _P)


def _mul(s: int, P):
    Q = (0, 1, 1, 0)
    while s > 0:
        if s & 1:
            Q = _add(Q, P)
        P = _add(P, P)
        s >>= 1
    return Q


def _equal(P, Q) -> bool:
    return (P[0] * Q[2] - Q[0] * P[2]) % _P == 0 and (P[1] * Q[2] - Q[1] * P[2]) % _P == 0


def _compress(P) -> bytes:
    zinv = _inv(P[2])
    x, y = P[0] * zinv % _P, P[1] * zinv % _P
    return int.to_bytes(y | ((x & 1) << 255), 32, "little")


def _decompress(s: bytes):
    if len(s) != 32:
        return None
    y = int.from_bytes(s, "little")
    sign = y >> 255
    y &= (1 << 255) - 1
    x = _recover_x(y, sign)
    if x is None:
        return None
    return (x, y, 1, x * y % _P)


def _sha512_modq(s: bytes) -> int:
    return int.from_bytes(hashlib.sha512(s).digest(), "little") % _Q


def _expand(seed: bytes):
    h = hashlib.sha512(seed).digest()
    a = int.from_bytes(h[:32], "little")
    a &= (1 << 254) - 8
    a |= 1 << 254
    return a, h[32:]


def ed25519_public_key(seed: bytes) -> bytes:
    a, _ = _expand(seed)
    return _compress(_mul(a, _G))


def ed25519_sign(seed: bytes, msg: bytes) -> bytes:
    a, prefix = _expand(seed)
    A = _compress(_mul(a, _G))
    r = _sha512_modq(prefix + msg)
    Rs = _compress(_mul(r, _G))
    h = _sha512_modq(Rs + A + msg)
    s = (r + h * a) % _Q
    return Rs + int.to_bytes(s, 32, "little")


def ed25519_verify(public: bytes, msg: bytes, signature: bytes) -> bool:
    if len(public) != 32 or len(signature) != 64:
        return False
    A = _decompress(public)
    if A is None:
        return False
    R = _decompress(signature[:32])
    if R is None:
        return False
    s = int.from_bytes(signature[32:], "little")
    if s >= _Q:
        return False
    h = _sha512_modq(signature[:32] + public + msg)
    return _equal(_mul(s, _G), _add(R, _mul(h, A)))


def compute_key_id(public: bytes) -> str:
    return "sha256:" + hashlib.sha256(public).hexdigest()


def utc_now_rfc3339() -> str:
    return datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def collect_files(src_dir: Path) -> dict[str, bytes]:
    if not src_dir.is_dir():
        raise PackError(f"staging directory does not exist: {src_dir}")
    files: dict[str, bytes] = {}
    for path in sorted(src_dir.rglob("*")):
        if not path.is_file():
            continue
        rel = path.relative_to(src_dir).as_posix()
        if rel in ("hashes.json", "signature.json"):
            continue
        if not _PATH_RE.search(rel):
            raise PackError(f"unsafe relative path in staging dir: {rel!r}")
        files[rel] = path.read_bytes()
    if "manifest.json" not in files:
        raise PackError("staging directory must contain manifest.json")
    return files


def read_seed(seed_env: str | None, seed_file: Path | None) -> bytes | None:
    if seed_env and seed_file:
        raise PackError("specify at most one of --seed-env or --seed-file")
    raw_hex: str | None = None
    if seed_env:
        raw_hex = os.environ.get(seed_env)
        if not raw_hex:
            raise PackError(f"environment variable {seed_env!r} is not set or empty")
    elif seed_file:
        raw_hex = seed_file.read_text(encoding="utf-8").strip()
    if raw_hex is None:
        return None
    raw_hex = raw_hex.strip()
    try:
        seed = bytes.fromhex(raw_hex)
    except ValueError as exc:
        raise PackError(f"signing seed must be 64 hex chars: {exc}") from exc
    if len(seed) != 32:
        raise PackError(f"signing seed must be 32 bytes (64 hex chars), got {len(seed)} bytes")
    return seed


def pack(
    src_dir: Path,
    output_path: Path,
    *,
    seed: bytes | None = None,
    signed_at: str | None = None,
) -> dict[str, Any]:
    files = collect_files(src_dir)
    manifest = strict_loads(files["manifest.json"])
    if not isinstance(manifest, dict):
        raise PackError("manifest.json must be a JSON object")
    api = manifest.get("apiVersion")
    if api not in (1, 2):
        raise PackError(f"unsupported manifest apiVersion: {api!r}")
    for req in ("id", "name", "version"):
        if not isinstance(manifest.get(req), str) or not manifest[req]:
            raise PackError(f"manifest.json missing non-empty string {req!r}")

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
    files["hashes.json"] = dump_json(hashes_obj).encode("utf-8")

    sig_status = "unsigned"
    if seed is not None:
        pub = ed25519_public_key(seed)
        kid = compute_key_id(pub)
        ts = signed_at or utc_now_rfc3339()
        doc = {"hashes": hashes_obj, "keyId": kid, "manifest": manifest, "signedAt": ts}
        msg = SIGNING_DOMAIN + canonicalize(doc)
        sig = ed25519_sign(seed, msg)
        if not ed25519_verify(pub, msg, sig):
            raise PackError("internal error: generated Ed25519 signature failed self-verification")
        sig_obj = {
            "algorithm": "ed25519",
            "keyId": kid,
            "publicKey": base64.b64encode(pub).decode("ascii"),
            "schemaVersion": 1,
            "signature": base64.b64encode(sig).decode("ascii"),
            "signedAt": ts,
        }
        files["signature.json"] = dump_json(sig_obj).encode("utf-8")
        sig_status = "signed"

    output_path.parent.mkdir(parents=True, exist_ok=True)
    with zipfile.ZipFile(output_path, "w", zipfile.ZIP_STORED) as zf:
        for rel in sorted(files):
            zi = zipfile.ZipInfo(rel, date_time=(1980, 1, 1, 0, 0, 0))
            zi.filename = rel
            zi.compress_type = zipfile.ZIP_STORED
            zi.create_system = 3
            zi.external_attr = 0o100644 << 16
            zf.writestr(zi, files[rel])

    raw = output_path.read_bytes()
    return {
        "id": manifest["id"],
        "version": manifest["version"],
        "size": len(raw),
        "sha256": hashlib.sha256(raw).hexdigest(),
        "signatureStatus": sig_status,
    }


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
        f"(id={res['id']}, version={res['version']}, "
        f"size={res['size']}, sha256={res['sha256']}, signatureStatus={res['signatureStatus']})"
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
