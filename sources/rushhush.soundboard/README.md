# rushhush.soundboard

RushHush 官方 Web Extension 音效台插件（`apiVersion: 2`, `kind: "web-extension"`），提供开黑常用 WebAudio 实时合成音效垫、本地短音频导入与同频道同步播报能力。

## 功能特性

- **10 个内置 WebAudio 实时合成音效垫**（零音频资源依赖、零外部 CDN）：
  - 燃场：`汽笛 Airhorn` (`1`)、`胜利 Victory` (`2`)、`战鼓 Drum` (`3`)
  - 反应：`捧哏 Rimshot` (`4`)、`翻车 Fail` (`5`)、`笑声脉冲 Laugh` (`6`)
  - 提示：`GG 铃音` (`7`)、`警报 Alert` (`8`)、`倒计时 Beep` (`9`)、`就绪 Ready` (`0`)
- **分类筛选、音量滑块、静音、停止与防连点冷却**（支持 `0.5s` / `1.0s` / `1.5s` / `3.0s`）。
- **自定义短音频导入**（`<input type="file" accept="audio/*">`）：
  - 原始文件体积上限 **`<= 45 KiB`**（`46080` 字节），保证 Base64 编码与 JSON 包装后严格低于 `storage.kv` 单键 `64 KiB` 上限。
  - 解码校验时长 `<= 8s`（建议 `<= 6s`）。
  - 实时追踪插件专属 `storage.kv` 命名空间占用，确保不超过 **`1 MiB`**。
- **本地试听 / 频道同步 / 语音频道混音（v0.1.1）**：
  - 本地试听：仅在本地 WebAudio 输出。
  - 频道同步：通过 `RushHushPluginBridge.call("message.send", { content })` 向当前上下文频道发送结构化纯文本标记：
    ```text
    [RH:SB:1] {"id":"airhorn","name":"汽笛 Airhorn","kind":"builtin"}
    ```
  - 接收端监听 `message.created` 事件，在同频道、开启「自动播报」且未静音时自动播放匹配音效（含消息去重、本端回声抑制与入站冷却保护；接收端不会再次回注语音频道）。
  - **混入语音频道（`voice.playClip`）**：当检测到 `window.RushHushPluginBridge` 且已授予 `voice.state` 时启用「混入语音」开关。开启后，用户主动触发且未静音的音效会经 `OfflineAudioContext(1, frameCount, 48000)` 离屏渲染为 **48 kHz 单声道 PCM16LE Base64**（严格限制 `<= 5000ms` / `240000` 样本 / `<= 524288` 字节 / Base64 `<= 700000` 字符，超长自定义音效自动截断并淡出），调用：
    ```text
    RushHushPluginBridge.call("voice.playClip", { pcm16Base64, sampleRate: 48000, channels: 1, gain, clipId })
    ```
    当宿主返回未开启设置、未加入语音频道、冷却中（`{ accepted: false, durationMs, cooldownMs }`）或不支持该方法时，自动以非阻塞提示条说明原因，并继续本地试听与频道同步。
  - 缺少 `window.RushHushPluginBridge` 时自动降级为浏览器**预览模式**，内置音效与音频导入仍可正常体验（不读写 `localStorage` / `IndexedDB`）。
- **主题适配**：全部配色、字体、圆角与阴影优先使用宿主注入的 `--rh-*`（`graphite-dark`）CSS 变量，并提供同值兜底。

## 权限声明（最小权限原则）

| 权限 | 用途 |
| :--- | :--- |
| `voice.state` | 只读展示当前语音频道状态与成员数，并在用户开启「混入语音」时调用可选 `voice.playClip` 注入短音频（不接触麦克风/音频采集权限） |
| `channel.read` | 读取当前上下文频道名称并监听频道切换，确保同步仅作用于同频道 |
| `message.read` | 监听同频道 `message.created` 事件，识别 `[RH:SB:1]` 同步音效标记 |
| `message.send` | 频道同步模式下以当前用户身份发送 `[RH:SB:1]` 结构化标记 |
| `storage.kv` | 持久化偏好设置、自定义音效索引及 Base64 短音频（严格遵循 `64 KiB/键`、`1 MiB/命名空间`） |
| `ui.slots` | 更新 `VoiceDockAction` 槽位角标（同步/静音）及低频错误提示 Toast |

未声明 `net.http`、`ipc.control`、`net.local_loopback`。

## CSP 与安全合规

本插件严格遵守 `rushhush-docs/specs/plugin-bridge-sdk.md` §2.4 CSP 基线：

- 零外部 CDN / 远程字体 / 远程脚本 / 远程图片依赖。
- 零内联 `<script>`、零 `eval` / `new Function`、零内联事件处理器（如 `onclick=`）。
- 零动态 `innerHTML`（全部 DOM 节点经 `createElement` + `textContent` 安全构造）。
- 自定义音频经 WebAudio `decodeAudioData` 解码播放，不绕过沙盒权限。
- 监听 `window.visibilityChanged` 在窗口不可见时暂停冷却动画，监听 `bridge.closing` 时立即停止播放。
- 使用 `RushHushPluginBridge.call()` 规范接口（与 `plugin-bridge-sdk.md` §5 及 `rushhush-desktop` 注入的 SDK 一致）。

## 本地预览

直接用浏览器打开 `ui/index.html`（或用静态服务托管 `ui/`）即可进入预览模式测试 10 个内置音效、冷却、音量与本地音频导入。

## 打包 `.rhplugin`

```bash
python scripts/pack_plugin.py sources/rushhush.soundboard dist/rushhush.soundboard-0.1.1.rhplugin
```

发布签名的包请传入离线 Ed25519 种子（禁止提交私钥到仓库）：

```bash
python scripts/pack_plugin.py sources/rushhush.soundboard dist/rushhush.soundboard-0.1.1.rhplugin --seed-env RUSHHUSH_PLUGIN_SIGNING_SEED
```
