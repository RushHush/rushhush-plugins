#!/usr/bin/env python3
"""Multi-kind official plugin validator, discoverer, stager, and archive verifier.

Zero third-party dependencies (Python 3.11+ stdlib only). Reuses pack_plugin.py
for strict JSON loading and Ed25519 .rhplugin verification without ever touching
signing private keys or seeds.

Usage:
    python scripts/validate_plugins.py
    python scripts/validate_plugins.py validate [--sources-dir sources]
    python scripts/validate_plugins.py discover [--sources-dir sources] [--format json|github-output]
    python scripts/validate_plugins.py verify <archive.rhplugin> [--official | --expected-key-id ID --expected-public-key B64]
    python scripts/validate_plugins.py stage-sidecar <plugin_dir> <target> <cargo_target_dir> <staging_dir>
    python scripts/validate_plugins.py stage-go-sidecar <plugin_dir> <staging_dir> [--target <target> ...]
    python scripts/validate_plugins.py stage-wasm <plugin_dir> <cargo_target_dir> <staging_dir>
    python scripts/validate_plugins.py stage-web-extension <plugin_dir> <staging_dir>
"""
from __future__ import annotations

import argparse
import html.parser
import json
import os
import re
import shutil
import stat
import subprocess
import sys
import tomllib
from pathlib import Path
from typing import Any
from urllib.parse import unquote, urlsplit

sys.path.insert(0, str(Path(__file__).resolve().parent))
import pack_plugin  # noqa: E402

REPO_ROOT = Path(__file__).resolve().parent.parent

_V1_ID_RE = re.compile(r"^(?!.*\.\.)[A-Za-z0-9._-]{1,64}\Z")
_V2_ID_RE = re.compile(r"^(?!.*\.\.)[a-z0-9][a-z0-9._-]{0,63}\Z")
_SEMVER_RE = re.compile(
    r"^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?\Z"
)
_TARGET_KEY_RE = re.compile(r"^(windows|linux|macos)-(x86_64|aarch64)\Z")
_PACKAGE_PATH_RE = re.compile(
    r"^(?![A-Za-z]:)(?!/)(?!.*\\)(?!.*(?:^|/)\.\.?(?:/|$))(?!.*//)[^\u0000-\u001F]{1,240}\Z"
)
_CAPABILITY_RE = re.compile(r"^[a-z][a-z0-9]*(\.[a-z0-9_]+)+\Z")
_VENDOR_EXT_RE = re.compile(r"^x-[a-z0-9-]+\Z")
_HEX64_ANY_RE = re.compile(r"^[0-9A-Fa-f]{64}\Z")
_HTTPS_URL_RE = re.compile(r"^https://[^\s]+\Z")
_EXT_HTTP_RE = re.compile(r"https?://", re.IGNORECASE)
_SVG_NS_RE = re.compile(
    r"""xmlns(?::[A-Za-z0-9_-]+)?\s*=\s*["']http://www\.w3\.org/(?:2000/svg|1999/xlink)["']""",
    re.IGNORECASE,
)
_CSS_IMPORT_RE = re.compile(r"@import\s+(?:url\(\s*)?['\"]?([^'\")\s]+)", re.IGNORECASE)
_CSS_URL_RE = re.compile(r"url\(\s*['\"]?([^'\")\s]+)['\"]?\s*\)", re.IGNORECASE)

_ALLOWED_KINDS = frozenset({"sidecar", "wasm", "web-extension"})
_ALLOWED_PLATFORMS = frozenset({"server", "desktop", "web", "mobile"})
_ALLOWED_UI_MODES = frozenset({"none", "declarative", "canvas", "webview"})
_ALLOWED_UI_SLOTS = frozenset(
    {
        "SettingsPluginPanel",
        "VoiceDockAction",
        "OverlayBadge",
        "WorkspaceCustomTab",
        "ChannelContextMenu",
        "MemberContextMenu",
        "OverlayRow",
        "StandaloneWindow",
    }
)
_ALLOWED_PERMISSIONS = frozenset(
    {
        "voice.state",
        "channel.read",
        "message.read",
        "message.send",
        "storage.kv",
        "ui.slots",
        "net.http",
        "ipc.control",
        "net.local_loopback",
    }
)
_V2_KNOWN_KEYS = frozenset(
    {
        "id",
        "name",
        "version",
        "apiVersion",
        "kind",
        "platforms",
        "description",
        "author",
        "license",
        "homepage",
        "minDesktopVersion",
        "minServerVersion",
        "entrypoint",
        "entrypoints",
        "ui",
        "permissions",
        "capabilities",
        "fallback",
        "limits",
        "autoStart",
    }
)
_WEB_EXT_STATIC_SUFFIXES = frozenset({".html", ".htm", ".js", ".mjs", ".cjs", ".css", ".svg"})
_SKIP_DIR_NAMES = frozenset({"node_modules", "__pycache__", "tests"})
_SKIP_FILE_NAMES = frozenset({"manifest.json", "Cargo.toml", "Cargo.lock", "package.json", "package-lock.json"})
_GO_TARGET_MAP: dict[str, tuple[str, str]] = {
    "linux-x86_64": ("linux", "amd64"),
    "linux-aarch64": ("linux", "arm64"),
    "windows-x86_64": ("windows", "amd64"),
    "windows-aarch64": ("windows", "arm64"),
    "macos-x86_64": ("darwin", "amd64"),
    "macos-aarch64": ("darwin", "arm64"),
}


class ValidationError(Exception):
    pass


def _is_non_empty_str(v: Any, max_len: int | None = None) -> bool:
    return isinstance(v, str) and len(v) > 0 and (max_len is None or len(v) <= max_len)


def _check_safe_path(value: Any, label: str) -> str:
    if not isinstance(value, str) or not _PACKAGE_PATH_RE.search(value):
        raise ValidationError(f"{label} must be a safe relative POSIX path, got {value!r}")
    return value


def _check_unique_str_list(
    value: Any,
    label: str,
    *,
    allowed: frozenset[str] | None = None,
    pattern: re.Pattern[str] | None = None,
    min_items: int = 0,
    max_items: int = 32,
) -> list[str]:
    if not isinstance(value, list):
        raise ValidationError(f"{label} must be an array")
    if len(value) < min_items or len(value) > max_items:
        raise ValidationError(f"{label} length must be in [{min_items}, {max_items}]")
    seen: set[str] = set()
    for item in value:
        if not isinstance(item, str):
            raise ValidationError(f"{label} items must be strings, got {item!r}")
        if item in seen:
            raise ValidationError(f"{label} contains duplicate entry {item!r}")
        if allowed is not None and item not in allowed:
            raise ValidationError(f"{label} contains unsupported value {item!r}")
        if pattern is not None and not pattern.search(item):
            raise ValidationError(f"{label} contains invalid value {item!r}")
        seen.add(item)
    return value


def _load_manifest(plugin_dir: Path) -> dict[str, Any]:
    manifest_path = plugin_dir / "manifest.json"
    if manifest_path.is_symlink() or not manifest_path.is_file():
        raise ValidationError(f"missing manifest.json in {plugin_dir}")
    data = pack_plugin.strict_loads(manifest_path.read_bytes())
    if not isinstance(data, dict):
        raise ValidationError(f"{manifest_path}: manifest.json must be a JSON object")
    return data


def _validate_manifest_v1(manifest: dict[str, Any], ctx: str) -> str:
    pid = manifest.get("id")
    if not isinstance(pid, str) or not _V1_ID_RE.search(pid):
        raise ValidationError(f"{ctx}: invalid v1 plugin id {pid!r}")
    if not _is_non_empty_str(manifest.get("name")):
        raise ValidationError(f"{ctx}: missing non-empty 'name'")
    if not _is_non_empty_str(manifest.get("version"), 64):
        raise ValidationError(f"{ctx}: missing/invalid 'version'")
    kind = manifest.get("kind", "sidecar")
    if kind != "sidecar":
        raise ValidationError(f"{ctx}: apiVersion 1 only supports kind='sidecar', got {kind!r}")
    entrypoints = manifest.get("entrypoints")
    if not isinstance(entrypoints, dict) or not entrypoints:
        raise ValidationError(f"{ctx}: apiVersion 1 requires non-empty 'entrypoints' object")
    for target, rel in entrypoints.items():
        if not isinstance(target, str) or not target:
            raise ValidationError(f"{ctx}: invalid entrypoint target key {target!r}")
        _check_safe_path(rel, f"{ctx}: entrypoints[{target!r}]")
    if "sha256" in manifest:
        sha_map = manifest["sha256"]
        if not isinstance(sha_map, dict):
            raise ValidationError(f"{ctx}: 'sha256' must be an object")
        for k, v in sha_map.items():
            if not isinstance(v, str) or not _HEX64_ANY_RE.search(v):
                raise ValidationError(f"{ctx}: invalid sha256 digest for {k!r}")
    if "autoStart" in manifest and not isinstance(manifest["autoStart"], bool):
        raise ValidationError(f"{ctx}: 'autoStart' must be boolean")
    for arr_key in ("capabilities", "permissions", "uiSlots"):
        if arr_key in manifest:
            if not isinstance(manifest[arr_key], list) or not all(
                isinstance(x, str) for x in manifest[arr_key]
            ):
                raise ValidationError(f"{ctx}: {arr_key!r} must be an array of strings")
    return "sidecar"


def _validate_manifest_v2(manifest: dict[str, Any], ctx: str) -> str:
    for key in manifest:
        if key not in _V2_KNOWN_KEYS and not _VENDOR_EXT_RE.search(key):
            raise ValidationError(f"{ctx}: unknown top-level field {key!r}")

    pid = manifest.get("id")
    if not isinstance(pid, str) or not _V2_ID_RE.search(pid):
        raise ValidationError(f"{ctx}: invalid v2 plugin id {pid!r}")
    if not _is_non_empty_str(manifest.get("name"), 80):
        raise ValidationError(f"{ctx}: 'name' must be a non-empty string (<= 80 chars)")
    version = manifest.get("version")
    if not isinstance(version, str) or len(version) > 64 or not _SEMVER_RE.search(version):
        raise ValidationError(f"{ctx}: invalid semver 'version' {version!r}")

    kind = manifest.get("kind")
    if kind not in _ALLOWED_KINDS:
        raise ValidationError(f"{ctx}: unsupported 'kind' {kind!r}")

    platforms = _check_unique_str_list(
        manifest.get("platforms"),
        f"{ctx}: platforms",
        allowed=_ALLOWED_PLATFORMS,
        min_items=1,
        max_items=4,
    )

    if "description" in manifest and (
        not isinstance(manifest["description"], str) or len(manifest["description"]) > 1000
    ):
        raise ValidationError(f"{ctx}: 'description' must be a string (<= 1000 chars)")
    if "author" in manifest:
        author = manifest["author"]
        if not isinstance(author, dict) or not set(author.keys()).issubset({"name", "url"}):
            raise ValidationError(f"{ctx}: invalid 'author' object")
        if not _is_non_empty_str(author.get("name"), 80):
            raise ValidationError(f"{ctx}: author.name must be non-empty string (<= 80 chars)")
        if "url" in author and (
            not isinstance(author["url"], str)
            or len(author["url"]) > 512
            or not _HTTPS_URL_RE.search(author["url"])
        ):
            raise ValidationError(f"{ctx}: author.url must be an https:// URL")
    if "license" in manifest and not _is_non_empty_str(manifest["license"], 128):
        raise ValidationError(f"{ctx}: 'license' must be a non-empty string (<= 128 chars)")
    if "homepage" in manifest and (
        not isinstance(manifest["homepage"], str)
        or len(manifest["homepage"]) > 512
        or not _HTTPS_URL_RE.search(manifest["homepage"])
    ):
        raise ValidationError(f"{ctx}: 'homepage' must be an https:// URL")
    for ver_key in ("minDesktopVersion", "minServerVersion"):
        if ver_key in manifest:
            v = manifest[ver_key]
            if not isinstance(v, str) or len(v) > 64 or not _SEMVER_RE.search(v):
                raise ValidationError(f"{ctx}: invalid semver {ver_key!r}: {v!r}")
    if "permissions" in manifest:
        _check_unique_str_list(
            manifest["permissions"],
            f"{ctx}: permissions",
            allowed=_ALLOWED_PERMISSIONS,
            max_items=32,
        )
    if "capabilities" in manifest:
        _check_unique_str_list(
            manifest["capabilities"],
            f"{ctx}: capabilities",
            pattern=_CAPABILITY_RE,
            max_items=32,
        )
    if "autoStart" in manifest and not isinstance(manifest["autoStart"], bool):
        raise ValidationError(f"{ctx}: 'autoStart' must be boolean")

    if "fallback" in manifest:
        fb = manifest["fallback"]
        if not isinstance(fb, dict) or not set(fb.keys()).issubset({"missingBehavior", "degradeTo"}):
            raise ValidationError(f"{ctx}: invalid 'fallback' object")
        mb = fb.get("missingBehavior")
        if mb not in ("degrade", "disable", "block"):
            raise ValidationError(f"{ctx}: invalid fallback.missingBehavior {mb!r}")
        if mb == "degrade":
            if fb.get("degradeTo") != "sfu":
                raise ValidationError(f"{ctx}: fallback.degradeTo must be 'sfu' when degrading")
        elif "degradeTo" in fb:
            raise ValidationError(f"{ctx}: fallback.degradeTo is only allowed when missingBehavior='degrade'")

    if "limits" in manifest:
        limits = manifest["limits"]
        if not isinstance(limits, dict) or not set(limits.keys()).issubset({"maxMemoryMiB", "maxFuelPerCall"}):
            raise ValidationError(f"{ctx}: invalid 'limits' object")
        if "maxMemoryMiB" in limits:
            m = limits["maxMemoryMiB"]
            if not isinstance(m, int) or isinstance(m, bool) or not (1 <= m <= 512):
                raise ValidationError(f"{ctx}: limits.maxMemoryMiB must be int in [1, 512]")
        if "maxFuelPerCall" in limits:
            f = limits["maxFuelPerCall"]
            if not isinstance(f, int) or isinstance(f, bool) or not (1000 <= f <= 2**53 - 1):
                raise ValidationError(f"{ctx}: limits.maxFuelPerCall must be int in [1000, 2^53-1]")

    ui = manifest.get("ui")
    ui_mode: str | None = None
    if ui is not None:
        if not isinstance(ui, dict) or not set(ui.keys()).issubset({"mode", "entry", "slots"}):
            raise ValidationError(f"{ctx}: invalid 'ui' object")
        ui_mode = ui.get("mode")
        if ui_mode not in _ALLOWED_UI_MODES:
            raise ValidationError(f"{ctx}: invalid ui.mode {ui_mode!r}")
        if ui_mode == "webview":
            _check_safe_path(ui.get("entry"), f"{ctx}: ui.entry")
        elif "entry" in ui:
            raise ValidationError(f"{ctx}: ui.entry is only allowed when ui.mode='webview'")
        if "slots" in ui:
            _check_unique_str_list(
                ui["slots"], f"{ctx}: ui.slots", allowed=_ALLOWED_UI_SLOTS, max_items=16
            )

    if kind == "wasm":
        _check_safe_path(manifest.get("entrypoint"), f"{ctx}: entrypoint")
        if "entrypoints" in manifest:
            raise ValidationError(f"{ctx}: wasm plugins must not declare 'entrypoints'")
        if ui_mode == "webview":
            raise ValidationError(f"{ctx}: wasm plugins must not use ui.mode='webview'")
    elif kind == "web-extension":
        if ui is None or ui_mode != "webview":
            raise ValidationError(f"{ctx}: web-extension plugins require ui.mode='webview'")
        for forbidden in ("entrypoint", "entrypoints", "limits"):
            if forbidden in manifest:
                raise ValidationError(f"{ctx}: web-extension plugins must not declare {forbidden!r}")
        if any(p != "desktop" for p in platforms):
            raise ValidationError(f"{ctx}: web-extension plugins currently only support platforms=['desktop']")
    elif kind == "sidecar":
        entrypoints = manifest.get("entrypoints")
        if not isinstance(entrypoints, dict) or not entrypoints:
            raise ValidationError(f"{ctx}: sidecar plugins require non-empty 'entrypoints'")
        for target, rel in entrypoints.items():
            if not isinstance(target, str) or not _TARGET_KEY_RE.search(target):
                raise ValidationError(f"{ctx}: invalid sidecar target key {target!r}")
            _check_safe_path(rel, f"{ctx}: entrypoints[{target!r}]")
        for forbidden in ("entrypoint", "limits"):
            if forbidden in manifest:
                raise ValidationError(f"{ctx}: sidecar plugins must not declare {forbidden!r}")
        if any(p not in ("server", "desktop") for p in platforms):
            raise ValidationError(f"{ctx}: sidecar plugins only support server/desktop platforms")
        if ui_mode == "webview":
            raise ValidationError(f"{ctx}: sidecar plugins must not use ui.mode='webview'")

    return kind


def validate_manifest(manifest: dict[str, Any], plugin_dir: Path) -> str:
    ctx = plugin_dir.as_posix()
    api = manifest.get("apiVersion")
    if api == 1:
        kind = _validate_manifest_v1(manifest, ctx)
    elif api == 2:
        kind = _validate_manifest_v2(manifest, ctx)
    else:
        raise ValidationError(f"{ctx}: unsupported apiVersion {api!r} (expected 1 or 2)")
    if manifest["id"] != plugin_dir.name:
        raise ValidationError(
            f"{ctx}: manifest id {manifest['id']!r} must match directory name {plugin_dir.name!r}"
        )
    return kind


def _resolve_within(root: Path, rel: str, ctx: str) -> Path:
    _check_safe_path(rel, ctx)
    root_resolved = root.resolve()
    candidate = root / rel
    if candidate.is_symlink():
        raise ValidationError(f"{ctx}: symlink not allowed: {rel!r}")
    resolved = candidate.resolve()
    try:
        resolved.relative_to(root_resolved)
    except ValueError as exc:
        raise ValidationError(f"{ctx}: path escapes plugin directory: {rel!r}") from exc
    return resolved


def _iter_web_extension_files(plugin_dir: Path) -> list[Path]:
    """Yield runtime files of a web-extension plugin, excluding dev/meta artifacts."""
    result: list[Path] = []
    for dirpath, dirnames, filenames in os.walk(plugin_dir):
        dirnames[:] = sorted(
            d for d in dirnames if not d.startswith(".") and d not in _SKIP_DIR_NAMES
        )
        dp = Path(dirpath)
        for fname in sorted(filenames):
            if fname.startswith("."):
                continue
            fpath = dp / fname
            rel = fpath.relative_to(plugin_dir).as_posix()
            if rel in _SKIP_FILE_NAMES:
                continue
            if fpath.suffix.lower() == ".md":
                continue
            if fpath.is_symlink():
                raise ValidationError(f"{plugin_dir}: symlink not allowed in web-extension: {rel!r}")
            result.append(fpath)
    return result


def _is_external_or_unsafe_url(raw_url: str) -> str | None:
    s = raw_url.strip()
    if not s or s.startswith("#"):
        return None
    low = s.lower()
    if low.startswith("//"):
        return f"protocol-relative external URL {s!r}"
    for scheme in ("http:", "https:", "javascript:", "vbscript:", "data:", "blob:", "file:"):
        if low.startswith(scheme):
            return f"disallowed URL scheme in {s!r}"
    if "\\" in s:
        return f"backslash not allowed in URL {s!r}"
    return None


def _check_local_asset_ref(plugin_dir: Path, source_file: Path, raw_url: str, ctx: str) -> None:
    err = _is_external_or_unsafe_url(raw_url)
    if err:
        raise ValidationError(f"{ctx}: {err}")
    parsed = urlsplit(raw_url.strip())
    if parsed.scheme or parsed.netloc:
        raise ValidationError(f"{ctx}: disallowed external URL {raw_url!r}")
    path_part = unquote(parsed.path)
    if not path_part:
        return
    if path_part.startswith("/"):
        target_rel = path_part.lstrip("/")
        base_dir = plugin_dir
    else:
        target_rel = path_part
        base_dir = source_file.parent
    candidate = (base_dir / target_rel).resolve()
    try:
        candidate.relative_to(plugin_dir.resolve())
    except ValueError as exc:
        raise ValidationError(f"{ctx}: asset reference escapes plugin dir: {raw_url!r}") from exc
    if not candidate.is_file():
        raise ValidationError(f"{ctx}: missing referenced local asset {raw_url!r}")


class _HtmlSecurityScanner(html.parser.HTMLParser):
    _ASSET_ATTRS = frozenset(
        {"src", "href", "action", "formaction", "poster", "data", "xlink:href"}
    )

    def __init__(self, plugin_dir: Path, html_file: Path) -> None:
        super().__init__(convert_charrefs=True)
        self.plugin_dir = plugin_dir
        self.html_file = html_file
        self.errors: list[str] = []
        self._in_script = False
        self._script_has_src = False

    def _ctx(self) -> str:
        rel = self.html_file.relative_to(self.plugin_dir).as_posix()
        line, _ = self.getpos()
        return f"{self.plugin_dir.as_posix()}/{rel}:{line}"

    def handle_starttag(self, tag: str, attrs: list[tuple[str, str | None]]) -> None:
        t = tag.lower()
        attr_map: dict[str, str] = {}
        for k, v in attrs:
            kl = k.lower()
            val = v or ""
            attr_map[kl] = val
            if kl.startswith("on"):
                self.errors.append(f"{self._ctx()}: inline event handler {k!r} is forbidden")
            if kl in self._ASSET_ATTRS and val.strip():
                try:
                    _check_local_asset_ref(self.plugin_dir, self.html_file, val, self._ctx())
                except ValidationError as exc:
                    self.errors.append(str(exc))
            if kl == "style" and val:
                for m in _CSS_URL_RE.finditer(val):
                    try:
                        _check_local_asset_ref(
                            self.plugin_dir, self.html_file, m.group(1), self._ctx()
                        )
                    except ValidationError as exc:
                        self.errors.append(str(exc))

        if t == "script":
            src = attr_map.get("src", "").strip()
            if not src:
                self.errors.append(f"{self._ctx()}: inline <script> without src is forbidden")
            self._in_script = True
            self._script_has_src = bool(src)

    def handle_startendtag(self, tag: str, attrs: list[tuple[str, str | None]]) -> None:
        self.handle_starttag(tag, attrs)
        if tag.lower() == "script":
            self._in_script = False
            self._script_has_src = False

    def handle_data(self, data: str) -> None:
        if self._in_script and data.strip():
            kind = "body inside <script src>" if self._script_has_src else "inline <script> body"
            self.errors.append(f"{self._ctx()}: {kind} is forbidden")

    def handle_endtag(self, tag: str) -> None:
        if tag.lower() == "script":
            self._in_script = False
            self._script_has_src = False


def validate_web_extension_assets(plugin_dir: Path, manifest: dict[str, Any]) -> list[str]:
    ctx = plugin_dir.as_posix()
    ui_entry = manifest["ui"]["entry"]
    entry_path = _resolve_within(plugin_dir, ui_entry, f"{ctx}: ui.entry")
    if not entry_path.is_file():
        raise ValidationError(f"{ctx}: missing web-extension entrypoint {ui_entry!r}")

    files = _iter_web_extension_files(plugin_dir)
    rel_files = [f.relative_to(plugin_dir).as_posix() for f in files]
    if ui_entry not in rel_files:
        raise ValidationError(f"{ctx}: web-extension entrypoint {ui_entry!r} not in stageable files")

    for fpath in files:
        suffix = fpath.suffix.lower()
        if suffix not in _WEB_EXT_STATIC_SUFFIXES:
            continue
        rel = fpath.relative_to(plugin_dir).as_posix()
        file_ctx = f"{ctx}/{rel}"
        try:
            text = fpath.read_text(encoding="utf-8")
        except UnicodeDecodeError as exc:
            raise ValidationError(f"{file_ctx}: static asset must be valid UTF-8: {exc}") from exc

        sanitized = _SVG_NS_RE.sub("", text)
        if _EXT_HTTP_RE.search(sanitized):
            raise ValidationError(f"{file_ctx}: external http(s):// URL is forbidden in web-extension assets")

        if suffix in (".html", ".htm", ".svg"):
            scanner = _HtmlSecurityScanner(plugin_dir, fpath)
            scanner.feed(text)
            scanner.close()
            if scanner.errors:
                raise ValidationError("; ".join(scanner.errors))
        elif suffix == ".css":
            for m in _CSS_IMPORT_RE.finditer(text):
                _check_local_asset_ref(plugin_dir, fpath, m.group(1), file_ctx)
            for m in _CSS_URL_RE.finditer(text):
                _check_local_asset_ref(plugin_dir, fpath, m.group(1), file_ctx)

    return rel_files


def _load_cargo_toml(plugin_dir: Path) -> dict[str, Any]:
    cargo_path = plugin_dir / "Cargo.toml"
    if cargo_path.is_symlink() or not cargo_path.is_file():
        raise ValidationError(f"{plugin_dir.as_posix()}: missing Cargo.toml")
    with cargo_path.open("rb") as f:
        return tomllib.load(f)


def _is_workspace_member(plugin_dir: Path) -> bool:
    root_cargo = REPO_ROOT / "Cargo.toml"
    if not root_cargo.is_file():
        return False
    with root_cargo.open("rb") as f:
        root_data = tomllib.load(f)
    members = root_data.get("workspace", {}).get("members", [])
    try:
        rel = plugin_dir.resolve().relative_to(REPO_ROOT.resolve()).as_posix()
    except ValueError:
        return False
    return rel in members


def _resolve_cargo_artifact_name(cargo_data: dict[str, Any], kind: str) -> str:
    pkg_name = cargo_data.get("package", {}).get("name", "")
    if kind == "sidecar":
        bins = cargo_data.get("bin") or []
        if isinstance(bins, list) and bins and isinstance(bins[0], dict) and bins[0].get("name"):
            return str(bins[0]["name"])
        if not pkg_name:
            raise ValidationError("Cargo.toml missing package.name")
        return str(pkg_name)
    if kind == "wasm":
        lib = cargo_data.get("lib")
        if isinstance(lib, dict) and lib.get("name"):
            return str(lib["name"])
        if pkg_name:
            return str(pkg_name).replace("-", "_")
        raise ValidationError("wasm Cargo.toml missing package.name / lib.name")
    raise ValidationError(f"unsupported cargo kind: {kind}")


def _resolve_go_main_package(plugin_dir: Path) -> str:
    go_mod = plugin_dir / "go.mod"
    if go_mod.is_symlink() or not go_mod.is_file():
        raise ValidationError(f"{plugin_dir.as_posix()}: missing go.mod")
    root_main = plugin_dir / "main.go"
    if root_main.is_file() and not root_main.is_symlink():
        return "."
    cmd_dir = plugin_dir / "cmd"
    if cmd_dir.is_dir() and not cmd_dir.is_symlink():
        candidates = sorted(
            d
            for d in cmd_dir.iterdir()
            if d.is_dir()
            and not d.is_symlink()
            and (d / "main.go").is_file()
            and not (d / "main.go").is_symlink()
        )
        if len(candidates) == 1:
            return f"./cmd/{candidates[0].name}"
        if len(candidates) > 1:
            names = ", ".join(d.name for d in candidates)
            raise ValidationError(
                f"{plugin_dir.as_posix()}: ambiguous Go main packages under cmd/: {names}"
            )
    raise ValidationError(
        f"{plugin_dir.as_posix()}: Go sidecar must contain main.go or a single cmd/*/main.go package"
    )


def validate_and_inspect_plugin(plugin_dir: Path) -> dict[str, Any]:
    manifest = _load_manifest(plugin_dir)
    kind = validate_manifest(manifest, plugin_dir)
    try:
        rel_dir = plugin_dir.resolve().relative_to(REPO_ROOT.resolve()).as_posix()
    except ValueError:
        rel_dir = plugin_dir.as_posix()

    info: dict[str, Any] = {
        "id": manifest["id"],
        "version": manifest["version"],
        "apiVersion": manifest["apiVersion"],
        "kind": kind,
        "dir": rel_dir,
    }

    if kind == "sidecar":
        if (plugin_dir / "Cargo.toml").is_file():
            cargo_data = _load_cargo_toml(plugin_dir)
            info["bin"] = _resolve_cargo_artifact_name(cargo_data, "sidecar")
            info["entrypoints"] = manifest["entrypoints"]
            info["hasCargoToml"] = True
            info["hasGoMod"] = False
            info["isWorkspaceMember"] = _is_workspace_member(plugin_dir)
        elif (plugin_dir / "go.mod").is_file() and not (plugin_dir / "go.mod").is_symlink():
            for target in manifest["entrypoints"]:
                if target not in _GO_TARGET_MAP:
                    raise ValidationError(
                        f"{plugin_dir.as_posix()}: unsupported Go sidecar target {target!r}"
                    )
            info["entrypoints"] = manifest["entrypoints"]
            info["goPackage"] = _resolve_go_main_package(plugin_dir)
            info["hasCargoToml"] = False
            info["hasGoMod"] = True
            info["isWorkspaceMember"] = False
        else:
            raise ValidationError(f"{plugin_dir.as_posix()}: sidecar plugin missing Cargo.toml or go.mod")
    elif kind == "wasm":
        info["entrypoint"] = manifest["entrypoint"]
        cargo_path = plugin_dir / "Cargo.toml"
        if cargo_path.is_file():
            cargo_data = _load_cargo_toml(plugin_dir)
            info["hasCargoToml"] = True
            info["artifactName"] = _resolve_cargo_artifact_name(cargo_data, "wasm")
            info["packageName"] = str(cargo_data.get("package", {}).get("name", ""))
            info["hasOwnLockfile"] = (plugin_dir / "Cargo.lock").is_file()
            info["isWorkspaceMember"] = _is_workspace_member(plugin_dir)
        else:
            info["hasCargoToml"] = False
            entry_path = _resolve_within(
                plugin_dir, manifest["entrypoint"], f"{plugin_dir.as_posix()}: entrypoint"
            )
            if not entry_path.is_file():
                raise ValidationError(
                    f"{plugin_dir.as_posix()}: wasm plugin has neither Cargo.toml nor entrypoint {manifest['entrypoint']!r}"
                )
    elif kind == "web-extension":
        rel_files = validate_web_extension_assets(plugin_dir, manifest)
        info["uiEntry"] = manifest["ui"]["entry"]
        info["fileCount"] = len(rel_files)

    return info


def discover_plugins(sources_dir: Path) -> dict[str, list[dict[str, Any]]]:
    if not sources_dir.is_dir():
        raise ValidationError(f"sources directory does not exist: {sources_dir}")
    grouped: dict[str, list[dict[str, Any]]] = {
        "sidecar": [],
        "wasm": [],
        "web_extension": [],
    }
    seen_ids: set[str] = set()
    for entry in sorted(sources_dir.iterdir()):
        if not entry.is_dir() or entry.name.startswith("."):
            continue
        if not (entry / "manifest.json").exists():
            continue
        info = validate_and_inspect_plugin(entry)
        if info["id"] in seen_ids:
            raise ValidationError(f"duplicate plugin id {info['id']!r}")
        seen_ids.add(info["id"])
        bucket = "web_extension" if info["kind"] == "web-extension" else info["kind"]
        grouped[bucket].append(info)
    return grouped


def stage_sidecar(plugin_dir: Path, target: str, cargo_target_dir: Path, staging_dir: Path) -> None:
    manifest = _load_manifest(plugin_dir)
    kind = validate_manifest(manifest, plugin_dir)
    if kind != "sidecar":
        raise ValidationError(f"{plugin_dir}: expected sidecar plugin, got {kind!r}")
    if not (plugin_dir / "Cargo.toml").is_file() and (plugin_dir / "go.mod").is_file():
        raise ValidationError(f"{plugin_dir}: Go sidecar must be staged with stage-go-sidecar")
    entrypoints = manifest["entrypoints"]
    if target not in entrypoints:
        raise ValidationError(f"{plugin_dir}: target {target!r} not declared in entrypoints")
    bin_rel = _check_safe_path(entrypoints[target], f"{plugin_dir}: entrypoints[{target!r}]")
    src_bin = cargo_target_dir / "release" / bin_rel
    if not src_bin.is_file():
        raise ValidationError(f"built sidecar binary not found: {src_bin}")

    if staging_dir.exists():
        shutil.rmtree(staging_dir)
    staging_dir.mkdir(parents=True, exist_ok=True)
    shutil.copy2(plugin_dir / "manifest.json", staging_dir / "manifest.json")
    dst_bin = staging_dir / bin_rel
    dst_bin.parent.mkdir(parents=True, exist_ok=True)
    shutil.copy2(src_bin, dst_bin)
    if os.name != "nt":
        dst_bin.chmod(dst_bin.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)


def stage_go_sidecar(
    plugin_dir: Path, staging_dir: Path, *, targets: list[str] | None = None
) -> list[str]:
    manifest = _load_manifest(plugin_dir)
    kind = validate_manifest(manifest, plugin_dir)
    if kind != "sidecar":
        raise ValidationError(f"{plugin_dir}: expected sidecar plugin, got {kind!r}")
    go_pkg = _resolve_go_main_package(plugin_dir)
    entrypoints = manifest["entrypoints"]
    if targets:
        selected_targets: list[str] = []
        seen: set[str] = set()
        for t in targets:
            if t not in entrypoints:
                raise ValidationError(f"{plugin_dir}: target {t!r} not declared in entrypoints")
            if t not in seen:
                selected_targets.append(t)
                seen.add(t)
    else:
        selected_targets = sorted(entrypoints.keys())

    for target in selected_targets:
        if target not in _GO_TARGET_MAP:
            raise ValidationError(f"{plugin_dir}: unsupported Go sidecar target {target!r}")
        _check_safe_path(entrypoints[target], f"{plugin_dir}: entrypoints[{target!r}]")

    if staging_dir.exists():
        shutil.rmtree(staging_dir)
    staging_dir.mkdir(parents=True, exist_ok=True)
    staging_resolved = staging_dir.resolve()
    shutil.copy2(plugin_dir / "manifest.json", staging_dir / "manifest.json")

    for target in selected_targets:
        goos, goarch = _GO_TARGET_MAP[target]
        bin_rel = entrypoints[target]
        dst_bin = (staging_dir / bin_rel).resolve()
        try:
            dst_bin.relative_to(staging_resolved)
        except ValueError as exc:
            raise ValidationError(
                f"{plugin_dir}: entrypoints[{target!r}] escapes staging dir: {bin_rel!r}"
            ) from exc
        dst_bin.parent.mkdir(parents=True, exist_ok=True)
        env = os.environ.copy()
        env["GOOS"] = goos
        env["GOARCH"] = goarch
        env["CGO_ENABLED"] = "0"
        cmd = ["go", "build", "-trimpath", "-ldflags", "-s -w", "-o", str(dst_bin), go_pkg]
        print(f"[{manifest['id']}] {target} ({goos}/{goarch}): {' '.join(cmd)}", flush=True)
        proc = subprocess.run(cmd, cwd=plugin_dir, env=env)
        if proc.returncode != 0:
            raise ValidationError(
                f"{plugin_dir}: go build failed for target {target!r} (exit {proc.returncode})"
            )
        if not dst_bin.is_file() or dst_bin.stat().st_size == 0:
            raise ValidationError(f"{plugin_dir}: built Go binary missing or empty: {dst_bin}")
        if os.name != "nt":
            dst_bin.chmod(dst_bin.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)

    return selected_targets


def stage_wasm(plugin_dir: Path, cargo_target_dir: Path, staging_dir: Path) -> None:
    manifest = _load_manifest(plugin_dir)
    kind = validate_manifest(manifest, plugin_dir)
    if kind != "wasm":
        raise ValidationError(f"{plugin_dir}: expected wasm plugin, got {kind!r}")
    entry_rel = _check_safe_path(manifest["entrypoint"], f"{plugin_dir}: entrypoint")
    if (plugin_dir / "Cargo.toml").is_file():
        cargo_data = _load_cargo_toml(plugin_dir)
        artifact = _resolve_cargo_artifact_name(cargo_data, "wasm")
        src_wasm = cargo_target_dir / "wasm32-unknown-unknown" / "release" / f"{artifact}.wasm"
        if not src_wasm.is_file():
            alt_wasm = plugin_dir / "target" / "wasm32-unknown-unknown" / "release" / f"{artifact}.wasm"
            if alt_wasm.is_file():
                src_wasm = alt_wasm
    else:
        src_wasm = _resolve_within(plugin_dir, entry_rel, f"{plugin_dir}: entrypoint")
    if not src_wasm.is_file():
        raise ValidationError(f"built wasm artifact not found: {src_wasm}")

    if staging_dir.exists():
        shutil.rmtree(staging_dir)
    staging_dir.mkdir(parents=True, exist_ok=True)
    shutil.copy2(plugin_dir / "manifest.json", staging_dir / "manifest.json")
    dst_wasm = staging_dir / entry_rel
    dst_wasm.parent.mkdir(parents=True, exist_ok=True)
    shutil.copy2(src_wasm, dst_wasm)


def stage_web_extension(plugin_dir: Path, staging_dir: Path) -> None:
    manifest = _load_manifest(plugin_dir)
    kind = validate_manifest(manifest, plugin_dir)
    if kind != "web-extension":
        raise ValidationError(f"{plugin_dir}: expected web-extension plugin, got {kind!r}")
    rel_files = validate_web_extension_assets(plugin_dir, manifest)

    if staging_dir.exists():
        shutil.rmtree(staging_dir)
    staging_dir.mkdir(parents=True, exist_ok=True)
    shutil.copy2(plugin_dir / "manifest.json", staging_dir / "manifest.json")
    for rel in rel_files:
        dst = staging_dir / rel
        dst.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(plugin_dir / rel, dst)


def _write_github_output(grouped: dict[str, list[dict[str, Any]]]) -> None:
    rust_sidecars = [p for p in grouped["sidecar"] if p.get("hasCargoToml")]
    go_sidecars = [p for p in grouped["sidecar"] if p.get("hasGoMod")]
    lines = [
        f"sidecar_json={json.dumps(grouped['sidecar'], separators=(',', ':'))}",
        f"rust_sidecar_json={json.dumps(rust_sidecars, separators=(',', ':'))}",
        f"go_sidecar_json={json.dumps(go_sidecars, separators=(',', ':'))}",
        f"wasm_json={json.dumps(grouped['wasm'], separators=(',', ':'))}",
        f"web_extension_json={json.dumps(grouped['web_extension'], separators=(',', ':'))}",
        f"has_sidecar={'true' if grouped['sidecar'] else 'false'}",
        f"has_rust_sidecar={'true' if rust_sidecars else 'false'}",
        f"has_go_sidecar={'true' if go_sidecars else 'false'}",
        f"has_wasm={'true' if grouped['wasm'] else 'false'}",
        f"has_web_extension={'true' if grouped['web_extension'] else 'false'}",
    ]
    gh_out = os.environ.get("GITHUB_OUTPUT")
    if gh_out:
        with open(gh_out, "a", encoding="utf-8") as f:
            f.write("\n".join(lines) + "\n")
    print("\n".join(lines))


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Validate, discover, stage, and verify RushHush plugins.")
    sub = parser.add_subparsers(dest="command")

    p_val = sub.add_parser("validate", help="Validate all plugins under sources/.")
    p_val.add_argument("--sources-dir", type=Path, default=REPO_ROOT / "sources")

    p_disc = sub.add_parser("discover", help="Validate and output discovered plugins grouped by kind.")
    p_disc.add_argument("--sources-dir", type=Path, default=REPO_ROOT / "sources")
    p_disc.add_argument("--format", choices=("json", "github-output"), default="json")

    p_ver = sub.add_parser("verify", help="Verify a signed .rhplugin archive.")
    p_ver.add_argument("archive", type=Path)
    p_ver.add_argument("--official", action="store_true", help="Verify against the embedded official public key.")
    p_ver.add_argument("--expected-key-id", help="Expected keyId (sha256:...).")
    p_ver.add_argument("--expected-public-key", help="Expected base64 Ed25519 public key.")

    p_ss = sub.add_parser("stage-sidecar", help="Stage a built sidecar plugin for packing.")
    p_ss.add_argument("plugin_dir", type=Path)
    p_ss.add_argument("target")
    p_ss.add_argument("cargo_target_dir", type=Path)
    p_ss.add_argument("staging_dir", type=Path)

    p_sg = sub.add_parser("stage-go-sidecar", help="Cross-compile and stage a Go sidecar plugin for packing.")
    p_sg.add_argument("plugin_dir", type=Path)
    p_sg.add_argument("staging_dir", type=Path)
    p_sg.add_argument(
        "--target",
        action="append",
        dest="targets",
        help="Optional target key to build (repeatable; defaults to all declared entrypoints).",
    )

    p_sw = sub.add_parser("stage-wasm", help="Stage a built wasm plugin for packing.")
    p_sw.add_argument("plugin_dir", type=Path)
    p_sw.add_argument("cargo_target_dir", type=Path)
    p_sw.add_argument("staging_dir", type=Path)

    p_se = sub.add_parser("stage-web-extension", help="Validate and stage a web-extension plugin for packing.")
    p_se.add_argument("plugin_dir", type=Path)
    p_se.add_argument("staging_dir", type=Path)

    args = parser.parse_args(argv)
    cmd = args.command or "validate"

    try:
        if cmd == "validate":
            sources_dir = getattr(args, "sources_dir", REPO_ROOT / "sources")
            grouped = discover_plugins(sources_dir)
            total = sum(len(v) for v in grouped.values())
            print(
                f"validated {total} plugin(s) "
                f"(sidecar={len(grouped['sidecar'])}, wasm={len(grouped['wasm'])}, "
                f"web-extension={len(grouped['web_extension'])})"
            )
            for bucket in ("sidecar", "wasm", "web_extension"):
                for item in grouped[bucket]:
                    print(f"  - [{item['kind']}] {item['id']}@{item['version']} (apiVersion={item['apiVersion']})")
        elif cmd == "discover":
            grouped = discover_plugins(args.sources_dir)
            if args.format == "github-output":
                _write_github_output(grouped)
            else:
                print(json.dumps(grouped, indent=2, sort_keys=True))
        elif cmd == "verify":
            if args.official and (args.expected_key_id or args.expected_public_key):
                raise ValidationError("cannot combine --official with --expected-key-id/--expected-public-key")
            expected_kid = pack_plugin.OFFICIAL_KEY_ID if args.official else args.expected_key_id
            expected_pk = pack_plugin.OFFICIAL_PUBLIC_KEY if args.official else args.expected_public_key
            res = pack_plugin.verify_archive(
                args.archive,
                expected_key_id=expected_kid,
                expected_public_key=expected_pk,
            )
            print(
                f"verified {args.archive} "
                f"(id={res['id']}, version={res['version']}, keyId={res['keyId']}, "
                f"signedAt={res['signedAt']}, size={res['size']}, sha256={res['sha256']}, "
                f"files={res['fileCount']})"
            )
        elif cmd == "stage-sidecar":
            stage_sidecar(args.plugin_dir, args.target, args.cargo_target_dir, args.staging_dir)
            print(f"staged sidecar {args.plugin_dir} ({args.target}) -> {args.staging_dir}")
        elif cmd == "stage-go-sidecar":
            built = stage_go_sidecar(args.plugin_dir, args.staging_dir, targets=args.targets)
            print(f"staged go sidecar {args.plugin_dir} ({', '.join(built)}) -> {args.staging_dir}")
        elif cmd == "stage-wasm":
            stage_wasm(args.plugin_dir, args.cargo_target_dir, args.staging_dir)
            print(f"staged wasm {args.plugin_dir} -> {args.staging_dir}")
        elif cmd == "stage-web-extension":
            stage_web_extension(args.plugin_dir, args.staging_dir)
            print(f"staged web-extension {args.plugin_dir} -> {args.staging_dir}")
        else:
            parser.error(f"unknown command: {cmd}")
    except (ValidationError, pack_plugin.PackError) as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
