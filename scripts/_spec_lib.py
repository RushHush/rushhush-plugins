#!/usr/bin/env python3
"""Shared pure-stdlib Plugin V2 helpers for rushhush-plugins.

Algorithms match RushHush/rushhush-docs specs/plugin-package-and-registry.md
and scripts/validate_plugin_specs.py (strict JSON, RFC 8785 JCS integer subset,
RFC 8032 strict Ed25519, draft 2020-12 JSON Schema subset, safe ZIP checks).
"""
from __future__ import annotations

import base64
import datetime
import hashlib
import io
import json
import re
import zipfile
from pathlib import Path
from typing import Any

REPO_ROOT = Path(__file__).resolve().parent.parent
SCHEMA_DIR = REPO_ROOT / "schemas"
KEYS_DIR = REPO_ROOT / "keys"
PLUGINS_DIR = REPO_ROOT / "plugins"
SOURCES_DIR = REPO_ROOT / "sources"
INDEX_PATH = REPO_ROOT / "index.json"

REGISTRY_NAME = "RushHush Official Plugins"
REGISTRY_HOMEPAGE = "https://rushhush.github.io/rushhush-plugins/"

SCHEMA_FILES = {
    "manifest-v2": "plugin-manifest-v2.schema.json",
    "manifest-v1": "plugin-manifest-v1.schema.json",
    "hashes": "plugin-hashes.schema.json",
    "signature": "plugin-signature.schema.json",
    "registry-index": "plugin-registry-index.schema.json",
}

SIGNING_DOMAIN = b"RushHush-Plugin-Signature-v1\n"
SPEC_TEST_KEY_ID = "sha256:b8fb78af3ff9f41a5e9cf6c4ade3f2ea4bb5ec7e1d8df3cd59571c6781a13227"

MAX_PACKAGE_BYTES = 128 * 1024 * 1024
MAX_UNCOMPRESSED_BYTES = 256 * 1024 * 1024
MAX_ENTRIES = 4096
MAX_JSON_BYTES = 1024 * 1024
MAX_RATIO = 100
RATIO_FLOOR = 1024 * 1024


class SpecError(Exception):
    pass


class PluginError(Exception):
    def __init__(self, code: str, detail: str = ""):
        super().__init__(f"{code}: {detail}" if detail else code)
        self.code = code


def _no_dupes(pairs: list[tuple[str, Any]]) -> dict[str, Any]:
    out: dict[str, Any] = {}
    for k, v in pairs:
        if k in out:
            raise SpecError(f"duplicate JSON key {k!r}")
        out[k] = v
    return out


def _bad_const(name: str) -> Any:
    raise SpecError(f"non-finite number {name} is not allowed")


def _bad_float(text: str) -> Any:
    raise SpecError(f"floating point number {text} is not allowed in plugin metadata")


def strict_loads(data: bytes | str, *, allow_float: bool = False) -> Any:
    if isinstance(data, bytes):
        try:
            text = data.decode("utf-8")
        except UnicodeDecodeError as exc:
            raise SpecError(f"invalid UTF-8: {exc}") from exc
    else:
        text = data
    if text.startswith("\ufeff"):
        raise SpecError("UTF-8 BOM is not allowed")
    try:
        return json.loads(
            text,
            object_pairs_hook=_no_dupes,
            parse_constant=_bad_const,
            parse_float=None if allow_float else _bad_float,
        )
    except json.JSONDecodeError as exc:
        raise SpecError(f"invalid JSON: {exc}") from exc


def load_json(path: Path, *, allow_float: bool = False) -> Any:
    return strict_loads(path.read_bytes(), allow_float=allow_float)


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
            raise SpecError("lone surrogate in string")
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
                raise SpecError("integer outside the I-JSON safe range")
            return str(v)
        if isinstance(v, float):
            raise SpecError("floating point numbers are not allowed in signed documents")
        if isinstance(v, str):
            return _jcs_string(v)
        if isinstance(v, list):
            return "[" + ",".join(enc(i) for i in v) + "]"
        if isinstance(v, dict):
            keys = sorted(v.keys(), key=lambda k: k.encode("utf-16-be"))
            return "{" + ",".join(_jcs_string(k) + ":" + enc(v[k]) for k in keys) + "}"
        raise SpecError(f"unsupported type {type(v)}")

    return enc(value).encode("utf-8")


# --------------------------------------------------------------------------- #
# Ed25519 (RFC 8032 section 6 reference algorithm, pure Python)
# --------------------------------------------------------------------------- #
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


def signing_message(manifest: Any, hashes: Any, kid: str, signed_at: str) -> bytes:
    doc = {"hashes": hashes, "keyId": kid, "manifest": manifest, "signedAt": signed_at}
    return SIGNING_DOMAIN + canonicalize(doc)


def utc_now_rfc3339() -> str:
    return datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


# --------------------------------------------------------------------------- #
# Minimal JSON Schema (draft 2020-12 subset) validator
# --------------------------------------------------------------------------- #
_DATE_TIME = re.compile(r"^\d{4}-\d{2}-\d{2}[Tt]\d{2}:\d{2}:\d{2}(\.\d+)?([Zz]|[+-]\d{2}:\d{2})$")
_PATH_RE = re.compile(
    r"^(?![A-Za-z]:)(?!/)(?!.*\\)(?!.*(?:^|/)\.\.?(?:/|$))(?!.*//)[^\u0000-\u001F]{1,240}\Z"
)
_UTC_TS_RE = re.compile(r"^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z\Z")
_KEY_ID_RE = re.compile(r"^sha256:[0-9a-f]{64}\Z")
_PUBKEY_RE = re.compile(r"^[A-Za-z0-9+/]{43}=\Z")


def _compile(pattern: str):
    if pattern.endswith("$") and not pattern.endswith("\\$"):
        pattern = pattern[:-1] + r"\Z"
    return re.compile(pattern)


def _jeq(a: Any, b: Any) -> bool:
    if isinstance(a, bool) or isinstance(b, bool):
        return isinstance(a, bool) and isinstance(b, bool) and a == b
    if isinstance(a, (int, float)) and isinstance(b, (int, float)):
        return a == b
    if type(a) is not type(b):
        return False
    if isinstance(a, list):
        return len(a) == len(b) and all(_jeq(x, y) for x, y in zip(a, b))
    if isinstance(a, dict):
        return a.keys() == b.keys() and all(_jeq(a[k], b[k]) for k in a)
    return a == b


def _type_ok(inst: Any, t: str) -> bool:
    if t == "object":
        return isinstance(inst, dict)
    if t == "array":
        return isinstance(inst, list)
    if t == "string":
        return isinstance(inst, str)
    if t == "boolean":
        return isinstance(inst, bool)
    if t == "null":
        return inst is None
    if t == "integer":
        return (isinstance(inst, int) and not isinstance(inst, bool)) or (
            isinstance(inst, float) and inst.is_integer()
        )
    if t == "number":
        return isinstance(inst, (int, float)) and not isinstance(inst, bool)
    raise SpecError(f"unknown type {t}")


def _resolve(ref: str, root: dict[str, Any]) -> Any:
    if not ref.startswith("#/"):
        raise SpecError(f"only local $ref supported: {ref}")
    node: Any = root
    for part in ref[2:].split("/"):
        node = node[part.replace("~1", "/").replace("~0", "~")]
    return node


def validate(inst: Any, schema: Any, root: dict[str, Any], path: str = "$") -> list[str]:
    if schema is True:
        return []
    if schema is False:
        return [f"{path}: schema is false"]
    errs: list[str] = []
    if "$ref" in schema:
        errs += validate(inst, _resolve(schema["$ref"], root), root, path)
    if "type" in schema:
        types = schema["type"] if isinstance(schema["type"], list) else [schema["type"]]
        if not any(_type_ok(inst, t) for t in types):
            return errs + [f"{path}: expected type {types}"]
    if "const" in schema and not _jeq(inst, schema["const"]):
        errs.append(f"{path}: expected const {schema['const']!r}")
    if "enum" in schema and not any(_jeq(inst, e) for e in schema["enum"]):
        errs.append(f"{path}: {inst!r} not in enum {schema['enum']}")

    if isinstance(inst, str):
        if "minLength" in schema and len(inst) < schema["minLength"]:
            errs.append(f"{path}: shorter than {schema['minLength']}")
        if "maxLength" in schema and len(inst) > schema["maxLength"]:
            errs.append(f"{path}: longer than {schema['maxLength']}")
        if "pattern" in schema and not _compile(schema["pattern"]).search(inst):
            errs.append(f"{path}: {inst!r} does not match {schema['pattern']}")
        if schema.get("format") == "date-time":
            ok = bool(_DATE_TIME.match(inst))
            if ok:
                try:
                    datetime.datetime.fromisoformat(inst.upper().replace("Z", "+00:00"))
                except ValueError:
                    ok = False
            if not ok:
                errs.append(f"{path}: invalid date-time {inst!r}")

    if isinstance(inst, (int, float)) and not isinstance(inst, bool):
        if "minimum" in schema and inst < schema["minimum"]:
            errs.append(f"{path}: below minimum {schema['minimum']}")
        if "maximum" in schema and inst > schema["maximum"]:
            errs.append(f"{path}: above maximum {schema['maximum']}")

    if isinstance(inst, list):
        if "minItems" in schema and len(inst) < schema["minItems"]:
            errs.append(f"{path}: fewer than {schema['minItems']} items")
        if "maxItems" in schema and len(inst) > schema["maxItems"]:
            errs.append(f"{path}: more than {schema['maxItems']} items")
        if schema.get("uniqueItems"):
            seen = [json.dumps(i, sort_keys=True) for i in inst]
            if len(set(seen)) != len(seen):
                errs.append(f"{path}: items are not unique")
        if "items" in schema:
            for i, item in enumerate(inst):
                errs += validate(item, schema["items"], root, f"{path}[{i}]")

    if isinstance(inst, dict):
        if "minProperties" in schema and len(inst) < schema["minProperties"]:
            errs.append(f"{path}: fewer than {schema['minProperties']} properties")
        if "maxProperties" in schema and len(inst) > schema["maxProperties"]:
            errs.append(f"{path}: more than {schema['maxProperties']} properties")
        for req in schema.get("required", []):
            if req not in inst:
                errs.append(f"{path}: missing required property {req!r}")
        props = schema.get("properties", {})
        pats = schema.get("patternProperties", {})
        for key, val in inst.items():
            matched = False
            if key in props:
                matched = True
                errs += validate(val, props[key], root, f"{path}.{key}")
            for pat, sub in pats.items():
                if _compile(pat).search(key):
                    matched = True
                    errs += validate(val, sub, root, f"{path}.{key}")
            if not matched and "additionalProperties" in schema:
                ap = schema["additionalProperties"]
                if ap is False:
                    errs.append(f"{path}: additional property {key!r} not allowed")
                elif ap is not True:
                    errs += validate(val, ap, root, f"{path}.{key}")
        if "propertyNames" in schema:
            for key in inst:
                errs += validate(key, schema["propertyNames"], root, f"{path}<{key}>")

    if "allOf" in schema:
        for sub in schema["allOf"]:
            errs += validate(inst, sub, root, path)
    if "anyOf" in schema and not any(not validate(inst, s, root, path) for s in schema["anyOf"]):
        errs.append(f"{path}: does not match anyOf")
    if "oneOf" in schema and sum(1 for s in schema["oneOf"] if not validate(inst, s, root, path)) != 1:
        errs.append(f"{path}: does not match exactly one of oneOf")
    if "not" in schema and not validate(inst, schema["not"], root, path):
        errs.append(f"{path}: matches a forbidden 'not' schema")
    if "if" in schema:
        if not validate(inst, schema["if"], root, path):
            if "then" in schema:
                errs += validate(inst, schema["then"], root, path)
        elif "else" in schema:
            errs += validate(inst, schema["else"], root, path)
    return errs


def load_schemas(schema_dir: Path = SCHEMA_DIR) -> dict[str, dict[str, Any]]:
    out: dict[str, dict[str, Any]] = {}
    for name, fname in SCHEMA_FILES.items():
        path = schema_dir / fname
        if not path.is_file():
            raise SpecError(f"missing schema file: {path}")
        out[name] = load_json(path, allow_float=True)
    return out


def parse_semver(v: str):
    m = re.match(r"^(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$", v)
    if not m:
        raise ValueError(f"invalid semver: {v!r}")
    pre = m.group(4)
    pre_key = (1,) if pre is None else (
        0,
        tuple((0, int(i), "") if i.isdigit() else (1, 0, i) for i in pre.split(".")),
    )
    return (int(m.group(1)), int(m.group(2)), int(m.group(3)), pre_key)


def normalize_manifest(m: dict[str, Any]) -> dict[str, Any]:
    if m.get("apiVersion") != 1:
        return m
    n: dict[str, Any] = {
        "id": m["id"],
        "name": m["name"],
        "version": m["version"],
        "apiVersion": 2,
        "kind": "sidecar",
        "platforms": ["desktop"],
        "entrypoints": m["entrypoints"],
    }
    for key in ("capabilities", "permissions", "autoStart"):
        if key in m:
            n[key] = m[key]
    slots = m.get("uiSlots", [])
    n["ui"] = {"mode": "declarative", "slots": slots} if slots else {"mode": "none"}
    if "sha256" in m:
        n["x-legacy-sha256"] = m["sha256"]
    return n


def load_key_files(keys_dir: Path = KEYS_DIR) -> tuple[dict[str, bytes], frozenset[str], list[dict[str, Any]]]:
    """Load keys/official.json and keys/revoked.json.

    Returns (trusted_keys_map, revoked_key_ids, signing_keys_for_index).
    """
    official_doc = load_json(keys_dir / "official.json")
    revoked_doc = load_json(keys_dir / "revoked.json")

    if not isinstance(official_doc, dict) or official_doc.get("schemaVersion") != 1:
        raise SpecError("keys/official.json must have schemaVersion: 1")
    if not isinstance(official_doc.get("keys"), list):
        raise SpecError("keys/official.json must contain a 'keys' array")

    if not isinstance(revoked_doc, dict) or revoked_doc.get("schemaVersion") != 1:
        raise SpecError("keys/revoked.json must have schemaVersion: 1")
    if not isinstance(revoked_doc.get("revoked"), list):
        raise SpecError("keys/revoked.json must contain a 'revoked' array")

    revoked_ids: set[str] = set()
    signing_keys: list[dict[str, Any]] = []
    seen_ids: set[str] = set()

    for idx, entry in enumerate(revoked_doc["revoked"]):
        if isinstance(entry, str):
            kid = entry
        elif isinstance(entry, dict) and isinstance(entry.get("keyId"), str):
            kid = entry["keyId"]
        else:
            raise SpecError(f"keys/revoked.json revoked[{idx}] must be a keyId string or object with keyId")
        if not _KEY_ID_RE.search(kid):
            raise SpecError(f"keys/revoked.json revoked[{idx}] invalid keyId {kid!r}")
        revoked_ids.add(kid)

    trusted: dict[str, bytes] = {}
    for idx, entry in enumerate(official_doc["keys"]):
        if not isinstance(entry, dict):
            raise SpecError(f"keys/official.json keys[{idx}] must be an object")
        for req in ("keyId", "publicKey", "status"):
            if req not in entry:
                raise SpecError(f"keys/official.json keys[{idx}] missing {req!r}")
        kid = entry["keyId"]
        pub_b64 = entry["publicKey"]
        status = entry["status"]
        if not isinstance(kid, str) or not _KEY_ID_RE.search(kid):
            raise SpecError(f"keys/official.json keys[{idx}] invalid keyId {kid!r}")
        if kid == SPEC_TEST_KEY_ID:
            raise SpecError("spec fixture test key MUST NEVER be added to keys/official.json")
        if kid in seen_ids:
            raise SpecError(f"keys/official.json duplicate keyId {kid!r}")
        seen_ids.add(kid)
        if not isinstance(pub_b64, str) or not _PUBKEY_RE.search(pub_b64):
            raise SpecError(f"keys/official.json keys[{idx}] invalid publicKey")
        try:
            pub = base64.b64decode(pub_b64, validate=True)
        except Exception as exc:
            raise SpecError(f"keys/official.json keys[{idx}] bad base64: {exc}") from exc
        if len(pub) != 32 or compute_key_id(pub) != kid:
            raise SpecError(f"keys/official.json keys[{idx}] keyId does not match publicKey")
        if status not in ("active", "revoked"):
            raise SpecError(f"keys/official.json keys[{idx}] invalid status {status!r}")
        if "revokedAt" in entry and (not isinstance(entry["revokedAt"], str) or not _UTC_TS_RE.search(entry["revokedAt"])):
            raise SpecError(f"keys/official.json keys[{idx}] invalid revokedAt")
        if status == "revoked" or kid in revoked_ids:
            revoked_ids.add(kid)
            sk = dict(entry)
            sk["status"] = "revoked"
            signing_keys.append(sk)
        else:
            trusted[kid] = pub
            signing_keys.append(dict(entry))

    signing_keys.sort(key=lambda k: k["keyId"])
    return trusted, frozenset(revoked_ids), signing_keys


def verify_package(
    data: bytes,
    schemas: dict[str, dict[str, Any]],
    *,
    trusted_keys: dict[str, bytes],
    revoked_keys: frozenset[str] = frozenset(),
    dev_mode: bool = False,
) -> dict[str, Any]:
    """Verify a .rhplugin archive per spec §4.5 (registry-side, target-independent)."""
    if len(data) > MAX_PACKAGE_BYTES:
        raise PluginError("PLUGIN_PACKAGE_TOO_LARGE", "package exceeds 128 MiB")
    try:
        zf = zipfile.ZipFile(io.BytesIO(data))
    except zipfile.BadZipFile as exc:
        raise PluginError("PLUGIN_PACKAGE_INVALID", str(exc)) from exc

    infos = zf.infolist()
    if len(infos) > MAX_ENTRIES:
        raise PluginError("PLUGIN_PACKAGE_TOO_LARGE", "too many entries")

    names: dict[str, zipfile.ZipInfo] = {}
    folded: set[str] = set()
    total = 0
    for info in infos:
        name = info.filename
        is_dir = name.endswith("/")
        bare = name[:-1] if is_dir else name
        if not _PATH_RE.search(bare):
            raise PluginError("PLUGIN_PACKAGE_UNSAFE_PATH", repr(name))
        if (info.external_attr >> 16) & 0o170000 == 0o120000:
            raise PluginError("PLUGIN_PACKAGE_UNSAFE_PATH", f"symlink {name!r}")
        if info.flag_bits & 0x1:
            raise PluginError("PLUGIN_PACKAGE_INVALID", "encrypted entry")
        if info.compress_type not in (zipfile.ZIP_STORED, zipfile.ZIP_DEFLATED):
            raise PluginError("PLUGIN_PACKAGE_INVALID", "unsupported compression method")
        key = bare.casefold()
        if key in folded:
            raise PluginError("PLUGIN_PACKAGE_UNSAFE_PATH", f"duplicate/case-colliding entry {name!r}")
        folded.add(key)
        if is_dir:
            continue
        names[bare] = info
        total += info.file_size
        if info.file_size > MAX_UNCOMPRESSED_BYTES or total > MAX_UNCOMPRESSED_BYTES:
            raise PluginError("PLUGIN_PACKAGE_TOO_LARGE", "uncompressed size limit")
        if info.file_size >= RATIO_FLOOR and info.compress_size and info.file_size / info.compress_size > MAX_RATIO:
            raise PluginError("PLUGIN_PACKAGE_TOO_LARGE", f"compression ratio of {name!r}")

    for required in ("manifest.json", "hashes.json"):
        if required not in names:
            raise PluginError("PLUGIN_PACKAGE_INVALID", f"missing {required}")

    def read_json(entry_name: str, code: str) -> Any:
        info = names[entry_name]
        if info.file_size > MAX_JSON_BYTES:
            raise PluginError(code, f"{entry_name} larger than 1 MiB")
        try:
            return strict_loads(zf.read(info))
        except SpecError as exc:
            raise PluginError(code, f"{entry_name}: {exc}") from exc

    manifest = read_json("manifest.json", "PLUGIN_MANIFEST_INVALID")
    api = manifest.get("apiVersion") if isinstance(manifest, dict) else None
    if api not in (1, 2):
        raise PluginError("PLUGIN_API_VERSION_UNSUPPORTED", f"apiVersion={api!r}")
    merrs = validate(manifest, schemas["manifest-v2" if api == 2 else "manifest-v1"], schemas["manifest-v2" if api == 2 else "manifest-v1"])
    if merrs:
        raise PluginError("PLUGIN_MANIFEST_INVALID", "; ".join(merrs[:3]))
    nm = normalize_manifest(manifest)

    hashes = read_json("hashes.json", "PLUGIN_HASHES_INVALID")
    herrs = validate(hashes, schemas["hashes"], schemas["hashes"])
    if herrs:
        raise PluginError("PLUGIN_HASHES_INVALID", "; ".join(herrs[:3]))

    status = "unsigned"
    signer: str | None = None
    signed_at: str | None = None
    if "signature.json" not in names:
        if not dev_mode:
            raise PluginError("PLUGIN_SIGNATURE_MISSING", "missing signature.json")
    else:
        sig = read_json("signature.json", "PLUGIN_SIGNATURE_INVALID")
        serrs = validate(sig, schemas["signature"], schemas["signature"])
        if serrs:
            raise PluginError("PLUGIN_SIGNATURE_INVALID", "; ".join(serrs[:3]))
        pub = base64.b64decode(sig["publicKey"], validate=True)
        raw_sig = base64.b64decode(sig["signature"], validate=True)
        if len(pub) != 32 or len(raw_sig) != 64 or compute_key_id(pub) != sig["keyId"]:
            raise PluginError("PLUGIN_SIGNATURE_INVALID", "keyId/publicKey mismatch or bad length")
        if sig["keyId"] in revoked_keys:
            raise PluginError("PLUGIN_SIGNATURE_KEY_REVOKED", sig["keyId"])
        trusted = sig["keyId"] in trusted_keys and trusted_keys[sig["keyId"]] == pub
        if not trusted and not dev_mode:
            raise PluginError("PLUGIN_SIGNATURE_UNTRUSTED_KEY", sig["keyId"])
        msg = signing_message(manifest, hashes, sig["keyId"], sig["signedAt"])
        if not ed25519_verify(pub, msg, raw_sig):
            raise PluginError("PLUGIN_SIGNATURE_INVALID", "Ed25519 verification failed")
        status = "verified" if trusted else "untrusted"
        signer = sig["keyId"]
        signed_at = sig["signedAt"]

    expected = hashes["files"]
    actual = {n for n in names if n not in ("hashes.json", "signature.json")}
    if actual != set(expected):
        raise PluginError(
            "PLUGIN_FILE_SET_MISMATCH",
            f"extra={sorted(actual - set(expected))} missing={sorted(set(expected) - actual)}",
        )
    for fname in sorted(expected):
        info = names[fname]
        h = hashlib.sha256()
        sz = 0
        with zf.open(info) as fh:
            while chunk := fh.read(65536):
                sz += len(chunk)
                if sz > expected[fname]["size"]:
                    break
                h.update(chunk)
        if sz != expected[fname]["size"] or h.hexdigest() != expected[fname]["sha256"]:
            raise PluginError("PLUGIN_HASH_MISMATCH", fname)

    if nm["kind"] == "wasm":
        needed = [nm["entrypoint"]]
    elif nm["kind"] == "web-extension":
        needed = [nm["ui"]["entry"]]
    elif nm["kind"] == "sidecar":
        needed = list(nm["entrypoints"].values())
    else:
        raise PluginError("PLUGIN_MANIFEST_INVALID", f"unknown kind {nm['kind']!r}")
    for rel in needed:
        if rel not in expected:
            raise PluginError("PLUGIN_MANIFEST_INVALID", f"entry {rel!r} is not a packaged file")

    return {
        "rawManifest": manifest,
        "manifest": nm,
        "apiVersion": api,
        "signatureStatus": status,
        "keyId": signer,
        "signedAt": signed_at,
        "sha256": hashlib.sha256(data).hexdigest(),
        "size": len(data),
    }
