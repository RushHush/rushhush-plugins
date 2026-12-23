# rushhush.squad-toolkit

Official cross-platform WebAssembly plugin (`apiVersion: 2`, `kind: "wasm"`) for RushHush.
A single `plugin.wasm` binary runs on both `rushhush-server` (`wazero`) and `rushhush-desktop` (`wasmtime`).

## Features

- **Server chat commands** (handled on `EVENT_MESSAGE_CREATED = 1`):
  - `/roll [NdM|M]` — roll dice (defaults to `1d100`; supports `1..=100` dice and `1..=1000000` sides)
  - `/team <k> <name1> <name2> ...` — randomly split members into `k` balanced teams (`2..=20`)
  - `/pick <opt1> <opt2> ...` — pick one random option from candidates
  - `/timer <seconds> [label]` — record a countdown entry (`1..=86400` seconds) and post confirmation
- **Desktop declarative UI** (`WorkspaceCustomTab` and `SettingsPluginPanel`):
  - Quick-action buttons: `Roll d100`, `Roll d6`, `Random Pick`, `Clear History`
  - Saved presets for custom dice, pick options, team splitting, and timers
  - Recent 20 history items persisted in `storage.kv`
- **No WASI / filesystem / network access**: uses only the `"rushhush"` host ABI v1 imports (`log`, `kv_get`, `kv_set`, `kv_delete`, `ui_publish`, `ui_clear`, `message_send`).
- Deterministic SplitMix64 PRNG seeded from command input, persisted counter, and message/action metadata.

## Build & Test

This crate is standalone (its own `[workspace]` table) so it builds cleanly for `wasm32-unknown-unknown` without affecting the native sidecar workspace.

```powershell
# Host unit tests (use a short CARGO_TARGET_DIR on Windows)
$env:CARGO_TARGET_DIR = "F:\wt\sqt"
cargo test --manifest-path sources/rushhush.squad-toolkit/Cargo.toml

# Release Wasm build
rustup target add wasm32-unknown-unknown
cargo build --manifest-path sources/rushhush.squad-toolkit/Cargo.toml --target wasm32-unknown-unknown --release
```

## Packaging

Copy `manifest.json` and the compiled `.wasm` (renamed to `plugin.wasm`) into a staging directory, then pack with `scripts/pack_plugin.py`:

```powershell
$stage = Join-Path $env:TEMP "squad-toolkit-stage"
New-Item -ItemType Directory -Force -Path $stage | Out-Null
Copy-Item sources/rushhush.squad-toolkit/manifest.json "$stage/manifest.json"
Copy-Item "$env:CARGO_TARGET_DIR/wasm32-unknown-unknown/release/rushhush_plugin_squad_toolkit.wasm" "$stage/plugin.wasm"
python scripts/pack_plugin.py $stage (Join-Path $env:TEMP "rushhush.squad-toolkit-0.1.0.rhplugin")
```

Do not commit compiled `.wasm` or `.rhplugin` artifacts to git.
