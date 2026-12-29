# Changelog

All notable changes to LumaJar are documented in this file.

<!--
Release format convention (consumed automatically by .github/workflows/release.yml):
- Each release section starts with an exact heading: `## [vX.Y.Z] - YYYY-MM-DD`
- Keep bilingual subsections concise (`### Highlights` / `### 核心亮点`, plus `### Changed` / `### Fixed` as needed).
- When pushing tag `vX.Y.Z`, GitHub Actions extracts the matching `## [vX.Y.Z]` section into the standardized Release Notes.
-->

## [v0.1.0] - 2026-12-29

### Highlights

- **Native Single Binary (Zero Docker / Zero CGO)**: Compiles cleanly for Windows (`amd64`), Linux (`amd64`/`arm64`), and macOS (`arm64`) using pure-Go SQLite (WAL mode) with embedded Web UI and offline place index.
- **Immich `v4.0.1` Mobile App Compatibility**: Implements 153 core single-user endpoints covering login, `/.well-known/immich` discovery, SHA-1 deduplication, traditional and v4 resumable uploads (`/api/uploads`), Sync v2 JSONL streaming, and Socket.IO v4 realtime events.
- **Organization & Media**: Albums, Favorites, manual Stacks, hierarchical Tags, on-this-day Memories, calendar heatmap, Trash retention & Archive, Live Photo pairing, non-destructive image edits (`crop`/`rotate`/`mirror`), read-only External Libraries, metadata search, large-asset discovery, and streaming ZIP downloads.
- **Offline Place Discovery, Opt-In Map & Sharing**: Embedded GeoNames offline reverse geocoding (`/places`, zero external network requests), opt-in GPS footprint map (`map.enabled: false` by default), and password/expiry-protected read-only shared links with local QR generation.
- **Privacy & Security**: PIN-protected Locked Folder vault with session elevation, opt-in WebAuthn Passkeys (`passkey.enabled: false` by default), first-run browser setup (`/auth/setup`, permanently locked after first admin), session management, rotatable scoped API keys, and proxy-aware rate limiting.

### 核心亮点

- **原生单文件零容器**：纯 Go + SQLite（WAL 模式），免 CGO、免 Node.js、免 Docker，支持 Windows（`amd64`）、Linux（`amd64`/`arm64`）与 macOS（`arm64`），内置 Web 界面与离线地名索引。
- **兼容 Immich `v4.0.1` 移动端协议**：实现 153 个单用户核心接口，完整覆盖登录、服务发现、SHA-1 去重、传统与 v4 断点续传、Sync v2 增量流同步以及 Socket.IO v4 实时事件。
- **图库整理与媒体能力**：相册、收藏、连拍堆叠（Stacks）、层级标签（Tags）、往年今日回忆、热力图、回收站自动清理与归档、Live Photo 实况配对、静态图无损编辑（裁剪/旋转/镜像）、只读外部图库、元数据搜索、大文件排查与流式 ZIP 打包下载。
- **离线地点、按需地图与只读外链**：内置 GeoNames 离线逆地理编码（`/places`，零外网请求）、默认关闭的 GPS 足迹地图，以及支持密码、过期时间和本地二维码的只读外链分享。
- **隐私与账户安全**：PIN 提权隐私锁定空间（Locked Folder）、按需开启的纯 Go Passkeys 通行密钥、首次启动浏览器初始化向导（建完即锁死）、设备会话管理、可轮换细粒度 API Key 及反代感知限流。
