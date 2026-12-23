# rushhush.lan-helper

RushHush 官方 Web Extension 插件（`apiVersion: 2`, `kind: "web-extension"`），用于配合 `rushhush.easytier` 解决游戏开黑时「不知道队友虚拟 IP、不知道是否直连、不知道填什么端口」的痛点。

## 功能特性

- **实时语音频道成员与 Game LAN 状态**：
  - 通过 `voice.getState` + `voice.stateChanged` 实时展示成员的 `displayName`、Game LAN 状态徽标（`在线` / `未启动` / `状态未知`）、CIDR-less `virtualIpv4`（一键复制）与 `gameLanChannelId`。
  - 实时展示当前语音传输模式徽标（`p2p_direct` P2P 直连 / `p2p_relayed` P2P 中继 / `sfu` SFU 中转 / 未知）。
  - 点击任意带有有效虚拟 IPv4 的成员即可切换为房主。
- **内置常用游戏端口预设**：
  - Minecraft (`25565` · TCP)
  - Palworld 幻兽帕鲁 (`8211` · UDP)
  - Terraria 泰拉瑞亚 (`7777` · TCP)
  - Stardew Valley 星露谷物语 (`24642` · UDP)
  - CS2 (`27015` · UDP/TCP)
  - Left 4 Dead 2 求生之路 2 (`27015` · UDP/TCP)
- **自定义预设管理**：
  - 支持添加/删除自定义游戏预设（名称、端口 `1–65535`、协议、可选启动参数模板 `{addr}` / `{ip}` / `{port}`、联机说明）。
  - 持久化至插件专属 `storage.kv`（严格遵守单键 `<= 64 KiB` 上限）。
- **一键复制与频道发送**：
  - 自动生成 `<virtualIpv4>:<port>` 联机地址与可选启动参数/指令，支持一键复制。
  - 通过 `RushHushPluginBridge.call("message.send", { content })` 一键将格式化房间地址发送到当前文字频道（监听 `channel.currentChanged` 自动同步上下文频道）。
- **优雅降级预览模式**：
  - 缺少 `window.RushHushPluginBridge` 时自动进入浏览器预览模式，使用内置演示数据（不读写 `localStorage` / `IndexedDB`）。
- **主题适配**：
  - 完整适配宿主注入的 37 个 `--rh-*`（`graphite-dark`）CSS 变量并提供同值兜底。

## 权限声明（最小权限原则）

| 权限 | 用途 |
| :--- | :--- |
| `voice.state` | 只读读取并订阅语音频道成员、Game LAN 状态（`gameLanActive` / `virtualIpv4` / `gameLanChannelId`）与传输模式 |
| `channel.read` | 读取并监听当前上下文频道变更，确保发送地址提示准确 |
| `message.send` | 一键以当前用户身份向当前文字频道发送格式化联机地址 |
| `storage.kv` | 持久化自定义游戏端口预设与上次选择的预设 |
| `ui.slots` | 更新 `VoiceDockAction` 在线成员角标及轻量 Toast 提示 |

未声明 `message.read`、`net.http`、`ipc.control`、`net.local_loopback`。

## CSP 与安全合规

严格遵守 `rushhush-docs/specs/plugin-bridge-sdk.md` §2.4 CSP 基线：

- 零外部 CDN / 远程字体 / 远程脚本 / 远程图片依赖。
- 零内联 `<script>`、零内联事件处理器（`on*`）、零内联 `style=`。
- 零 `eval` / `new Function` / 动态 `innerHTML`（全部 DOM 通过 `createElement` + `textContent` 构建）。
- 仅使用 `RushHushPluginBridge.call(...)` 规范接口（不使用 `.request()`）。

## 本地预览

直接用浏览器打开 `ui/index.html`（或通过本地静态服务访问）即可在预览模式下体验成员状态展示、预设切换、地址生成与复制。

## 打包 `.rhplugin`

```bash
python scripts/pack_plugin.py sources/rushhush.lan-helper dist/rushhush.lan-helper-0.1.0.rhplugin
```
