# LumaJar

[English](README.md) | 简体中文

面向家用服务器与 NAS 的轻量化、单文件私有照片备份与浏览服务端，非官方净室兼容 Immich 移动端 API 协议。

LumaJar 基于 Go 与纯 Go SQLite（WAL 模式）构建，零 CGO、零 Node.js 构建步骤、零 Docker 容器依赖。编译产物为单个原生可执行文件（内嵌 Web 管理与浏览前端以及离线地名索引），可直接运行在 Windows、Linux 与 macOS 上。

> **按设计不提供 Docker 镜像。** LumaJar 专注于家用主机与 NAS 的原生单文件轻量部署。如果你需要容器化部署、多用户家庭共享或 AI 识图功能，请直接使用官方 [Immich](https://immich.app/)。

## 核心特性

- **原生单文件运行**：支持 `CGO_ENABLED=0` 静态编译至 Windows（`amd64`）、Linux（`amd64`/`arm64`）与 macOS（`arm64`）。内置 Web 前端与离线地点索引，空载内存占用极低。
- **兼容 Immich 移动端备份与同步**：适配 Immich `v4.0.1` 登录、`/.well-known/immich` 服务发现、SHA-1 去重、传统与 v4 断点续传（`/api/uploads`）、Sync v2 JSONL 增量同步流（`AssetsV2`、`AssetExifsV1`、`AssetMetadataV1`、`AssetEditsV1`、`AlbumsV2`/`AlbumsV3`、`StacksV1`、`MemoriesV1`/`V2`、`AuthUsersV2`、`UsersV1`）以及 Socket.IO v4 实时事件推送。
- **图库整理（零 AI）**：
  - **相册与收藏**：完整相册增删改查、封面、排序、置顶、多选批量加入多相册、相册统计与收藏夹。
  - **连拍堆叠（Stacks）**：支持连拍与 RAW+JPG 手动堆叠、时间轴封面折叠、灯箱内切换成员，以及非级联单张删除（自动晋升封面，不足 2 张自动解散）。
  - **层级标签（Tags）**：支持斜杠分隔的手动层级标签（如 `旅行/日本/京都`），支持级联改名、删除及时间轴/搜索筛选。
  - **往年今日与热力图**：纯 SQL 实现本地时区往年今日回忆，并内置 Web 端年度活动热力图。
  - **回收站、归档与大文件清理**：可配置回收站自动清理天数，支持库内归档、拍摄时间与描述修改、自定义元数据以及按体积排查大文件。
  - **元数据搜索与流式打包下载**：支持按文件名、描述、相机/镜头 EXIF、日期、城市/国家、标签与堆叠检索，支持随机浏览及流式 `Store` ZIP 批量下载。
- **媒体处理、无损编辑与外部图库**：
  - 支持 Live Photo 实况照片自动配对与 Web 动态播放；可选配置便携 `ffmpeg` 以生成 HEIC/HEIF 与视频缩略图及预览。
  - 支持静态图片无损编辑（裁剪、旋转、镜像），通过 Sync v2 双向同步，使用独立编辑态缓存并支持一键还原，绝不修改原始文件。
  - 支持在配置中声明只读外部照片目录（`/api/view/folder*` 与 Web `/folders`），并内置挂载掉线防误删保护。
- **离线地点发现、按需地图与外链分享**：
  - 内置离线 GeoNames 地名索引（`internal/geo/places.tsv.gz`，零外网请求），自动完成逆地理编码，支持 `/places` 地点浏览与城市/国家筛选。
  - 按需开启纯 EXIF GPS 足迹地图（默认 `map.enabled: false`，纯内网部署零外网流量）。
  - 支持带密码保护、过期时间与下载开关的只读外链分享（`/share/{key}`、`/s/{slug}`），内置纯本地前端二维码生成。
- **账户、隐私与安全**：
  - **隐私锁定空间（Locked Folder）**：支持 PIN 码二次提权、独立锁定区隔离（自动排除在相册、分享、搜索与回忆之外）及 Web `/locked` 专属视图。
  - **通行密钥（Passkeys / WebAuthn）**：纯 Go 无 CGO 实现，默认关闭以兼容局域网 HTTP，在 HTTPS 反向代理下按需开启，支持主域名与多附加域名 RPID 隔离。
  - 个人资料、头像上传/删除与强类型客户端偏好设置持久化。
  - 首次启动浏览器初始化向导（`/auth/setup`，首个管理员创建后永久锁死接口），同时保留 CLI 兜底命令（`init-admin`）。
  - 支持会话管理与远程重同步触发、细粒度权限且可轮换的 API Key（`x-api-key`）、修改密码及反向代理感知的登录限流。

## 快速开始

### 1. 下载预编译二进制或源码编译

可直接从 [GitHub Releases](https://github.com/tjx01/lumajar/releases) 下载对应平台（Windows `amd64`、Linux `amd64`/`arm64`、macOS `arm64`）的单文件压缩包。

或使用 Go 1.27+ 从源码编译（无需 C 编译器，无需 Node.js）：

```bash
# 直接安装
CGO_ENABLED=0 go install github.com/tjx01/lumajar/cmd/lumajar@latest

# 或克隆仓库后本地编译
# Windows
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o lumajar.exe ./cmd/lumajar

# Linux (amd64 / arm64)
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o lumajar ./cmd/lumajar
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o lumajar ./cmd/lumajar

# macOS (Apple Silicon)
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o lumajar ./cmd/lumajar
```

### 2. 配置并启动

复制 `config.example.json` 为 `config.json` 并按需修改路径；也可不提供配置文件直接启动（默认监听 `:2283`，数据目录 `data`，原图目录 `library`）：

```bash
./lumajar -config config.json
```

### 3. 创建首个管理员账号

- **浏览器初始化（推荐）**：打开 `http://localhost:2283`。空库状态下会自动跳转到 `/auth/setup`，创建首个管理员并自动登录。首个账号创建完成后，`POST /api/auth/admin-sign-up` 会永久锁死（返回 `400 Bad Request`）。
- **命令行方式**：
  ```bash
  ./lumajar init-admin -config config.json -email admin@example.com -password "ChangeMe123!" -name "Admin"
  ```

## 配置说明（`config.json`）

| 配置项 | 默认值 | 说明 |
| --- | --- | --- |
| `listen` | `":2283"` | 监听地址（在支持的系统上默认双栈监听）。 |
| `data_dir` | `"data"` | 存放 `lumajar.db`、缩略图、头像、上传临时文件与日志的目录。 |
| `storage_dir` | `"library"` | 上传原图存储根目录，按 `YYYY/MM/` 组织明文文件。 |
| `external_libraries` | `[]` | 只读外部照片目录列表，例如 `[{"name":"archive","path":"/path/to/photos"}]`，不可与 `storage_dir` 或 `data_dir` 重叠。 |
| `external_domain` | `""` | 可选公网访问地址（例如 `https://photos.example.com`），用于生成外链分享地址；留空时回退当前访问地址。 |
| `ffmpeg_path` | `""` | 可选便携 `ffmpeg` 可执行文件路径，用于 HEIC/HEIF 与视频缩略图及预览生成。 |
| `server_version` | `"4.0.1"` | 向客户端通告的 Immich 兼容版本号。 |
| `server_prerelease` | `null` | `/api/server/version` 的可选预发布版本号。 |
| `server_feature_level` | `1` | `/api/server/version` 上报的功能等级。 |
| `capture_unknown_api` | `true` | 将未匹配的 `/api/*` 请求（自动脱敏敏感头）记录到 `<data_dir>/logs/unknown-api.log`。 |
| `trash_days` | `30` | 回收站资产自动永久清理天数（设为 `0` 关闭自动清理）。 |
| `download_archive_max_bytes` | `4294967296` | 单次流式 ZIP 打包下载最大总字节数（默认 4 GiB）。 |
| `trusted_proxies` | `["127.0.0.1", "::1"]` | 允许透传 `X-Forwarded-For` 与 `X-Forwarded-*` 头的受信任代理 IP 或 CIDR 列表。 |
| `map.enabled` | `false` | 是否开启 `/api/map/markers` 与 Web `/map` 足迹地图；纯离线局域网建议保持 `false`。 |
| `map.light_style` / `map.dark_style` | 开启后默认 OpenFreeMap | 供官方 Immich 移动端加载的 MapLibre 样式 JSON 地址。 |
| `map.tile_url` | 开启后默认 OSM XYZ | 供内嵌轻量 Web `/map` 页面加载的栅格瓦片 URL 模板。 |
| `reverse_geocoding.enabled` | `true` | 是否启用内置离线 GeoNames 逆地理编码（入库与回填 `city`/`state`/`country`）。 |
| `passkey.enabled` | `false` | 是否启用 WebAuthn Passkeys（`/api/passkeys/*`），需配合 HTTPS 域名使用。 |
| `passkey.domain` | `""` | Passkey 注册与登录的主 HTTPS Origin（例如 `https://photos.example.com`）。 |
| `passkey.additional_domains` | `[]` | 可选附加 HTTPS Origin 列表（按域独立隔离 RPID）。 |

## 便携 `ffmpeg`（HEIC 与视频缩略图）

标准 JPEG、PNG、WebP 缩略图完全由纯 Go 原生处理，开箱即用。如需为 HEIC/HEIF 照片或视频生成缩略图与封面帧，只需放置便携版 `ffmpeg` 并在 `config.json` 中配置 `ffmpeg_path`（例如 Windows 填 `C:\path\to\ffmpeg.exe`，Linux/macOS 填 `/usr/bin/ffmpeg`）。

## 连接官方 Immich 移动端 App

1. 在官方 Immich App 的服务器地址中填写 `http://<你的局域网IP>:2283`（或你的 HTTPS 反代地址）。LumaJar 已实现 `GET /.well-known/immich`，末尾无需手动拼 `/api`。
2. 使用初始化时创建的管理员邮箱与密码登录。
3. 在 App 中选择需要自动备份的相册即可开始同步。

## 兼容范围说明

LumaJar 已实现 Immich `v4.0.1` 共 153 个面向单用户的高频核心接口，覆盖备份、浏览、整理、分享、隐私空间、离线地点发现、无损编辑与通行密钥。以下能力有意不纳入支持范围：

- Docker 镜像与 `docker-compose.yml`
- 多用户后台管理（`Users (admin)`）、伴侣共享以及共享相册评论/动态
- AI/ML 能力（人脸识别、CLIP 语义搜索、OCR、视觉重复检测）
- 实时 HLS 视频转码与复杂调色滤镜编辑
- 官方 Postgres、Redis、BullMQ 运维队列与遥测接口

完整的 303 个上游接口对照矩阵与演进记录请参见 [docs/immich-api-matrix.md](docs/immich-api-matrix.md)。

## 开发与测试

```bash
go vet ./...
go test ./...

# 启用完整 Immich v4.0.1 OpenAPI 契约校验
# （需先按 docs/upstream/README.md 拉取 docs/upstream/immich-openapi-specs.json）
LUMAJAR_OPENAPI_SPEC=docs/upstream/immich-openapi-specs.json go test ./...

# 运行无头 Chrome Web 端到端测试（需本机安装 Chrome 或 Chromium）
go test -tags=e2e ./e2e/...
```

## 开源协议与合规声明

- **开源协议**：本项目基于 [MIT License](LICENSE) 开源。
- **第三方致谢**：内置离线地名索引基于 GeoNames（CC BY 4.0），详见 [THIRD_PARTY_NOTICES](THIRD_PARTY_NOTICES)。
- **商标与净室声明**：LumaJar 是面向公开 REST API 规范独立编写的非官方净室实现，与 Immich 及 FUTO 无任何隶属或背书关系，未复制、修改或再分发上游 Immich 仓库中的任何 AGPLv3 源码与前端资源。

## 相关文档

- [CHANGELOG.md](CHANGELOG.md)（版本发布说明与变更记录）
- [docs/immich-api-matrix.md](docs/immich-api-matrix.md)（接口兼容矩阵与版本记录）
- [docs/upstream/README.md](docs/upstream/README.md)（上游 OpenAPI 基线与更新方式）
- [GLOSSARY.md](GLOSSARY.md)（领域术语表）
