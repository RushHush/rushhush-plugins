# `rushhush.music-bot-panel`

Official RushHush **desktop WebExtension** companion control panel for the server-side [`rushhush.music-bot`](../rushhush.music-bot) sidecar plugin (`apiVersion: 2`, `kind: "web-extension"`, `platforms: ["desktop"]`).

## Features

- **Playback Controls**: Visual buttons for `/pause`, `/resume`, `/skip`, `/stop`, `/queue`, and 3-way loop mode (`/loop off|one|all`).
- **Quick Play & Queue**: Submit `http`/`https` direct audio URLs (or server-configured local paths) with optional custom display titles; live queue display automatically parsed from `Music Bot` replies and `message.created` events.
- **State Hydration**: Reads the latest 30 messages on open / channel switch (`message.list`) so the panel immediately reflects the active channel's playback state without spamming `/queue`.
- **Favorites & History**: Persist up to 60 favorite tracks (`favorites.v1`) and 20 recent tracks (`history.v1`) locally via `storage.kv`.
- **Personal Volume Tip**: Reminds users to adjust their own `0–150%` volume for `bot:music` in the desktop right-side member volume panel.
- **Command Log & Rate-Limit Guard**: Timestamped command/reply log and client-side rate limiting (5 sends per 10 s) matching the desktop Bridge limit.
- **Strict CSP & Graphite-Dark Theme**: Zero external resources, zero inline scripts, full `--rh-*` theme variable support, and standalone browser preview mode.

## Permissions

Declared in [`manifest.json`](./manifest.json):

- `voice.state` — check joined voice channel to warn when the active context channel differs
- `channel.read` — display current channel name/kind and track channel switches
- `message.read` — hydrate playback state and listen for `Music Bot` replies
- `message.send` — send `/play`, `/pause`, `/resume`, `/skip`, `/stop`, `/queue`, and `/loop` commands to the current channel
- `storage.kv` — persist favorite playlist and recent playback history
- `ui.slots` — show compact playback status badge in `VoiceDockAction`

## Usage Notes

1. Ensure the server has `rushhush.music-bot` enabled (`music_bot.enabled: true`).
2. In RushHush Desktop, switch to the **voice channel** you want the bot to join so `message.send` routes commands to that channel.
3. Open **Music Bot Panel** from the workspace tab, voice dock slot, or plugin settings.
4. To change your personal listening volume (`0–150%`), adjust `bot:music` in the desktop right-side **成员音量与隐私** panel.

## Local Tests

```bash
node --test sources/rushhush.music-bot-panel/tests/parser.test.mjs
python scripts/validate_plugins.py validate
```
