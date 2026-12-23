# `rushhush.music-bot`

Official RushHush **server sidecar** plugin (`apiVersion: 2`, `kind: "sidecar"`, `platforms: ["server"]`) that attaches to voice channels via the server SFU's authenticated loopback bridge (`LoopbackMediaBridge`) and streams 48 kHz Opus RTP audio.

Implemented in pure Go (`CGO_ENABLED=0`, standard library only) so static binaries cross-compile cleanly for `linux-x86_64`, `linux-aarch64`, `windows-x86_64`, and `macos-aarch64` with zero external C/GUI dependencies.

## Permissions

Declared in [`manifest.json`](./manifest.json):

- `message.read` / `message.send` — receive slash commands and post replies
- `net.http` — fetch user-provided remote audio URLs (guarded by SSRF checks)
- `net.local_loopback` — connect strictly to `127.0.0.1` for the server's `LoopbackMediaBridge`
- `ipc.control` — JSONL control channel over stdio

## Commands

| Command | Description |
| :--- | :--- |
| `/play <url-or-local-path>` | Validate and enqueue a remote `http`/`https` URL or local audio file; auto-starts playback if idle. |
| `/skip` | Skip the current track and advance to the next item (or detach if queue is empty). |
| `/pause` | Pause RTP frame emission while keeping the loopback session alive via heartbeats. |
| `/resume` | Resume RTP frame emission from the paused track. |
| `/queue` | Show playback state, loop mode, current track, and queued items. |
| `/stop` | Stop playback, clear the queue, and cleanly detach the loopback session (`DELETE /v1/sessions/{id}`). |
| `/loop [off\|one\|all]` | Query or set repeat mode. |

## Running

The server supervisor passes the loopback bridge URL and ephemeral bearer token via flags or environment variables:

```bash
rushhush-plugin-music-bot \
  --bridge-url http://127.0.0.1:<port> \
  --bridge-token <64-hex-token> \
  --source-user-id bot:music \
  --max-sessions 8 \
  --max-file-bytes 67108864
```

Environment variable equivalents:

- `RUSHHUSH_LOOPBACK_URL`
- `RUSHHUSH_LOOPBACK_TOKEN`
- `RUSHHUSH_CHANNEL_ID` (optional default channel)
- `RUSHHUSH_SOURCE_USER_ID` (default `bot:music`)
- `RUSHHUSH_MAX_SESSIONS` (default `8`)
- `RUSHHUSH_MAX_FILE_BYTES` (default `67108864` / 64 MiB)
- `RUSHHUSH_ALLOW_LOCAL_DIRS` (optional comma-separated directory allowlist for local `/play` paths)
- `RUSHHUSH_FFMPEG_PATH` (optional explicit path to `ffmpeg`)

### Stdin / Stdout JSONL Protocol

Send one JSON command per line:

```json
{"type":"command","id":"1","channelId":"voice-1","sender":"alice","text":"/play https://example.com/song.opus"}
```

Replies and lifecycle events are written as JSON lines to stdout:

```json
{"type":"reply","id":"1","channelId":"voice-1","ok":true,"text":"Playing: song.opus"}
{"type":"event","channelId":"voice-1","kind":"track_start","ok":true,"text":"song.opus"}
```

Pass `--interactive` with `--channel-id` to type plain `/play ...` commands directly in a terminal.

## Audio Formats & Optional `ffmpeg`

- **Native (no external dependencies)**:
  - Pre-encoded **Ogg/Opus** streams and files (`OggS` + `OpusHead` / `OpusTags`, RFC 7845, CRC32-verified, exact RFC 6716 TOC duration calculation).
  - Length-prefixed raw Opus streams (`RHOP` v1 header: `uint16-BE` length + raw Opus packet).
- **Transcoded (optional)**:
  - MP3, FLAC, WAV, AAC, M4A, WebM, and non-Opus Ogg containers are transcoded to 48 kHz stereo Opus via `ffmpeg` when `ffmpeg` is installed on host `PATH` (or configured via `--ffmpeg-path`).
  - Remote URLs are always fetched through the bot's SSRF-safe HTTP client and piped into `ffmpeg` via `pipe:0` (`-protocol_whitelist pipe`). Local files use `-protocol_whitelist file,pipe`.
  - If `ffmpeg` is not installed and the input is not Ogg/Opus or raw Opus, the bot returns a clear error without crashing.

## Security Guards

- **Strict Loopback Bridge**: Refuses any bridge URL or UDP `mediaAddr` whose host is not literally `127.0.0.1` over `http://` (IPv4).
- **SSRF Protection on `/play <url>`**:
  - Allows only `http` and `https` schemes; rejects embedded `user:pass@` credentials.
  - Resolves DNS at dial time and dials the verified IP literal directly (prevents DNS rebinding TOCTOU).
  - Blocks loopback (`127.0.0.0/8`, `::1`), private RFC 1918 / ULA (`fc00::/7`), link-local (`169.254.0.0/16`, `fe80::/10`), multicast, unspecified, CGNAT (`100.64.0.0/10`), documentation/reserved ranges, Teredo/6to4, and IPv4-mapped IPv6 equivalents (`::ffff:127.0.0.1`).
  - Ignores `HTTP_PROXY` / `HTTPS_PROXY`.
  - Enforces a maximum of **3 redirects** and blocks **HTTPS → HTTP** downgrades; every redirect hop is re-validated.
  - Caps remote downloads and local files at `max-file-bytes` (default **64 MiB**).
- **Local File Restriction**: Rejects non-regular files and resolves symlinks; when `--allow-local-dir` is configured, files outside the allowlist are blocked.
- **Resource Limits**: Enforces `max-sessions` across distinct channels and a per-channel queue cap (`100` tracks).
- **Clean Shutdown**: `SIGINT`/`SIGTERM` and EOF stop playback loops and call `DELETE /v1/sessions/{sessionId}` for every attached session.

## Loopback Wire Protocol

Matches `RushHush/rushhush-server`'s `LoopbackMediaBridge` (`RHLP` v1):

- Control HTTP API on `http://127.0.0.1:<port>` with `Authorization: Bearer <token>` and `Host: 127.0.0.1:<port>`:
  - `GET /v1/health`
  - `GET /v1/sessions`
  - `POST /v1/sessions` (`{"channelId":"...","sourceUserId":"bot:<id>"}`)
  - `POST /v1/sessions/{sessionId}/heartbeat`
  - `DELETE /v1/sessions/{sessionId}`
- UDP frame on `127.0.0.1:<udpPort>` (max 1500 bytes total):
  - `[0..4)` `"RHLP"`
  - `[4]` `0x01` (version)
  - `[5]` `0x00` (flags)
  - `[6..22)` raw `sessionId` (16 bytes)
  - `[22..54)` raw `sessionToken` (32 bytes)
  - `[54..]` RFC 3550 RTP v2 packet (`PT=111`, 48 kHz clock, payload 1..1434 bytes)

## Build & Test

```powershell
$env:GOTOOLCHAIN = "local"
$env:CGO_ENABLED = "0"
go vet ./...
go test -count=1 ./...
go build ./...
```

Cross-compile targets (do not commit binaries):

```powershell
$env:GOOS = "linux";   $env:GOARCH = "amd64"; go build -o rushhush-plugin-music-bot ./cmd/music-bot
$env:GOOS = "linux";   $env:GOARCH = "arm64"; go build -o rushhush-plugin-music-bot ./cmd/music-bot
$env:GOOS = "windows"; $env:GOARCH = "amd64"; go build -o rushhush-plugin-music-bot.exe ./cmd/music-bot
$env:GOOS = "darwin";  $env:GOARCH = "arm64"; go build -o rushhush-plugin-music-bot ./cmd/music-bot
```
