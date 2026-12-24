# RushHush Official Plugins

RushHush 官方收录插件的**源码存档与发行构建仓库**。

- **官方插件市场（官网）**：[https://rushhush.github.io/plugins](https://rushhush.github.io/plugins)
- **默认官方插件库索引**：`https://rushhush.github.io/plugins/index.json`（由官网仓库 [`RushHush/rushhush.github.io`](https://github.com/RushHush/rushhush.github.io) 托管与校验）
- **包格式与签名规范**：[`plugin-package-and-registry.md`](https://github.com/RushHush/rushhush-docs/blob/main/specs/plugin-package-and-registry.md)

## 仓库职责

- **本仓库（`rushhush-plugins`）**：仅保存官方插件源码、图标资源、打包工具与跨平台 CI / Release 构建流程，**不托管** GitHub Pages、`index.json` 或公钥清单。
- **官网仓库（`rushhush.github.io`）**：负责托管官方插件库索引 `index.json`、公钥/吊销列表、JSON Schema 与 `/plugins` 插件市场页面；索引中可指向本仓库 GitHub Releases 中的已签名 `.rhplugin` 资产。

## 仓库结构

```text
rushhush-plugins/
├── Cargo.toml                  # 官方 Rust Sidecar 插件 Workspace（依赖 rushhush-core）
├── .github/
│   ├── CODEOWNERS              # 高权限 / sidecar 插件人工审阅
│   └── workflows/
│       ├── ci.yml              # Rust 插件编译与 IPC 集成测试（Ubuntu / Windows）
│       └── release.yml         # v* 标签跨平台构建并发布 GitHub Release
├── assets/icons/               # Windows 插件图标资源（app.rc / icon.ico）
├── sources/                    # 官方收录插件源码
│   ├── rushhush.easytier/      # EasyTier Game LAN / P2P Sidecar 插件
│   └── rushhush.screenshare/   # 屏幕共享 Sidecar 插件（ShmFrame + TextureCanvas）
└── scripts/
    └── pack_plugin.py          # 独立、可复现的 .rhplugin 打包与可选 Ed25519 签名脚本
```

## 已收录官方插件

| 插件 ID | 名称 | 类型 | 平台 | 说明 |
| :--- | :--- | :--- | :--- | :--- |
| `rushhush.easytier` | EasyTier Mesh | `sidecar` (V1) | `desktop` | 隔离式 EasyTier Sidecar 插件，提供单进程 Game LAN TUN 与附加语音 P2P |
| `rushhush.screenshare` | Screen Share | `sidecar` (V1/V2) | `desktop` | 进程隔离屏幕共享 Sidecar 插件（`ShmFrame` + `TextureCanvas` + VP8/H264 SFU） |
| `rushhush.squad-toolkit` | Squad Toolkit | `wasm` (V2) | `server`, `desktop` | 跨平台 Wasm 开黑工具箱（`/roll`、`/team`、`/pick`、`/timer` 与快捷操作面板） |
| `rushhush.soundboard` | Soundboard | `web-extension` (V2) | `desktop` | 开黑音效台（内置 10 个 WebAudio 音效垫、本地音频导入与可选 `voice.playClip` 混音） |
| `rushhush.lan-helper` | Game LAN Helper | `web-extension` (V2) | `desktop` | 联机助手（虚拟局域网状态、常见游戏端口预设与一键分享联机地址） |
| `rushhush.music-bot` | Channel Music Bot | `sidecar` (V2) | `server` | 服务端频道音乐机器人（LoopbackMediaBridge Opus RTP 注入与 SSRF 安全抓取） |
| `rushhush.music-bot-panel` | Music Bot Panel | `web-extension` (V2) | `desktop` | 频道音乐机器人桌面控制台（点歌、播控、循环切换、实时队列、收藏与历史） |

## 本地构建与测试

Linux 需先安装 ALSA 开发包：`sudo apt-get install -y --no-install-recommends pkg-config libasound2-dev`。

```bash
# 编译检查全部官方 Rust 插件
cargo check --workspace --all-targets

# 运行插件端到端 IPC / 共享内存 / 崩溃隔离测试
cargo test --workspace
```

> Windows 提示：若较长的 `CARGO_TARGET_DIR` 触发 `rustc` 命令行长度限制（`os error 206`），请设置较短构建路径（例如 `CARGO_TARGET_DIR=F:\rp`）。

## 打包与签名 `.rhplugin`

使用离线 Ed25519 私钥种子（64 位十六进制，通过环境变量或临时文件传入，**禁止提交到仓库**）：

```bash
python scripts/pack_plugin.py staging/ dist/<id>-<version>.rhplugin --seed-env RUSHHUSH_PLUGIN_SIGNING_SEED
```

生成并上传至 GitHub Release 后，在官网仓库 [`RushHush/rushhush.github.io`](https://github.com/RushHush/rushhush.github.io) 的 `public/plugins/` 更新并重新校验 `index.json`。

## 生态仓库

[`rushhush-docs`](https://github.com/RushHush/rushhush-docs) · [`rushhush-server`](https://github.com/RushHush/rushhush-server) · [`rushhush-web`](https://github.com/RushHush/rushhush-web) · [`rushhush-desktop`](https://github.com/RushHush/rushhush-desktop) · [`rushhush-plugins`](https://github.com/RushHush/rushhush-plugins) · [`rushhush-mobile`](https://github.com/RushHush/rushhush-mobile) · [`rushhush.github.io`](https://github.com/RushHush/rushhush.github.io)
