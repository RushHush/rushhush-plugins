# RushHush Official Plugins

RushHush 官方插件源码与插件库索引仓库。后续所有官方收录的插件源码与已签名 `.rhplugin` 分发包均统一维护于本仓库。

- **默认官方插件库索引地址**：`https://rushhush.github.io/rushhush-plugins/index.json`
- **包格式与签名规范**：[`plugin-package-and-registry.md`](https://github.com/RushHush/rushhush-docs/blob/main/specs/plugin-package-and-registry.md)

## 仓库结构

```text
rushhush-plugins/
├── Cargo.toml                  # 官方 Rust Sidecar 插件 Workspace（依赖 rushhush-core）
├── .github/
│   ├── CODEOWNERS              # 高权限 / sidecar 插件人工审阅
│   └── workflows/
│       ├── ci.yml              # Rust 插件编译与 IPC 集成测试（Ubuntu / Windows）
│       ├── validate.yml        # PR 校验（Schema、公钥、manifest、签名包与 index.json）
│       └── publish.yml         # main 分支构建并部署 GitHub Pages
├── assets/icons/               # Windows 插件图标资源（app.rc / icon.ico）
├── sources/                    # 官方收录插件源码
│   ├── rushhush.easytier/      # EasyTier Game LAN / P2P Sidecar 插件
│   └── rushhush.screenshare/   # 屏幕共享 Sidecar 插件（ShmFrame + TextureCanvas）
├── plugins/                    # 已签名发布的 .rhplugin 包（plugins/<id>/<version>/<id>-<version>.rhplugin）
├── keys/
│   ├── official.json           # 官方发布公钥列表（禁止放入测试密钥）
│   └── revoked.json            # 已吊销 keyId 列表
├── schemas/                    # 自 rushhush-docs 同步的 JSON Schema 快照（见 SOURCE.txt）
├── scripts/
│   ├── _spec_lib.py            # 纯标准库严格 JSON / JCS / Ed25519 / Schema / ZIP 校验
│   ├── pack_plugin.py          # 可复现 .rhplugin 打包与可选 Ed25519 签名
│   ├── build_index.py          # 扫描 plugins/ 与 keys/ 生成 index.json
│   └── verify_registry.py      # 全量插件库校验（CI 门禁）
└── index.json                  # 自动生成的插件库索引（禁止手工编辑）
```

> GitHub Pages 发布产物仅包含 `index.json`、`plugins/`、`schemas/*.schema.json` 与 `keys/official.json`，不包含 `sources/` 源码目录。

## 已收录官方插件

| 插件 ID | 名称 | 类型 | 平台 | 说明 |
| :--- | :--- | :--- | :--- | :--- |
| `rushhush.easytier` | EasyTier Mesh | `sidecar` (V1) | `desktop` | 隔离式 EasyTier Sidecar 插件，提供单进程 Game LAN TUN 与附加语音 P2P |
| `rushhush.screenshare` | Screen Share | `sidecar` (V1/V2) | `desktop` | 进程隔离屏幕共享 Sidecar 插件（`ShmFrame` + `TextureCanvas` + VP8/H264 SFU） |

## 本地构建与测试

Linux 需先安装 ALSA 开发包：`sudo apt-get install -y --no-install-recommends pkg-config libasound2-dev`。

```bash
# 编译检查全部官方 Rust 插件
cargo check --workspace --all-targets

# 运行插件端到端 IPC / 共享内存 / 崩溃隔离测试
cargo test --workspace

# 校验 Schema、密钥、manifest 与 index.json
python scripts/verify_registry.py
```

## 打包、签名与发布 `.rhplugin`

1. 将插件 `manifest.json` 与对应载荷文件放入临时目录（如 `staging/`）。
2. 使用离线 Ed25519 私钥种子（64 位十六进制，通过环境变量或临时文件传入，**禁止提交到仓库**）打包签名：
   ```bash
   python scripts/pack_plugin.py staging/ plugins/<id>/<version>/<id>-<version>.rhplugin --seed-env RUSHHUSH_PLUGIN_SIGNING_SEED
   ```
3. 重新生成索引并校验：
   ```bash
   python scripts/build_index.py
   python scripts/verify_registry.py
   ```
4. 提交 PR，等待 `validate.yml` 与 `ci.yml` 通过并由 `CODEOWNERS` 审阅合并后，`publish.yml` 将自动部署到 GitHub Pages。

## 官方收录规则

- 所有插件必须遵循 [`plugin-package-and-registry.md`](https://github.com/RushHush/rushhush-docs/blob/main/specs/plugin-package-and-registry.md) 的清单、路径、摘要与签名规范。
- 严禁将任何私钥或规范测试密钥（`test-key.json`）提交到 `keys/official.json` 或仓库历史。
- 已发布的 `(id, version)` 不可变；修复问题必须发布更高 SemVer 版本，必要时将旧版本标记 `yanked: true`。
- 新增 `net.http` / `ipc.control` / `net.local_loopback` 权限或 `kind=sidecar` 插件须经 `CODEOWNERS` 人工批准。

## 生态仓库

[`rushhush-docs`](https://github.com/RushHush/rushhush-docs) · [`rushhush-server`](https://github.com/RushHush/rushhush-server) · [`rushhush-web`](https://github.com/RushHush/rushhush-web) · [`rushhush-desktop`](https://github.com/RushHush/rushhush-desktop) · [`rushhush-plugins`](https://github.com/RushHush/rushhush-plugins) · [`rushhush-mobile`](https://github.com/RushHush/rushhush-mobile) · [`rushhush-website`](https://github.com/RushHush/rushhush-website)
