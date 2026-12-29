# Immich API 兼容矩阵（LumaJar）

本文档维护 LumaJar 对 Immich 客户端协议的兼容范围、实现状态与版本补丁记录。所有接口均以 `/api` 为统一前缀，字段定义以上游基线 [immich-openapi-specs.json](upstream/immich-openapi-specs.json) 为准。

- **当前对齐基线**：Immich `v4.0.1`（上游共 `303` 个接口，`43` 个业务分组，含 `OPTIONS /uploads`）
- **目标架构**：Go 单文件 `.exe` + SQLite（WAL）+ 便携 `ffmpeg.exe`（按需拉起）+ 内嵌极简 Web UI
- **兼容策略**：只实现 Lite 核心闭环，非核心接口通过能力开关关闭或返回安全空响应，未匹配路径统一记录捕获日志便于后续打补丁。

## 状态与阶段约定

| 状态 | 含义 |
| --- | --- |
| `Done` | 已完整实现并通过实机验证 |
| `Stub` | 返回安全空值或固定值（如 `[]` / `200 OK`），防止客户端初始化报错 |
| `Todo` | 计划实现，尚未开发 |
| `Skip` | 明确不做（通过配置开关隐藏或依赖重型组件） |

| 阶段 | 目标 |
| --- | --- |
| `P0` | iOS 官方客户端最小闭环：登录、备份去重与落盘、Sync v2 时间轴同步、缩略图与原图/视频浏览 |
| `P1` | 媒体体验完善：HEIC 缩略图、Live Photo 配对、断点续传 `/uploads`、本地历史目录扫描入库、Web 管理页 |
| `P2` | 按需扩展功能：相册、收藏、回收站、批量下载、堆栈、标签、基础元数据搜索、多会话管理 |

---

## 一、核心协议要点（对齐 v4.0.1）

### 1. 认证方式
上游 `securitySchemes` 支持三种凭据传递方式，P0 需同时兼容：
- `Authorization: Bearer <token>`（移动端常用）
- `Cookie: immich_access_token=<token>`（Web 端与部分图片请求常用）
- `x-api-key: <key>`（CLI 与脚本备用，P3 已实现独立 `api_keys` 表与权限隔离，仅存 SHA-256 哈希，不与 Session 混用）

### 2. 握手与配置接口变化（v4.0.1 重点）
- 上游在 v4.x 将 `GET /api/server/config` 与 `GET /api/server/features` 标为 `[DEPRECATED]`，新增了 `GET /api/public/config`（`PublicConfigDto`）和 `GET /api/config`（`UserConfigDto`）。
- 为了同时兼容当前与邻近版本客户端，**新旧两套配置接口都保留实现**，并在其中显式关闭重型特性：`machineLearning`、`smartSearch`、`facialRecognition`、`ocr`、`map`、`reverseGeocoding`、`oauth`、`passkey`、`email` 等统一设为关闭。

### 3. Sync v2 流式同步（iOS 时间轴核心）
客户端启动与刷新时通过以下 4 个接口驱动本地 SQLite 镜像：
1. `GET /api/server/ping` 与 `GET /api/server/version`（连通性与版本号/特性等级校验）
2. `POST /api/sync/stream`（入参 `SyncStreamDto { reset, types }`，其中 `types` 使用复数枚举 `SyncRequestType`，按 `application/jsonl` 逐行流式推送增量事件）
3. `POST /api/sync/ack`（入参 `SyncAckSetDto { acks: string[] }`，不含 `type` 字段，服务端需把 `entity_type` 与位点编码进自签发的 `ack` 字符串，并按当前 `session_id` 持久化）
4. `GET /api/sync/ack`（返回当前会话的 `SyncAckDto[] { ack, type }`）、`DELETE /api/sync/ack`（按当前会话重置同步位点）

P0 需在 `POST /api/sync/stream` 中识别的最小请求类型（`SyncRequestType`）与输出实体（`SyncEntityType`）：
- 请求 `AuthUsersV2` / `AuthUsersV1` → 输出 `AuthUserV2` / `AuthUserV1`
- 请求 `UsersV1` → 输出 `UserV1`
- 请求 `AssetsV2` → 输出 `AssetV2`、`AssetDeleteV1`（注意 v4.0.1 已移除 `AssetsV1` 以及 `deviceId` / `deviceAssetId`）
- 请求 `AssetExifsV1` → 输出 `AssetExifV1`
- 同步控制实体：`SyncAckV1`、`SyncResetV1`、`SyncCompleteV1`
- 客户端请求的其他 `SyncRequestType`（如 `AlbumsV3`、`MemoriesV2`、`PartnersV1`、`PeopleV1`、`StacksV1`）在 P0 阶段直接跳过不发记录，最后正常发送 `SyncCompleteV1`。

### 4. 上传双路径核验（实机首测重点）
v4.0.1 同时存在两套上传接口：
- **传统上传**：`POST /api/assets/bulk-upload-check` + `POST /api/assets`（`multipart/form-data`）
- **断点续传（v4 新增）**：`POST /api/uploads`（`application/octet-stream`，携带 `x-immich-asset-data`、`upload-length`、`upload-complete`、`repr-digest` 等头）+ `PATCH /api/uploads/{id}`（`application/partial-upload`）

P0 优先实现传统上传与查重；首次接入真机 iOS App 时通过捕获日志确认客户端实际走哪条路径，若新版 iOS 默认走 `/api/uploads`，则直接将 `/api/uploads` 提为 P0。

### 5. 未实现接口捕获机制
服务端在 `/api/*` 注册兜底处理器，开发与升级打补丁期间开启开关，记录所有未命中路由的 `Method`、`Path`、`Query`、关键请求头和精简请求体到独立日志文件，用于几分钟内定位 App 升级后的协议差异。

---

## 二、P0 最小闭环接口清单（34 个）

### 2.1 握手、版本与配置（10 个）

| Method & Path | OperationId | 阶段 | 状态 | 备注 / 坑点 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `GET /.well-known/immich` | `-`（不在 OpenAPI） | P0 | Done | 无 `/api` 前缀，返回 `{"api":{"endpoint":"/api"}}` 供移动端自动发现 API 根路径；严禁注册 `/api/.well-known/immich`（保持 404 防止拼出 `/api/api`） | `internal/server/handlers.go` (`handleWellKnownImmich`) / `server.go` |
| `GET /api/server/ping` | `pingServer` | P0 | Done | 返回 `{"res":"pong"}` | `internal/server/handlers.go` (`handlePing`) |
| `GET /api/server/version` | `getServerVersion` | P0 | Done | 必填 5 字段：`{major,minor,patch,prerelease,featureLevel}`，做成配置项方便跟随 App 版本微调 | `internal/server/handlers.go` (`handleVersion`) |
| `GET /api/server/about` | `getAboutInfo` | P0 | Done | 返回版本号与基础构建信息 | `internal/server/handlers.go` (`handleAbout`) |
| `GET /api/server/media-types` | `getSupportedMediaTypes` | P0 | Done | 返回支持的 `image`/`video`/`sidecar` 后缀清单 | `internal/server/handlers.go` (`handleMediaTypes`) |
| `GET /api/server/storage` | `getStorage` | P0 | Done | 返回目标磁盘总容量、已用与可用字节数 | `internal/server/handlers.go` (`handleStorage`) + `storage_windows.go` |
| `GET /api/public/config` | `getPublicConfig` | P0 → P7 | Done | v4 公开配置，开启密码登录，关闭 OAuth，`map` 动态透出 `config.map`，`passkey.enabled` 动态透出 `config.passkey.enabled`（默认关闭） | `internal/server/handlers.go` (`handlePublicConfig`) |
| `GET /api/config` | `getUserConfig` | P0 → P7 | Done | v4 登录后配置，开启 `trash`（`days: trash_days`），`map`/`reverseGeocoding`/`passkey` 动态透出配置开关，关闭 ML/OCR | `internal/server/handlers.go` (`handleUserConfig`) |
| `GET /api/server/config` | `getServerConfig` | P0 → P5 | Done | 上游已标 Deprecated，保留兼容旧版客户端；`isInitialized`/`isOnboarded` 真实查询 `users` 表数量，同步输出 `trashDays` 与 `mapLightStyleUrl`/`mapDarkStyleUrl` | `internal/server/handlers.go` (`handleServerConfig`) |
| `GET /api/server/features` | `getServerFeatures` | P0 → P5 | Done | 上游已标 Deprecated，保留兼容；开启 `passwordLogin`、`trash`、`search`，`map` 动态跟随 `config.map.enabled` | `internal/server/handlers.go` (`handleServerFeatures`) |

### 2.2 认证与用户（7 个）

| Method & Path | OperationId | 阶段 | 状态 | 备注 / 坑点 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `POST /api/auth/admin-sign-up` | `signUpAdmin` | P5 | Done | 公开首启注册接口（独立限流器）；`BEGIN IMMEDIATE` 单写事务原子校验 `COUNT(*)=0` 后以 bcrypt cost 12 创建首名管理员返回 `201`，初始化后永久返回 `400` | `internal/server/auth.go` (`handleAdminSignUp`) + `internal/db/db.go` (`CreateFirstAdmin`) |
| `POST /api/auth/login` | `login` | P0 | Done | 校验账号密码（bcrypt cost 12 + 原子占位 IP 限流），签发 32 字节随机 Session Token 并写入 Cookie | `internal/server/auth.go` (`handleLogin`) + `ratelimit.go` |
| `POST /api/auth/logout` | `logout` | P0 → P3 | Done | 仅限 Session 鉴权（`requireSession`），吊销当前 Session Token | `internal/server/auth.go` (`handleLogout`) |
| `POST /api/auth/change-password` | `changePassword` | P3 | Done | 仅限 Session 鉴权；校验原密码 bcrypt 与新密码长度（`>= 8`），支持 `invalidateSessions` 吊销其他会话，返回 `UserAdminResponseDto` | `internal/server/security.go` (`handleChangePassword`) + `internal/db/security.go` |
| `POST /api/auth/validateToken` | `validateAccessToken` | P0 | Done | 返回 `{"authStatus":true}` | `internal/server/auth.go` (`handleValidateToken`) |
| `GET /api/auth/status` | `getAuthStatus` | P0 → P6 | Done | 基于 Session 计算真实 `pinCode`/`isElevated`/`pinExpiresAt`（15 分钟滑动提权），API Key 固定 `isElevated: false` | `internal/server/auth.go` (`handleAuthStatus`) |
| `GET /api/users/me` | `getMyUser` | P0 → P5 | Done | 返回当前用户完整 `UserAdminResponseDto`（含真实 `avatarColor`/`profileImagePath`/`profileChangedAt` 与配额） | `internal/server/handlers.go` (`handleGetMe`) |
| `PATCH /api/users/me` | `updateMyUser` | P5 | Done | 需 `user.update`；持久化 `name`/`email`/`avatarColor`（校验 10 种枚举与邮箱格式），推进 `updated_at` | `internal/server/profile.go` (`handleUpdateMe`) + `internal/db/profile.go` |
| `GET /api/users/me/preferences` | `getMyPreferences` | P0 → P5 | Done | 从 SQLite 读取并返回强类型 13 块 `UserPreferencesResponseDto` | `internal/server/profile.go` (`handleGetMyPreferences`) + `internal/db/profile.go` |
| `PATCH /api/users/me/preferences` | `updateMyPreferences` | P5 | Done | 需 `userPreference.update`；局部合并校验并持久化；`avatar.color` 同步至 `users.avatar_color` 不写入响应体 | `internal/server/profile.go` (`handleUpdateMyPreferences`) + `internal/db/profile.go` |
| `POST /api/users/profile-image` | `createProfileImage` | P5 | Done | 需 `userProfileImage.update`；校验 `<=10 MiB` 与 JPEG/PNG/WebP 魔数，原子落盘 `data/profiles/`，推进 `users.updated_at`，返回 `201` | `internal/server/profile.go` (`handleUploadProfileImage`) |
| `DELETE /api/users/profile-image` | `deleteProfileImage` | P5 | Done | 需 `userProfileImage.delete`；删除磁盘头像、刷新 `profile_changed_at` 与 `updated_at`，返回 `204` | `internal/server/profile.go` (`handleDeleteProfileImage`) |
| `GET /api/users/{id}/profile-image` | `getProfileImage` | P0 → P5 | Done | 存在头像时带 `ETag`/`304` 流式输出，无头像返回 `404` | `internal/server/profile.go` (`handleProfileImage`) |

### 2.3 Sync v2 同步（4 个）

| Method & Path | OperationId | 阶段 | 状态 | 备注 / 坑点 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `POST /api/sync/stream` | `getSyncStream` | P0 | Done | 核心流式接口，按 `jsonl` 输出增量资产、EXIF 与删除事件并逐行 `Flush()` | `internal/server/sync.go` (`handleSyncStream`) + `internal/db/sync.go` |
| `GET /api/sync/ack` | `getSyncAck` | P0 | Done | 按当前 `session_id` 返回 `SyncAckDto[]`（`{ack,type}`） | `internal/server/sync.go` (`handleGetSyncAck`) |
| `POST /api/sync/ack` | `sendSyncAck` | P0 | Done | 接收 `{acks: string[]}`，解析 `ack` 内编码的 `entity_type` 与 `seq` 并按当前会话单事务 `MAX` 落库 | `internal/server/sync.go` (`handleSetSyncAck`) |
| `DELETE /api/sync/ack` | `deleteSyncAck` | P0 | Done | 按可选 `types` 或全量清空当前会话游标以触发重同步 | `internal/server/sync.go` (`handleDeleteSyncAck`) |

### 2.4 上传、去重与资产管理（9 个）

| Method & Path | OperationId | 阶段 | 状态 | 备注 / 坑点 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `POST /api/assets/bulk-upload-check` | `checkBulkUpload` | P0 | Done | `checksum` 支持 Base64 或 Hex 编码的 SHA-1，统一归一化解码后返回 `accept`/`reject` | `internal/server/assets.go` (`handleBulkUploadCheck`) |
| `POST /api/assets` | `uploadAsset` | P0 | Done | 接收 `AssetMediaCreateDto`（含可选 `x-immich-checksum` 头），按拍摄日期落盘 `YYYY/MM/`，写 SQLite 并触发异步缩略图 | `internal/server/assets.go` (`handleUploadAsset`) + `internal/media/` |
| `GET /api/assets/{id}` | `getAssetInfo` | P0 | Done | 返回单张资产详情与 EXIF | `internal/server/assets.go` (`handleGetAsset`) |
| `GET /api/assets/{id}/thumbnail` | `viewAsset` | P0 | Done | 支持 `size=thumbnail|preview|fullsize`（`fullsize` 降级返回 preview/原图），带 ETag/304 | `internal/server/assets.go` (`handleGetAssetThumbnail`) |
| `GET /api/assets/{id}/original` | `downloadAsset` | P0 | Done | 返回原图/原视频，支持 `Range` 与正确 `Content-Type` | `internal/server/assets.go` (`handleGetAssetOriginal`) |
| `GET /api/assets/{id}/video/playback` | `playAssetVideo` | P0 | Done | 直出原视频流并支持 HTTP `Range`（206），不做重型转码 | `internal/server/assets.go` (`handleGetAssetVideoPlayback`) |
| `DELETE /api/assets` | `deleteAssets` | P0 | Done | 软删或硬删（释放 `checksum` 保留墓碑），并推进 `sync_seq` 生成 `AssetDeleteV1` | `internal/server/assets.go` (`handleDeleteAssets`) + `internal/db/assets.go` |
| `PUT /api/assets/metadata` | `updateBulkAssetMetadata` | P0 Stub → P6 | Done | 需 `asset.update`；持久化键值 JSON 至 `asset_metadata`（单值 `<=64 KiB`、单图 `<=32` 键），推进 `sync_seq` | `internal/server/asset_metadata.go` (`handleUpdateAssetMetadata`) + `internal/db/asset_metadata.go` |
| `DELETE /api/assets/metadata` | `deleteBulkAssetMetadata` | P0 Stub → P6 | Done | 需 `asset.update`；软删命中键并推进 `sync_seq`（推 `AssetMetadataDeleteV1`），返回 `204` | `internal/server/asset_metadata.go` (`handleDeleteAssetMetadata`) + `internal/db/asset_metadata.go` |

### 2.5 首页防报错兜底（4 个）

| Method & Path | OperationId | 阶段 | 状态 | 备注 / 坑点 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `GET /api/albums` | `getAllAlbums` | P0 → P2 | Done | P0 Stub 已转正，返回当前用户未删除相册列表 `AlbumResponseDto[]`，支持 `assetId`/`name` 筛选 | `internal/server/albums.go` (`handleListAlbums`) + `internal/db/albums.go` |
| `GET /api/memories` | `searchMemories` | P0 Stub → P4 | Done | 按 `for`/`id`/`isSaved`/`isTrashed`/`isUpcoming`/`order`/`page`/`size`/`type` 查询回忆及关联 `assets`（未设置时间字段省略） | `internal/server/memories.go` (`handleListMemories`) + `internal/db/memories.go` |
| `GET /api/partners` | `getPartners` | P0 | Stub | 返回 `[]` | `internal/server/handlers.go` (`handleEmptyArray`) |
| `GET /api/notifications` | `getNotifications` | P0 | Stub | 返回 `[]` | `internal/server/handlers.go` (`handleEmptyArray`) |

---

## 三、P1 完善媒体与断点续传清单

| Method & Path | OperationId | 阶段 | 状态 | 说明 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `POST /api/uploads` | `startUpload` | P1 → P4 | Done | v4 可恢复上传入口，解析 RFC 9651 `repr-digest`/`x-immich-asset-data`/`upload-complete`/`upload-length`，去重直返 `200 duplicate`，分块返回 `201` + `Location`/`Upload-Offset`/`Upload-Complete` | `internal/server/uploads.go` (`handleStartUpload`) + `internal/db/uploads.go` |
| `PATCH /api/uploads/{id}` | `resumeUpload` | P1 → P4 | Done | `application/partial-upload` 追加分块，偏移不符返回 `409` + `Upload-Offset`，未完成返回 `204`，完成校验 SHA-1 入库返回 `200` | `internal/server/uploads.go` (`handleResumeUpload`) + `internal/db/uploads.go` |
| `GET /api/uploads/{id}` | `getUploadStatus` | P1 → P4 | Done | 查询已接收偏移量（`204` + `Upload-Offset`/`Upload-Complete`/`Upload-Length`/`Upload-Limit`） | `internal/server/uploads.go` (`handleGetUploadStatus`) + `internal/db/uploads.go` |
| `DELETE /api/uploads/{id}` | `cancelUpload` | P1 → P4 | Done | 取消上传并删除临时分片与数据库记录，返回 `204` | `internal/server/uploads.go` (`handleCancelUpload`) + `internal/db/uploads.go` |
| `PATCH /api/assets` | `updateAssets` | P1 → P3 | Done | 批量更新 `isFavorite`/`visibility`/`dateTimeOriginal`/`description`（仅改 SQLite 不改原图），单事务推进 `sync_seq`，返回 `204` | `internal/server/timeline.go` (`handleUpdateAssets`) + `internal/db/assets.go` |
| `PATCH /api/assets/{id}` | `updateAsset` | P1 → P3 | Done | 单张更新 `isFavorite`/`visibility`/`dateTimeOriginal`/`description`（空串输出 `null`），单事务推进 `sync_seq`，返回 `200` 详情 | `internal/server/timeline.go` (`handleUpdateAsset`) + `internal/db/assets.go` |
| `GET /api/assets/statistics` | `getAssetStatistics` | P1 | Done | 按当前用户统计 `images`/`videos`/`total`，支持 `isFavorite`/`visibility`/`isTrashed` | `internal/server/timeline.go` (`handleGetAssetStatistics`) + `internal/db/timeline.go` |
| `GET /api/timeline/buckets` | `getTimeBuckets` | P1 → P2 | Done | 按月聚合（`YYYY-MM-01`），支持 `isFavorite`/`visibility`（默认 `timeline`）/`order`，P2 新增 `isTrashed=true`（排除墓碑）与 `albumId` | `internal/server/timeline.go` (`handleGetTimeBuckets`) + `internal/db/timeline.go` |
| `GET /api/timeline/bucket` | `getTimeBucket` | P1 → P2 | Done | 返回 `TimeBucketAssetResponseDto` 14 必填列（`ratio` 防除零回退 `1.0`、`duration` 毫秒或 `null`），P2 新增 `isTrashed=true` 与 `albumId` | `internal/server/timeline.go` (`handleGetTimeBucket`) + `internal/db/timeline.go` |
| `GET /api/server/version-check` | `getVersionCheck` | P1 | Stub | 鉴权返回 `{"checkedAt": null, "releaseVersion": null}`，屏蔽升级提醒报错 | `internal/server/handlers.go` (`handleVersionCheck`) |
| `GET /api/server/license` | `getServerLicense` | P1 | Stub | 鉴权返回 `404`（未激活），避免客户端异常 | `internal/server/handlers.go` (`handleLicenseNotFound`) |
| `GET /api/users/me/license` | `getUserLicense` | P1 | Stub | 鉴权返回 `404`（未激活），同上 | `internal/server/handlers.go` (`handleLicenseNotFound`) |

P1 非 API 重点能力：
- **本地目录扫描器**：只读扫描现有 NAS 照片目录（如 `D:\...`），提取拍摄时间、尺寸、SHA-1、生成缩略图并写入 SQLite，自动通过 Sync v2 下发到手机时间轴。
- **HEIC 与 Live Photo 支持**：调用便携 `ffmpeg.exe` 或轻量解码库生成 HEIC 缩略图与视频封面，关联 iPhone 实况照片的 `livePhotoVideoId`。
- **内嵌极简 Web 管理页**：查看磁盘与索引状态、触发目录扫描、查看未实现接口捕获日志、基础网页时间轴看图。

---

## 四、P2 已落地与后续扩展模块

### 4.1 P2 已实现接口清单（14 个）

| Method & Path | OperationId | 阶段 | 状态 | 说明 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `POST /api/trash/restore` | `restoreTrash` | P2 | Done | 还原当前用户全部 `Trashed Asset` 并推进 `sync_seq`，返回 `TrashResponseDto { count }` | `internal/server/trash.go` (`handleRestoreTrash`) + `internal/db/assets.go` |
| `POST /api/trash/restore/assets` | `restoreAssets` | P2 | Done | 接收 `BulkIdsDto { ids }`，批量还原当前用户 `Trashed Asset`，返回 `{ count }` | `internal/server/trash.go` (`handleRestoreTrashAssets`) + `internal/db/assets.go` |
| `POST /api/trash/empty` | `emptyTrash` | P2 | Done | 永久清除当前用户全部 `Trashed Asset`（删磁盘文件、转 `Tombstone`、清相册关联、推进 `sync_seq`） | `internal/server/trash.go` (`handleEmptyTrash`) + `internal/db/assets.go` |
| `GET /api/albums` | `getAllAlbums` | P2 | Done | 查询当前用户未删除相册，支持 `assetId`/`name` 筛选，含 `assetCount`/日期范围/封面回退 | `internal/server/albums.go` (`handleListAlbums`) + `internal/db/albums.go` |
| `POST /api/albums` | `createAlbum` | P2 | Done | 创建相册并关联当前用户 `Active Asset`，返回 `201 Created` `AlbumResponseDto` | `internal/server/albums.go` (`handleCreateAlbum`) + `internal/db/albums.go` |
| `GET /api/albums/{id}` | `getAlbumInfo` | P2 | Done | 返回单本相册元数据（v4.0.1 契约不含 `assets` 数组），`albumUsers` 含当前 `owner` | `internal/server/albums.go` (`handleGetAlbum`) + `internal/db/albums.go` |
| `PATCH /api/albums/{id}` | `updateAlbumInfo` | P2 | Done | 更新名称、描述、封面、排序、置顶并推进 `sync_seq` | `internal/server/albums.go` (`handleUpdateAlbum`) + `internal/db/albums.go` |
| `DELETE /api/albums/{id}` | `deleteAlbum` | P2 | Done | 标记相册与关联墓碑并推进 `sync_seq`（不删底层 `Asset`），返回 `204` | `internal/server/albums.go` (`handleDeleteAlbum`) + `internal/db/albums.go` |
| `PUT /api/albums/{id}/assets` | `addAssetsToAlbum` | P2 | Done | 批量加入 `Active Asset`，按 `BulkIdResponseDto[]` 返回（已存在返回 `duplicate`） | `internal/server/albums.go` (`handleAddAlbumAssets`) + `internal/db/albums.go` |
| `DELETE /api/albums/{id}/assets` | `removeAssetFromAlbum` | P2 | Done | 批量移出相册并推进关联墓碑 `sync_seq`，返回 `BulkIdResponseDto[]` | `internal/server/albums.go` (`handleRemoveAlbumAssets`) + `internal/db/albums.go` |
| `POST /api/download/info` | `getDownloadInfo` | P2 | Done | 按 `assetIds` 或 `albumId` 计算分包与总字节数（受 `download_archive_max_bytes` 限制），返回 `201` | `internal/server/download.go` (`handleDownloadInfo`) + `internal/db/download.go` |
| `POST /api/download/archive` | `downloadArchive` | P2 | Done | 流式输出无压缩 ZIP（`zip.Store`），重名文件自动追加短后缀，超上限返回 `413` | `internal/server/download.go` (`handleDownloadArchive`) + `internal/db/download.go` |
| `POST /api/search/metadata` | `searchAssets` | P2 → P3 | Done | 兼容顶层字段与 v4.0.1 结构化 `filter` 子集（文件名、描述 `description`、日期、类型、收藏、品牌/机型/镜头、排序、分页），默认排除回收站、墓碑与 `hidden` 伴生视频 | `internal/server/search.go` (`handleSearchMetadata`) + `internal/db/search.go` |
| `GET /api/search/suggestions` | `getSearchSuggestions` | P2 | Done | 必填 `type` 枚举校验；支持 `camera-make`/`camera-model`/`camera-lens-model` 级联去重排序建议，地理枚举返回 `[]`，非法值 `400` | `internal/server/search.go` (`handleSearchSuggestions`) + `internal/db/search.go` |

Sync v2 增量流同步扩展（`internal/server/sync.go` + `internal/db/sync.go`）：
- `AssetsV2` / `AssetExifsV1` 口径校准：`Active Asset` 与 `Trashed Asset` 输出 `AssetV2`（软删填充 `deletedAt`），仅 `Tombstone` 输出 `AssetDeleteV1`。
- 新增 `AlbumsV2`（`AlbumV2`/`AlbumDeleteV1`）、`AlbumsV3`（`AlbumV3`/`AlbumDeleteV1`）、`AlbumUsersV1`（`AlbumUserV1`/`AlbumUserDeleteV1`）、`AlbumToAssetsV1`（`AlbumToAssetV1`/`AlbumToAssetDeleteV1`），并扩展 `sync/ack` 实体白名单。

### 4.2 P3 已实现安全管理接口（10 个）

| Method & Path | OperationId | 阶段 | 状态 | 说明 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `GET /api/sessions` | `getSessions` | P3 | Done | 仅限 Session 鉴权；返回 `SessionResponseDto[]`（含 `deviceType`/`deviceOS`/`appVersion`/`current`，省略 `expiresAt`） | `internal/server/security.go` (`handleListSessions`) + `internal/db/security.go` |
| `DELETE /api/sessions` | `deleteAllSessions` | P3 | Done | 仅限 Session 鉴权；吊销除当前会话外的全部其他会话，返回 `204` | `internal/server/security.go` (`handleDeleteOtherSessions`) + `internal/db/security.go` |
| `DELETE /api/sessions/{id}` | `deleteSession` | P3 | Done | 仅限 Session 鉴权；校验本人归属并吊销指定会话，返回 `204` | `internal/server/security.go` (`handleDeleteSession`) + `internal/db/security.go` |
| `GET /api/api-keys` | `getApiKeys` | P3 | Done | 仅限 Session 鉴权；返回 `ApiKeyResponseDto[]`（绝不返回 `secret` 或哈希） | `internal/server/security.go` (`handleListAPIKeys`) + `internal/db/security.go` |
| `POST /api/api-keys` | `createApiKey` | P3 | Done | 仅限 Session 鉴权；按上游 172 项 `Permission` 枚举校验，入库 SHA-256 哈希，返回 `201` 含 7 个必填顶层字段的 `ApiKeyCreateResponseDto` 与一次性 `secret` | `internal/server/security.go` (`handleCreateAPIKey`) + `internal/db/security.go` |
| `GET /api/api-keys/me` | `getMyApiKey` | P3 | Done | 仅限 `x-api-key` 调用返回 `200` `ApiKeyResponseDto`；Session 调用固定返回 `400` | `internal/server/security.go` (`handleGetMyAPIKey`) |
| `GET /api/api-keys/{id}` | `getApiKey` | P3 | Done | 仅限 Session 鉴权；校验本人归属返回 `ApiKeyResponseDto` | `internal/server/security.go` (`handleGetAPIKey`) + `internal/db/security.go` |
| `PATCH /api/api-keys/{id}` | `updateApiKey` | P3 | Done | 仅限 Session 鉴权；更新名称与/或合法权限列表 | `internal/server/security.go` (`handleUpdateAPIKey`) + `internal/db/security.go` |
| `DELETE /api/api-keys/{id}` | `deleteApiKey` | P3 | Done | 仅限 Session 鉴权；校验本人归属并吊销密钥，返回 `204` | `internal/server/security.go` (`handleDeleteAPIKey`) + `internal/db/security.go` |
| `POST /api/auth/change-password` | `changePassword` | P3 | Done | 仅限 Session 鉴权；核对原密码 bcrypt、新密码 `>= 8` 位，支持 `invalidateSessions`，返回 `200` `UserAdminResponseDto` | `internal/server/security.go` (`handleChangePassword`) + `internal/db/security.go` |

权限边界（P6 已对齐上游 `x-immich-permission`）：
- `requireSession` 强制拒绝所有 `x-api-key`（返回 `403`），覆盖 `/api/admin/*`、`/api/auth/change-password`、`/api/auth/logout`、6 个 PIN/锁接口（`POST/PUT/DELETE /api/auth/pin-code`、`POST /api/auth/session/lock|unlock`、`POST /api/sessions/{id}/lock`）、`/api/sessions*`（含 `PATCH /api/sessions/{id}`）、`/api/sync/*` 及除 `GET /api/api-keys/me` 外的 `/api/api-keys*`（含 `POST /api/api-keys/{id}/rotate`）。
- 显式绑定 `requirePerm(perm)` 的路由要求 API Key 携带 `"all"` 或对应的上游 `x-immich-permission`（例如 `asset.read`/`asset.update`/`asset.statistics`/`job.create`/`album.read`/`album.statistics`/`albumAsset.create`/`server.statistics`/`user.read`/`user.update`/`userPreference.update`/`userProfileImage.*`/`userOnboarding.*`/`userConfig.read`/`stack.*`/`tag.*`/`sharedLink.*`/`memory.*`/`map.*`/`asset.upload`），不再一刀切拒绝全部写请求；`requirePerm(apiKeyAccessReadOnly)` 放行只读 POST（`POST /api/search/metadata`、`POST /api/tags/assets/search`）；未显式绑定 `requirePerm` 的路由仍沿用默认策略（`GET`/`HEAD` 与只读下载 POST 放行，其余写请求需 `"all"`）。

### 4.3 P4 已实现接口清单（26 个，含 Socket.IO 实时推送）

#### 实时推送（1 个）

| Method & Path | OperationId | 阶段 | 状态 | 说明 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `GET /api/socket.io/` | `-`（Socket.IO v4） | P4 | Done | 纯 Go Engine.IO v4 + Socket.IO v4 WebSocket 服务（同时兼容 `/api/socket.io`），支持 `40` auth 鉴权、心跳超时断连与 `on_upload_success`/`AssetUploadReadyV2`/`on_asset_update`/`on_asset_trash`/`on_asset_restore`/`on_asset_delete`/`on_album_update`/`on_session_delete` 广播 | `internal/realtime/hub.go` + `internal/server/realtime.go` |

#### v4 断点续传（6 个，含 4 个 P1 转正接口）

| Method & Path | OperationId | 阶段 | 状态 | 说明 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `OPTIONS /api/uploads` | `uploadOptions` | P4 | Done | 公开返回 `200`、`Accept-Patch: application/partial-upload`、`Upload-Limit: max-age=86400` | `internal/server/uploads.go` (`handleUploadOptions`) |
| `POST /api/uploads` | `startUpload` | P4 | Done | 同上（需 `asset.upload` 或 `all`） | `internal/server/uploads.go` (`handleStartUpload`) |
| `GET /api/uploads/{id}` | `getUploadStatus` | P4 | Done | 同上（禁止只读 API Key，需 `asset.upload` 或 `all`） | `internal/server/uploads.go` (`handleGetUploadStatus`) |
| `PATCH /api/uploads/{id}` | `resumeUpload` | P4 | Done | 同上（per-session 互斥锁防并发偏移破坏） | `internal/server/uploads.go` (`handleResumeUpload`) |
| `DELETE /api/uploads/{id}` | `cancelUpload` | P4 | Done | 同上（需 `asset.upload` 或 `all`） | `internal/server/uploads.go` (`handleCancelUpload`) |
| `PUT /api/uploads/{id}/sidecar` | `uploadSidecar` | P4 | Done | 校验归属后返回 `204` 安全 Stub（不落盘 XMP） | `internal/server/uploads.go` (`handleUploadSidecar`) |

#### 只读外链分享（9 个）

| Method & Path | OperationId | 阶段 | 状态 | 说明 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `GET /api/shared-links/me` | `getMySharedLink` | P4 | Done | 匿名按 `?key=`/`?slug=` 解析；密码保护未解锁返回 `401`（`Password required`） | `internal/server/shared_links.go` (`handleGetMySharedLink`) |
| `POST /api/shared-links/login` | `loginSharedLink` | P4 | Done | 独立限流防爆破，校验密码签发 `lumajar_sl_<id>` HMAC Cookie，返回 `201` | `internal/server/shared_links.go` (`handleLoginSharedLink`) |
| `GET /api/shared-links` | `getAllSharedLinks` | P4 | Done | 需 `sharedLink.read`，支持 `albumId`/`id` 过滤 | `internal/server/shared_links.go` (`handleListSharedLinks`) |
| `POST /api/shared-links` | `createSharedLink` | P4 | Done | 需 `sharedLink.create`，永久禁用 `allowUpload: true`，返回 `201` | `internal/server/shared_links.go` (`handleCreateSharedLink`) |
| `GET /api/shared-links/{id}` | `getSharedLinkById` | P4 | Done | 需 `sharedLink.read` | `internal/server/shared_links.go` (`handleGetSharedLink`) |
| `PATCH /api/shared-links/{id}` | `updateSharedLink` | P4 | Done | 需 `sharedLink.update`，支持改密/清密与过期时间 | `internal/server/shared_links.go` (`handleUpdateSharedLink`) |
| `DELETE /api/shared-links/{id}` | `removeSharedLink` | P4 | Done | 需 `sharedLink.delete`，返回 `204` | `internal/server/shared_links.go` (`handleDeleteSharedLink`) |
| `PUT /api/shared-links/{id}/assets` | `addSharedLinkAssets` | P4 | Done | 需 `sharedLink.update`，`AssetIdsDto` → `AssetIdsResponseDto[]` | `internal/server/shared_links.go` (`handleAddSharedLinkAssets`) |
| `DELETE /api/shared-links/{id}/assets` | `removeSharedLinkAssets` | P4 | Done | 需 `sharedLink.update`，`AssetIdsDto` → `AssetIdsResponseDto[]` | `internal/server/shared_links.go` (`handleRemoveSharedLinkAssets`) |

#### 文件夹视图（2 个）

| Method & Path | OperationId | 阶段 | 状态 | 说明 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `GET /api/view/folder/unique-paths` | `getUniqueOriginalPaths` | P4 | Done | 返回规范化逻辑路径列表（主库根目录 `"."`，外部库 `"external/<name>[/<rel>]"`） | `internal/server/folders.go` (`handleGetUniqueFolderPaths`) |
| `GET /api/view/folder` | `getAssetsByOriginalPath` | P4 | Done | 必填 `path`，返回活跃时间轴资产 `AssetResponseDto[]`（隐藏归档与回收站） | `internal/server/folders.go` (`handleGetAssetsByFolder`) |

#### 历史上的今天 Memories（8 个）

| Method & Path | OperationId | 阶段 | 状态 | 说明 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `GET /api/memories` | `searchMemories` | P4 | Done | 查询 `on_this_day`/`birthday` 回忆及 `assets`；未设置时间字段省略（不输出 `null`） | `internal/server/memories.go` (`handleListMemories`) + `internal/db/memories.go` |
| `GET /api/memories/statistics` | `memoriesStatistics` | P4 | Done | 返回 `{"total": N}` | `internal/server/memories.go` (`handleGetMemoryStatistics`) |
| `POST /api/memories` | `createMemory` | P4 | Done | 需 `memory.create`，创建回忆并先 `Memory` 后 `MemoryToAsset` 分配 `sync_seq`，返回 `201` | `internal/server/memories.go` (`handleCreateMemory`) |
| `GET /api/memories/{id}` | `getMemory` | P4 | Done | 返回单条回忆及活跃 `assets` | `internal/server/memories.go` (`handleGetMemory`) |
| `PATCH /api/memories/{id}` | `updateMemory` | P4 | Done | 需 `memory.update`，更新 `isSaved`/`seenAt`/`memoryAt` 并推进 `sync_seq` | `internal/server/memories.go` (`handleUpdateMemory`) |
| `DELETE /api/memories/{id}` | `deleteMemory` | P4 | Done | 需 `memory.delete`，软删并推进 `sync_seq` 发 `MemoryDeleteV1`，返回 `204` | `internal/server/memories.go` (`handleDeleteMemory`) |
| `PUT /api/memories/{id}/assets` | `addMemoryAssets` | P4 | Done | 需 `memoryAsset.create`，返回 `BulkIdResponseDto[]` | `internal/server/memories.go` (`handleAddMemoryAssets`) |
| `DELETE /api/memories/{id}/assets` | `removeMemoryAssets` | P4 | Done | 需 `memoryAsset.delete`，软删关联并发 `MemoryToAssetDeleteV1`，返回 `BulkIdResponseDto[]` | `internal/server/memories.go` (`handleRemoveMemoryAssets`) |

Sync v2 扩展：`MemoriesV1`/`MemoriesV2`（输出 `MemoryV1`/`MemoryV2`/`MemoryDeleteV1`，4 个可选时间字段必填可空输出 `null`）与 `MemoryToAssetsV1`/`MemoryToAssetsV2`（输出 `MemoryToAssetV1`/`MemoryToAssetV2`/`MemoryToAssetDeleteV1`）；资产清除为 `Tombstone` 时同事务软删关联 `memory_assets`。

### 4.4 P5 已实现接口清单（26 个，含 Stacks、Tags、Profile/Preferences、Map 与首启注册）

#### 连拍堆叠 Stacks（7 个）

| Method & Path | OperationId | 阶段 | 状态 | 说明 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `GET /api/stacks` | `searchStacks` | P5 | Done | 需 `stack.read`，支持 `primaryAssetId` 过滤，返回 `StackResponseDto[]` | `internal/server/stacks.go` (`handleListStacks`) + `internal/db/stacks.go` |
| `POST /api/stacks` | `createStack` | P5 | Done | 需 `stack.create`，校验 `>= 2` 张活跃资产，先移出原堆叠，首张为封面，返回 `201` | `internal/server/stacks.go` (`handleCreateStack`) + `internal/db/stacks.go` |
| `DELETE /api/stacks` | `deleteStacks` | P5 | Done | 需 `stack.delete`，批量解散堆叠（不删资产），推进 `sync_seq`，返回 `204` | `internal/server/stacks.go` (`handleDeleteStacks`) + `internal/db/stacks.go` |
| `GET /api/stacks/{id}` | `getStack` | P5 | Done | 需 `stack.read`，返回 `StackResponseDto`（仅含未删除非隐藏成员） | `internal/server/stacks.go` (`handleGetStack`) + `internal/db/stacks.go` |
| `PATCH /api/stacks/{id}` | `updateStack` | P5 | Done | 需 `stack.update`，校验并切换 `primaryAssetId` 封面，推进 `sync_seq` | `internal/server/stacks.go` (`handleUpdateStack`) + `internal/db/stacks.go` |
| `DELETE /api/stacks/{id}` | `deleteStack` | P5 | Done | 需 `stack.delete`，解散指定堆叠（不删资产），推进 `sync_seq`，返回 `204` | `internal/server/stacks.go` (`handleDeleteStack`) + `internal/db/stacks.go` |
| `DELETE /api/stacks/{id}/assets/{assetId}` | `removeAssetFromStack` | P5 | Done | 需 `stack.update`，移出单张；剩余 `>=2` 自动晋升封面，`<2` 自动解散堆叠 | `internal/server/stacks.go` (`handleRemoveAssetFromStack`) + `internal/db/stacks.go` |

Sync v2 扩展：新增 `StacksV1`（输出 `StackV1`/`StackDeleteV1`），`SyncAssetV2` 输出真实 `stackId`（先 `AssetsV2` 后 `StacksV1`），`sync/ack` 纳入 `StackV1`/`StackDeleteV1`。时间轴主视图默认折叠为封面并输出 `[stackId, countString]` 字符串二元组；匿名外链剥离 `stack: null` 与 `tags: []`。

#### 手动层级标签 Tags（11 个）

| Method & Path | OperationId | 阶段 | 状态 | 说明 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `GET /api/tags` | `getAllTags` | P5 | Done | 返回当前用户全部标签（`value ASC`），空 `color`/`parentId` 省略 | `internal/server/tags.go` (`handleListTags`) + `internal/db/tags.go` |
| `POST /api/tags` | `createTag` | P5 | Done | 需 `tag.create`，单级创建（禁含 `/`），校验 hex `color`，返回 `201` | `internal/server/tags.go` (`handleCreateTag`) + `internal/db/tags.go` |
| `PUT /api/tags` | `upsertTags` | P5 | Done | 需 `tag.create`，按 `/` 逐级幂等创建/复用父子标签 | `internal/server/tags.go` (`handleUpsertTags`) + `internal/db/tags.go` |
| `PUT /api/tags/assets` | `bulkTagAssets` | P5 | Done | 需 `tag.asset`，批量打标（过滤非法/回收站/隐藏资产），返回 `{ count }` | `internal/server/tags.go` (`handleBulkTagAssets`) + `internal/db/tags.go` |
| `DELETE /api/tags/assets` | `bulkUntagAssets` | P5 | Done | 需 `tag.asset`，批量解标，返回 `{ count }` | `internal/server/tags.go` (`handleBulkUntagAssets`) + `internal/db/tags.go` |
| `POST /api/tags/assets/search` | `getTagsForAssets` | P5 | Done | 只读 POST（只读 API Key 放行），`TagsForAssetsDto` → `TagsForAssetsResponseDto[]` | `internal/server/tags.go` (`handleQueryTagsForAssets`) + `internal/db/tags.go` |
| `GET /api/tags/{id}` | `getTagById` | P5 | Done | 返回单条 `TagResponseDto` | `internal/server/tags.go` (`handleGetTag`) + `internal/db/tags.go` |
| `PATCH /api/tags/{id}` | `updateTag` | P5 | Done | 需 `tag.update`，改名级联更新后代 `value`（禁含 `/`），`color: null` 清空 | `internal/server/tags.go` (`handleUpdateTag`) + `internal/db/tags.go` |
| `DELETE /api/tags/{id}` | `deleteTag` | P5 | Done | 需 `tag.delete`，级联删子标签与 `tag_assets`（不删资产），返回 `204` | `internal/server/tags.go` (`handleDeleteTag`) + `internal/db/tags.go` |
| `PUT /api/tags/{id}/assets` | `tagAssets` | P5 | Done | 需 `tag.asset`，按 `BulkIdResponseDto[]` 返回（拒绝墓碑/回收站/隐藏资产） | `internal/server/tags.go` (`handleTagAssets`) + `internal/db/tags.go` |
| `DELETE /api/tags/{id}/assets` | `untagAssets` | P5 | Done | 需 `tag.asset`，按 `BulkIdResponseDto[]` 解标 | `internal/server/tags.go` (`handleUntagAssets`) + `internal/db/tags.go` |

联动：时间轴 `/api/timeline/buckets*` 新增 `tagId` 参数；元数据搜索 `POST /api/search/metadata` 支持顶层 `tagIds`、`filter.tagIds`（`all`/`any`/`none`）与 `filter.hasTags`；`GET /api/assets/{id}` 附带 `tags`。

#### 个人资料与偏好（5 个，见 2.2 节）

`PATCH /api/users/me`、`GET/PATCH /api/users/me/preferences`、`POST/DELETE /api/users/profile-image`、`GET /api/users/{id}/profile-image` 已全部转正并联动 `UserAdminResponseDto`、`LoginResponseDto`、`AssetResponseDto.owner`、`SyncAuthUserV2`/`SyncAuthUserV1`/`SyncUserV1`。

#### 按需开启纯 GPS 足迹地图（2 个）

| Method & Path | OperationId | 阶段 | 状态 | 说明 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `GET /api/map/markers` | `getMapMarkers` | P5 | Done | 需 `map.read`，SQL 查 `assets JOIN asset_exif` 非空合法经纬度，支持 `isArchived`/`isFavorite`/`fileCreatedAfter`/`fileCreatedBefore` | `internal/server/map.go` (`handleGetMapMarkers`) + `internal/db/map.go` |
| `GET /api/map/reverse-geocode` | `reverseGeocode` | P5 → P7 | Done | 需 `map.search`，校验必填有限经纬度（越界/`NaN`/`Inf` 返回 `400`），启用 `reverse_geocoding` 时查询内置离线 GeoNames `Place Index` 返回 `city`/`state`/`country` | `internal/server/map.go` (`handleReverseGeocode`) + `internal/geo/geo.go` |

配置默认 `map.enabled = false`（纯内网零外网请求）；开启后 `light_style`/`dark_style` 供 iOS MapLibre 原生渲染，Web 私有路由 `/api/admin/status` 透出 `map.tileUrl` 驱动零 CDN 内嵌 `/map` 视图。

#### 空库首启管理员注册（1 个，见 2.2 节）

`POST /api/auth/admin-sign-up` + Web `/auth/setup` 首启向导页，以及 `internal/server/storage_unix.go` 跨 Linux/macOS 原生单文件编译。

### 4.5 P6 已实现接口清单（25 个新接口 + 3 个转正接口，协议收口）

#### 锁定文件夹与 PIN 提权（6 个新接口 + `GET /api/auth/status` 转正）

| Method & Path | OperationId | 阶段 | 状态 | 说明 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `POST /api/auth/pin-code` | `setupPinCode` | P6 | Done | `requireSession`；6 位数字 PIN bcrypt cost 12 落库（已设返回 `400`），返回 `204` | `internal/server/auth.go` (`handleSetupPinCode`) + `internal/db/security.go` |
| `PUT /api/auth/pin-code` | `changePinCode` | P6 | Done | `requireSession`；以原 PIN 或密码校验（失败走 `pinLimiter` 返回 `400`），清空其他会话 `pin_expires_at` | `internal/server/auth.go` (`handleChangePinCode`) + `internal/db/security.go` |
| `DELETE /api/auth/pin-code` | `resetPinCode` | P6 | Done | `requireSession`；清空 `pin_code_hash` 与全部会话提权，既有 `Locked Asset` 保持锁定不外泄 | `internal/server/auth.go` (`handleResetPinCode`) + `internal/db/security.go` |
| `POST /api/auth/session/lock` | `lockAuthSession` | P6 | Done | `requireSession`；立即清空当前会话 `pin_expires_at`，返回 `204` | `internal/server/auth.go` (`handleLockAuthSession`) |
| `POST /api/auth/session/unlock` | `unlockAuthSession` | P6 | Done | `requireSession`；PIN 或密码解锁签发 15 分钟滑动 `Elevated Session`（`pinLimiter` 5 次/分） | `internal/server/auth.go` (`handleUnlockAuthSession`) |
| `POST /api/sessions/{id}/lock` | `lockSession` | P6 | Done | `requireSession`；远程锁定本人名下指定会话（不存在返回 `404`），返回 `204` | `internal/server/security.go` (`handleLockSession`) |
| `GET /api/auth/status` | `getAuthStatus` | P0 → P6 | Done | 返回真实 `isElevated`/`password`/`pinCode` 及有效 `pinExpiresAt`（见 2.2 节） | `internal/server/auth.go` (`handleAuthStatus`) |

#### 资产自定义元数据与手动维护任务（5 个新接口 + 2 个转正接口）

| Method & Path | OperationId | 阶段 | 状态 | 说明 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `PUT /api/assets/metadata` | `updateBulkAssetMetadata` | P0 Stub → P6 | Done | `requirePerm("asset.update")`；转正为真实 SQLite 批量 upsert（单值 `<=64 KiB`、单图 `<=32` 键），见 2.4 节 | `internal/server/asset_metadata.go` (`handleUpdateAssetMetadata`) |
| `DELETE /api/assets/metadata` | `deleteBulkAssetMetadata` | P0 Stub → P6 | Done | `requirePerm("asset.update")`；转正为真实软删并推 `AssetMetadataDeleteV1`，见 2.4 节 | `internal/server/asset_metadata.go` (`handleDeleteAssetMetadata`) |
| `GET /api/assets/{id}/metadata` | `getAssetMetadata` | P6 | Done | `requirePerm("asset.read")`；禁用外链，校验锁定提权，按 `key ASC` 返回 `AssetMetadataResponseDto[]` | `internal/server/asset_metadata.go` (`handleListAssetMetadata`) |
| `PUT /api/assets/{id}/metadata` | `updateAssetMetadata` | P6 | Done | `requirePerm("asset.update")`；单资产批量 upsert `items`（禁含 `/` 与 `\`），返回更新项 | `internal/server/asset_metadata.go` (`handleUpsertAssetMetadata`) |
| `GET /api/assets/{id}/metadata/{key}` | `getAssetMetadataByKey` | P6 | Done | `requirePerm("asset.read")`；返回单键对象，缺失返回 `404`，未解锁锁定资产返回 `403` | `internal/server/asset_metadata.go` (`handleGetAssetMetadataKey`) |
| `DELETE /api/assets/{id}/metadata/{key}` | `deleteAssetMetadata` | P6 | Done | `requirePerm("asset.update")`；软删单键并推进 `sync_seq`（键缺失幂等 `204`） | `internal/server/asset_metadata.go` (`handleDeleteAssetMetadataKey`) |
| `POST /api/assets/jobs` | `runAssetJobs` | P6 | Done | `requirePerm("job.create")`；单次最多 500 张，真实异步执行 `regenerate-thumbnail`/`refresh-metadata`；`refresh-faces`/`transcode-video` 静默返回 `204` | `internal/server/asset_jobs.go` (`handleAssetJobs`) |

Sync v2 扩展：新增 `AssetMetadataV1`（输出 `AssetMetadataV1`/`AssetMetadataDeleteV1`），`AssetsV2` 照常同步 `visibility: "locked"`，`SyncAuthUserV2.pinCode`/`SyncAuthUserV1.pinCode` 在已设 PIN 时仅输出占位 `"configured"`（不暴露哈希）；资产转 `Tombstone` 时同事务软删对应 `asset_metadata`。

#### 会话远程重同步、API Key 轮换、引导状态与配置默认值（7 个新接口）

| Method & Path | OperationId | 阶段 | 状态 | 说明 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `PATCH /api/sessions/{id}` | `updateSession` | P6 | Done | `requireSession`；更新 `isPendingSyncReset`，下次 `Sync Stream` 自动清游标发 `SyncResetV1` 并复位 | `internal/server/security.go` (`handleUpdateSession`) |
| `POST /api/api-keys/{id}/rotate` | `rotateApiKey` | P6 | Done | `requireSession`；原位替换 SHA-256 哈希（保留 `id`/`name`/`permissions`），旧密钥立即失效，返回 `201` 与新 `secret` | `internal/server/security.go` (`handleRotateAPIKey`) |
| `GET /api/users/me/onboarding` | `getUserOnboarding` | P6 | Done | `requirePerm("userOnboarding.read")`；返回真实 `users.is_onboarded` | `internal/server/profile.go` (`handleGetMyOnboarding`) |
| `PUT /api/users/me/onboarding` | `setUserOnboarding` | P6 | Done | `requirePerm("userOnboarding.update")`；持久化 `isOnboarded` 并联动登录与 `GET /api/server/config` | `internal/server/profile.go` (`handleUpdateMyOnboarding`) |
| `DELETE /api/users/me/onboarding` | `deleteUserOnboarding` | P6 | Done | `requirePerm("userOnboarding.delete")`；重置 `is_onboarded = 0`，返回 `204` | `internal/server/profile.go` (`handleDeleteMyOnboarding`) |
| `GET /api/public/config/defaults` | `getPublicConfigDefaults` | P6 | Done | 公开免鉴权，返回静态 `PublicConfigDto` 默认值（不混入运行态配置） | `internal/server/handlers.go` (`handlePublicConfigDefaults`) |
| `GET /api/config/defaults` | `getUserConfigDefaults` | P6 | Done | `requirePerm("userConfig.read")`，返回静态 `UserConfigDto` 默认值（`trash.days: 30`、关闭地图/ML/OCR） | `internal/server/handlers.go` (`handleUserConfigDefaults`) |

#### 相册批量加入、发现、全服统计与日历热力图（7 个新接口）

| Method & Path | OperationId | 阶段 | 状态 | 说明 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `PUT /api/albums/assets` | `addAssetsToAlbums` | P6 | Done | `requirePerm("albumAsset.create")`；单事务幂等写入全部 `(albumId, assetId)`，空数组 `400`，缺失返回 `not_found`，含锁定资产返回 `no_permission` | `internal/server/albums.go` (`handleAddAssetsToAlbums`) + `internal/db/albums.go` |
| `GET /api/albums/statistics` | `getAlbumStatistics` | P6 | Done | `requirePerm("album.statistics")`；返回 `{ owned, shared: 0, notShared: owned }` | `internal/server/albums.go` (`handleGetAlbumStatistics`) + `internal/db/albums.go` |
| `GET /api/albums/{id}/map-markers` | `getAlbumMapMarkers` | P6 | Done | `requirePermOrSharedLink("album.read", false)`；支持登录态与绑定该相册的匿名外链 `?key=`/`?slug=`，排除已删/隐藏/锁定资产 | `internal/server/albums.go` (`handleGetAlbumMapMarkers`) + `internal/db/map.go` |
| `POST /api/search/random` | `searchRandom` | P6 | Done | `requirePerm("asset.read")`；复用搜索筛选与锁定隔离，`size` 默认 `250` 范围 `1–1000`，批量装配 EXIF/Stack/Tags/`hasMetadata` | `internal/server/search.go` (`handleSearchRandom`) + `internal/db/search.go` |
| `POST /api/search/statistics` | `searchAssetStatistics` | P6 | Done | `requirePerm("asset.statistics")`；复用搜索筛选按展开全量口径计数（不折叠堆叠），返回 `{"total": N}` | `internal/server/search.go` (`handleSearchStatistics`) + `internal/db/search.go` |
| `GET /api/server/statistics` | `getServerStatistics` | P6 | Done | `requirePerm("server.statistics")`；单次聚合排除墓碑/回收站/隐藏/锁定资产，输出 `photos`/`videos`/`usage*` 与单用户 `usageByUser` | `internal/server/handlers.go` (`handleGetServerStatistics`) + `internal/db/stats.go` |
| `GET /api/users/me/calendar-heatmap` | `getMyCalendarHeatmap` | P6 | Done | `requirePerm("user.read")`；`type ∈ {Upload, Taken}` 默认 `Upload`，单边日期默认 `to = 今日 UTC` / `from = to - 364 天`，跨度 `<=5` 年 | `internal/server/handlers.go` (`handleGetMyCalendarHeatmap`) + `internal/db/stats.go` |

### 4.6 P7 已实现接口清单（15 个新接口 + 1 个转正接口，轻量增强收口）

依据 [ADR-0007](adr/0007-lightweight-single-user-p7-extensions.md)，P7 新增四块低内存纯 Go 单用户能力（总覆盖升至 `153 / 303`）：

#### 离线地理反查与地点浏览（3 个新接口 + `reverse-geocode` 转正 + 搜索联动）

| Method & Path | OperationId | 阶段 | 状态 | 说明 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `GET /api/map/reverse-geocode` | `reverseGeocode` | P5 Stub → P7 | Done | `requirePerm("map.search")`；转正为离线 `Place Index` 查询，见 4.4 节 | `internal/server/map.go` (`handleReverseGeocode`) + `internal/geo/geo.go` |
| `GET /api/search/cities` | `getAssetsByCity` | P7 | Done | `requirePerm("asset.read")`；按城市取最新活跃封面资产（排除墓碑/回收站/隐藏/未提权锁定），返回 `AssetResponseDto[]` | `internal/server/search.go` (`handleSearchCities`) + `internal/db/geo.go` |
| `GET /api/search/places` | `searchPlaces` | P7 | Done | `requirePerm("asset.read")`；必填 `name`，查询内置 GeoNames 索引返回最多 20 条 `PlacesResponseDto[]`（空省市字段省略） | `internal/server/search.go` (`handleSearchPlaces`) + `internal/geo/geo.go` |
| `GET /api/search/explore` | `getExploreData` | P7 | Done | `requirePerm("asset.read")`；返回资产最多的前 12 个城市探索分组（`exifInfo.city`），无带地名资产返回 `[]` | `internal/server/search.go` (`handleSearchExplore`) + `internal/db/geo.go` |

联动：`GET /api/search/suggestions` 转正 `country`/`state`/`city` 级联建议；`POST /api/search/metadata` 支持顶层与 `filter` 地理筛选；`ExifResponseDto`/`MapMarkerResponseDto`/`TimeBucketAssetResponseDto`/`SyncAssetExifV1` 输出真实 `city`/`state`/`country`；新增管理路由 `POST /api/admin/geocode/backfill` 后台回填历史 GPS 坐标。

#### 大文件空间排查（1 个新接口）

| Method & Path | OperationId | 阶段 | 状态 | 说明 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `POST /api/search/large-assets` | `searchLargeAssets` | P7 | Done | `requirePerm("asset.read")`；按 `minFileSize`/`size`/类型/地理/相册/标签/可见性等查询参数筛选并展开堆叠，按文件体积倒序返回 `AssetResponseDto[]` | `internal/server/search.go` (`handleSearchLargeAssets`) + `internal/db/search.go` |

#### 非破坏图片编辑（3 个新接口 + Sync v2 `AssetEditsV1` + 媒体 `?edited` 参数）

| Method & Path | OperationId | 阶段 | 状态 | 说明 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `GET /api/assets/{id}/edits` | `getAssetEdits` | P7 | Done | `requirePerm("asset.edit.get")`；按 `sequence ASC` 返回活跃编辑列表（未编辑返回 `edits: []`），锁定资产需提权 | `internal/server/asset_edits.go` (`handleGetAssetEdits`) + `internal/db/asset_edits.go` |
| `PUT /api/assets/{id}/edits` | `editAsset` | P7 | Done | `requirePerm("asset.edit.create")`；校验 `crop`/`rotate`/`mirror` 顺序与尺寸边界（视频返回 `400`，禁外链写入），纯 Go/`ffmpeg` 生成独立编辑态缩略图与预览图，永不修改原图 | `internal/server/asset_edits.go` (`handlePutAssetEdits`) + `internal/library/edits.go` + `internal/media/edits.go` |
| `DELETE /api/assets/{id}/edits` | `removeAssetEdits` | P7 | Done | `requirePerm("asset.edit.delete")`；单事务软删编辑记录并推进 `sync_seq`（发 `AssetEditDeleteV1`），清理编辑态缓存，返回 `204` | `internal/server/asset_edits.go` (`handleDeleteAssetEdits`) + `internal/library/edits.go` |

联动：`GET /api/assets/{id}/thumbnail` 与 `GET /api/assets/{id}/original` 遵循 `isEditedOnly`（普通态缺省 `false`，匿名外链强制 `true`）；`AssetResponseDto.isEdited`、`SyncAssetV2.isEdited` 与 `TimeBucketAssetResponseDto.ratio` 反映编辑态；Sync v2 新增 `AssetEditsV1`（`AssetEditV1`/`AssetEditDeleteV1`）。

#### Passkeys 无密码登录（8 个新接口）

| Method & Path | OperationId | 阶段 | 状态 | 说明 | 代码位置 |
| --- | --- | --- | --- | --- | --- |
| `GET /api/passkeys` | `searchPasskeys` | P7 | Done | `requireSession`（拒绝 `x-api-key`）；支持可选 `?id=<uuid>` 筛选，返回 `PasskeyResponseDto[]`（空 `name`/`usedAt` 输出 `null`） | `internal/server/passkeys.go` (`handleListPasskeys`) + `internal/db/passkeys.go` |
| `GET /api/passkeys/{id}` | `getPasskey` | P7 | Done | `requireSession`；校验本人归属与 UUID 格式，返回 `PasskeyResponseDto` | `internal/server/passkeys.go` (`handleGetPasskey`) + `internal/db/passkeys.go` |
| `PATCH /api/passkeys/{id}` | `updatePasskey` | P7 | Done | `requireSession`；`name` 必填，允许 `null` 清空或非空串（拒绝 `""` 返回 `400`），返回 `200` `PasskeyResponseDto` | `internal/server/passkeys.go` (`handleUpdatePasskey`) + `internal/db/passkeys.go` |
| `DELETE /api/passkeys/{id}` | `deletePasskey` | P7 | Done | `requireSession`；校验本人归属并删除凭证，返回 `204` | `internal/server/passkeys.go` (`handleDeletePasskey`) + `internal/db/passkeys.go` |
| `POST /api/passkeys/registration/start` | `startRegistration` | P7 | Done | `requireSession`；`passkey.enabled=false` 返回 `400`；校验多域 Origin/RPID 白名单，输出扁平 `@simplewebauthn/server` 注册选项 | `internal/server/passkeys.go` (`handlePasskeyRegistrationStart`) |
| `POST /api/passkeys/registration/finish` | `finishRegistration` | P7 | Done | `requireSession`；按 `clientDataJSON.challenge` 一次即焚校验并由 `go-webauthn` 验签入库（按 `rp_id` 隔离），返回 `201` `PasskeyResponseDto` | `internal/server/passkeys.go` (`handlePasskeyRegistrationFinish`) |
| `POST /api/passkeys/authentication/start` | `startAuthentication` | P7 | Done | 公开接口；`passkey.enabled=false` 返回 `400`；校验多域 Origin/RPID 白名单，输出扁平登录选项（含当前 `rp_id` 已注册凭证） | `internal/server/passkeys.go` (`handlePasskeyAuthenticationStart`) |
| `POST /api/passkeys/authentication/finish` | `finishAuthentication` | P7 | Done | 公开接口（独立 `passkeyLimiter` 限流）；验签并检查克隆计数异常，更新 `used_at`/`sign_count`，签发普通 Session 与 Cookie（`isElevated: false`），返回 `201` `LoginResponseDto` | `internal/server/passkeys.go` (`handlePasskeyAuthenticationFinish`) |

---

## 五、上游全量 43 个分组处置总览（303 个接口全覆盖：153 已实现 / 150 Skip）

依据 [ADR-0006](adr/0006-single-user-api-boundary-and-locked-folder-isolation.md) 与 [ADR-0007](adr/0007-lightweight-single-user-p7-extensions.md)，LumaJar 单用户轻量协议已于 P7 全量收口：上游 `303` 个 OpenAPI 接口中，共实现 **`153` 个**（含安全 `Stub`：`GET /api/server/version-check`、`GET /api/server/license`、`GET /api/users/me/license`、`PUT /api/uploads/{id}/sidecar`、`GET /api/partners`、`GET /api/notifications`，以及 `POST /api/assets/jobs` 对不支持枚举的静默 `204`），另加 `6` 个自定义路由（`/api/admin/*` 与 `/api/socket.io*`）与 `GET /.well-known/immich`；其余 **`150` 个**接口按单用户、零 AI、零转码边界明确永久标定为 `Skip`。

| 上游分组 | 已实现/总数 | 剩余 | 最终处置 | 说明 |
| --- | --- | --- | --- | --- |
| `Activities` | 0/4 | 4 | **Skip** | 共享相册评论与点赞（单用户无协作） |
| `Albums` | 10/14 | 4 | **P2–P6 Done / Skip** | 已实现 CRUD、成员、`PUT /api/albums/assets`、`statistics`、`map-markers`；跳过共享相册成员邀请与移除（4） |
| `API keys` | 7/7 | 0 | **P3–P6 Done** | 全量 7 接口（含 `POST /api/api-keys/{id}/rotate`） |
| `Asset files` | 0/4 | 4 | **Skip** | 附属文件与衍生文件管理 |
| `Assets` | 20/26 | 6 | **P0–P7 Done / Skip** | 已实现上传/去重/详情/媒体（含 `?edited`）/删除/批量更新/统计/自定义元数据 6 接口/非破坏编辑 3 接口/`jobs`；跳过 HLS/OCR/copy 等（6） |
| `Authentication` | 11/19 | 8 | **P0–P6 Done / Skip** | 已实现密码登录/登出/Token 校验/改密/状态/首启注册/PIN 与锁 5 接口；跳过 OAuth 与 auth code（8） |
| `Authentication (admin)` | 0/1 | 1 | **Skip** | 管理员认证杂项 |
| `Cluster groups` | 0/8 | 8 | **Skip** | AI 聚类分组 |
| `Config (admin)` | 0/6 | 6 | **Skip** | LumaJar 用自带 Web/配置文件管理 |
| `Config (public)` | 2/2 | 0 | **P0–P6 Done** | `public/config` 与 `public/config/defaults` |
| `Config (user)` | 2/2 | 0 | **P0–P6 Done** | `config` 与 `config/defaults` |
| `Database Backups (admin)` | 0/5 | 5 | **Skip** | 复用 NAS 现有 23:00 备份脚本 |
| `Download` | 2/2 | 0 | **P2 Done** | 流式 ZIP 打包下载全量 2 接口 |
| `Duplicates` | 0/4 | 4 | **Skip** | 视觉相似去重依赖 ML 向量 |
| `Faces` | 0/4 | 4 | **Skip** | 人脸框检测依赖 ML |
| `Jobs` | 0/3 | 3 | **Skip** | 后台队列由本机协程轻量化替代 |
| `Libraries` | 0/8 | 8 | **Skip** | 本地目录扫描由 LumaJar 自身配置管理 |
| `Maintenance (admin)` | 0/9 | 9 | **Skip** | 官方 Postgres 维护模式 |
| `Map` | 2/2 | 0 | **P5–P7 Done** | `GET /api/map/markers` 与离线 `reverse-geocode`（`config.map.enabled` 默认 `false`，`reverse_geocoding.enabled` 默认 `true`） |
| `Memories` | 8/8 | 0 | **P4 Done（`on_this_day`）** | 回忆 8 接口全实现 + Sync v2 同步 |
| `Notifications` | 1/7 | 6 | **P0 Stub / Skip** | 仅 `GET /api/notifications` 返回 `[]` 兜底；其余读写（6）永久 Skip |
| `Notifications (admin)` | 0/5 | 5 | **Skip** | 管理员通知广播 |
| `Partners` | 1/4 | 3 | **P0 Stub / Skip** | 仅 `GET /api/partners` 返回 `[]` 兜底；伴侣共享写接口（3）永久 Skip |
| `Passkeys` | 8/8 | 0 | **P7 Done（默认关闭）** | 全量 8 接口（`go-webauthn` 纯 Go 验签、多公网域 RPID 隔离、`requireSession` 管理、`config.passkey.enabled` 默认 `false`） |
| `People` | 0/15 | 15 | **Skip** | 人脸人物聚类依赖 ML |
| `Plugins` | 0/4 | 4 | **Skip** | Immich 插件系统 |
| `Queues` | 0/5 | 5 | **Skip** | BullMQ/Redis 队列 |
| `Search` | 8/10 | 2 | **P2–P7 Done / Skip** | 已实现 `metadata`/`suggestions`（含地理）/`random`/`statistics`/`cities`/`places`/`explore`/`large-assets`；跳过语义与智能搜索（2） |
| `Server` | 10/14 | 4 | **P0–P6 Done / Stub / Skip** | 握手/版本/存储/配置/特性/`statistics` Done，`version-check`/`license` Stub；跳过主题/APK 等（4） |
| `Sessions` | 5/6 | 1 | **P3–P6 Done / Skip** | 已实现列表/删除/`PATCH`/`lock`；跳过 `POST /api/sessions`（1） |
| `Shared links` | 9/9 | 0 | **P4 Done（只读外链）** | 9 接口全实现，禁用匿名上传 |
| `Stacks` | 7/7 | 0 | **P5 Done** | 连拍堆叠 7 接口 + Sync v2 `StacksV1` |
| `Sync` | 4/4 | 0 | **P0–P7 Done** | Sync v2 流式同步与 ack（含 `AssetMetadataV1`、`AssetEditsV1` 与 `isPendingSyncReset`） |
| `System config` | 0/4 | 4 | **Skip** | 复用本地配置文件 |
| `System metadata` | 0/4 | 4 | **Skip** | 内部元数据管理 |
| `Tags` | 11/11 | 0 | **P5 Done** | 手动层级标签 11 接口全实现 |
| `Timeline` | 2/2 | 0 | **P1–P6 Done** | 时间桶查询（含 `tagId`、堆叠折叠与锁定隔离） |
| `Trash` | 3/3 | 0 | **P2–P6 Done** | 回收站 3 接口（含未提权锁定资产隔离） |
| `Upload` | 6/6 | 0 | **P4 Done** | v4 断点续传全量 6 接口（`sidecar` 返回 `204` Stub） |
| `Users` | 12/16 | 4 | **P0–P6 Done / Stub / Skip** | 已实现 `me` 读写/偏好/头像/`onboarding` 3 接口/`calendar-heatmap`/`license` Stub；跳过多用户列表与查他号（4） |
| `Users (admin)` | 0/11 | 11 | **Skip** | 单用户不需要重型用户管理后台 |
| `Views` | 2/2 | 0 | **P4 Done** | `/api/view/folder/unique-paths` 与 `/api/view/folder` |
| `Workflows` | 0/8 | 8 | **Skip** | 自动化工作流 |

---

## 六、SQLite 核心表结构草案（P0/P1）

为保证 Sync v2 增量下发高效且简单，核心只建 6 张表（启用 `WAL` 与单调递增 `seq` 游标）：

1. `users`：`id`（UUID）、`email`、`name`、`password_hash`、`is_admin`、`pin_code_hash`、`is_onboarded`、`avatar_color`、`profile_image_path`、`profile_changed_at`、`preferences_json`、`created_at`、`updated_at`
2. `sessions`：`id`、`user_id`、`token_hash`、`pin_expires_at`、`is_pending_sync_reset`、`device_name`、`device_type`、`device_os`、`app_version`、`created_at`、`last_used_at`
3. `assets`：`id`（UUID）、`owner_id`、`type`（`IMAGE`/`VIDEO`）、`original_path`（相对存储根路径）、`original_file_name`、`checksum`（归一化 20 字节 SHA-1，建唯一索引做去重）、`thumb_path`、`preview_path`、`thumbhash`、`live_photo_video_id`、`stack_id`、`file_created_at`、`file_modified_at`、`local_date_time`、`width`、`height`、`duration`、`is_favorite`、`visibility`、`deleted_at`、`sync_seq`（递增序号，驱动增量流）
4. `asset_exif`：`asset_id`（主键）、`file_size_in_byte`、`make`、`model`、`lens_model`、`date_time_original`、`time_zone`、`latitude`、`longitude`、`orientation`、`fps`、`iso`、`f_number`、`exposure_time`、`focal_length`、`description`、`city`、`state`、`country`
5. `sync_acks`：`session_id`、`entity_type`、`ack_seq`、`updated_at`（主键 `(session_id, entity_type)`，随 session 级联删除）
6. `api_keys`：`id`（UUID）、`user_id`、`name`、`key_hash`（SHA-256 唯一索引）、`permissions_json`、`created_at`、`updated_at`
7. `upload_sessions`（P4 断点续传）：`id`、`user_id`、`temp_path`、`checksum`、`total_size`、`received_size`、`asset_meta_json`、`completed_asset_id`、`expires_at`、`created_at`、`updated_at`
8. `shared_links` / `shared_link_assets`（P4 只读外链）：`key`/`slug`、`password_hash`、`expires_at`、`allow_download`、`show_metadata` 及单图外链关联表
9. `memories` / `memory_assets`（P4 往年今日回忆）：`owner_id`、`type`、`memory_at`、`data_json`、`is_saved`、`seen_at`、`show_at`、`hide_at`、`deleted_at`、`sync_seq` 及关联资产表
10. `stacks`（P5 连拍堆叠）：`id`、`owner_id`、`primary_asset_id`、`deleted_at`、`sync_seq`、`created_at`、`updated_at`
11. `tags` / `tag_assets`（P5 手动层级标签）：`user_id`、`name`、`value`（忽略大小写唯一）、`parent_id`、`color` 及资产多对多关联表
12. `asset_metadata`（P6 自定义元数据）：`asset_id`、`key`、`value_json`、`updated_at`、`deleted_at`、`sync_seq`（主键 `(asset_id, key)`）
13. `asset_edits`（P7 非破坏图片编辑）：`id`（UUID）、`asset_id`、`action`（`crop`/`rotate`/`mirror`）、`parameters_json`、`sequence`、`created_at`、`deleted_at`、`sync_seq`
14. `passkeys`（P7 无密码通行密钥）：`id`（UUID）、`user_id`、`name`、`rp_id`、`credential_id`（唯一）、`public_key`、`attestation_type`、`aaguid`、`sign_count`、`transports_json`、`backup_eligible`、`backup_state`、`created_at`、`updated_at`、`used_at`

---

## 七、版本补丁记录

| 日期 | 对齐 Immich 版本 | 变更摘要 |
| --- | --- | --- |
| 2026-12-22 | `v4.0.1` | 初始化基线，梳理 303 个上游接口、P0 31 个最小闭环接口与 SQLite 草案（核查修正 Sync v2 session 绑定与 `ServerVersionResponseDto` 5 字段） |
| 2026-12-22 | `v4.0.1` | 完成 P0 全部 31 个接口实现与自动化验证（T1–T3）、Windows NSSM 常驻 + 便携 `ffmpeg.exe` + 自动化 CI/CD（T4）、双栈公网反代接入（T5）与暴露面基线对齐（T6） |
| 2026-12-22 | `v4.0.1` | 补齐公开发现路由 `GET /.well-known/immich` 返回 `{"api":{"endpoint":"/api"}}`（不注册 `/api/.well-known/immich`），修复客户端未填 `/api` 后缀时 404 问题 |
| 2026-12-22 | `v4.0.1` | 持久化 `immich_access_token` Cookie（400 天）并兜底兼容 `x-immich-user-token`；新增 `PUT/DELETE /api/assets/metadata` 安全 Stub；HEIC 缩略图改为两步法以避开 ffmpeg 9.1 `-vf` 冲突 |
| 2026-12-22 | `v4.0.1` | P1 T1：新增 `idx_assets_owner_timeline` 复合索引；实现 `/api/timeline/buckets`、`/api/timeline/bucket`（14 必填列）、`/api/assets/statistics`、`PATCH /api/assets`、`PATCH /api/assets/{id}`（推进 `sync_seq`）及鉴权 Stub `/api/server/version-check`、`/api/server/license`、`/api/users/me/license` |
| 2026-12-23 | `v4.0.1` | P2 T1–T5：落地纯 Go 双层 E2E 底座（OpenAPI 契约校验 + iOS 仿真 + 隔离无头静音 Chrome）；完成回收站生命周期与自动清理（`/api/trash/*`、`trash_days`）；完成相册 CRUD、统一 `sync_sequence` 与 Sync v2 相册增量流（`/api/albums*`、`AlbumsV3`/`AlbumUsersV1`/`AlbumToAssetsV1`）；完成流式 `Store` ZIP 打包下载（`/api/download/*`）；完成基础元数据搜索与 EXIF 建议（`/api/search/metadata`、`/api/search/suggestions`、`features.search=true`）及内嵌 Web `/trash`、`/albums`、`/albums/:id`、`/search` 页面 |
| 2026-12-23 | `v4.0.1` | P2 线上热修（`ef34ff2`）：Sync v2 补齐 `AlbumsV2`（`AlbumV2`/`AlbumDeleteV1`）修复 iOS `remote_album_user_entity` 外键报错；内嵌 Web 全路由（`/albums`、`/albums/:id`、`/search`、`/admin`）补齐切 Tab 缓存与滚动位置保持 |
| 2026-12-23 | `v4.0.1` | P3 T1–T4：完成 Live Photo 伴生 `hidden` 视频全生命周期联动、纯 Go `mvhd` 时长探测与扫描自动配对、Web 实况角标与灯箱动态播放（T1）；完成 `/archive` 归档视图、`asset_exif.description` 迁移、`PATCH /api/assets*` 拍摄时间与描述仅库内编辑、描述搜索与领域事件刷新（T2）；完成 Web 批量拖拽上传、HTTPS/HTTP 双路径 SHA-1 预查重与同批实况配对（T3）；完成 `sessions` 设备信息扩展与 `/api/sessions*`、独立 `api_keys` 表与 `/api/api-keys*`、`x-api-key` 权限隔离中间件（`requireSession` 拒绝 API Key）、`POST /api/auth/change-password` 及 Web `/admin` 账户安全管理区块（T4） |
| 2026-12-24 | `v4.0.1` | P4 T1–T5：完成 Socket.IO v4 WebSocket 实时推送与事件接缝（T1）；完成 v4 断点续传 `/api/uploads*` 全量 6 接口与统一后台维护循环过期分片清理（T2）；完成只读外部图库静态配置、原位扫描防误删保护、`/api/view/folder*` 与 Web `/folders`（T3）；完成只读外链分享 `/api/shared-links*`、`external_domain` 配置与 Web 公开分享页/管理页/纯本地二维码（T4）；完成 `on_this_day` 回忆物化引擎、`/api/memories*` 8 接口、Sync v2 `MemoriesV1/V2` + `MemoryToAssetsV1/V2` 同步、`memories.enabled` 偏好开关、Web `/photos` 顶部回忆卡片条与矩阵收口（T5） |
| 2026-12-24 | `v4.0.1` | P5 T1–T5：完成连拍堆叠 Stacks 7 接口、单张删除自动晋升/解散、时间轴折叠、Sync v2 `StacksV1` 与 Web 交互（T1）；完成手动层级标签 Tags 11 接口、斜杠层级级联改名/删除、搜索与时间轴筛选及 Web `/tags` 视图（T2）；完成个人资料、头像存储与强类型 13 块偏好持久化并联动 `SyncAuthUserV2`/`SyncUserV1`（T3）；完成默认关闭按需开启的纯 GPS 足迹地图 `config.map`、`/api/map/markers`、`/api/map/reverse-geocode` 与零 CDN Web `/map` 视图（T4）；完成开源原生单文件就绪：`GET /api/server/config` 真实查库 `isInitialized`/`isOnboarded`、空库 `POST /api/auth/admin-sign-up` 与 Web `/auth/setup` 首启向导（建完即永久锁死）、`storage_unix.go` 跨 Linux/macOS 编译、MIT `LICENSE`、`config.example.json` 脱敏、开源版 `README.md` 与矩阵收口（T5） |
| 2026-12-25 | `v4.0.1` | P6 T1–T5（全量协议收口）：完成锁定文件夹与 PIN 提权 6 接口 + `GET /api/auth/status` 转正、自动解绑公开容器与全链路隔离及 Web `/locked`（T1/T2）；完成 `asset_metadata` 落库、6 个元数据接口（含批量转正）、`hasMetadata` 真实化、Sync v2 `AssetMetadataV1` 与 `POST /api/assets/jobs`（T3）；完成 `PATCH /api/sessions/{id}` 远程重同步、`POST /api/api-keys/{id}/rotate` 原位轮换、`/api/users/me/onboarding` 3 接口、`/config/defaults` 2 接口（T4）；完成 `PUT /api/albums/assets`、`GET /api/albums/statistics`、`GET /api/albums/{id}/map-markers`、`POST /api/search/random`、`POST /api/search/statistics`、`GET /api/server/statistics`、`GET /api/users/me/calendar-heatmap`、Web 3 处增强（`/admin` 统计与 SVG 热力图、`/albums/:id` 相册足迹、多选加多相册），按 ADR-0006 收口全部 303 个上游接口（138 已实现 / 165 Skip）并修正 API Key 权限口径说明（T5） |
| 2026-12-25 | `v4.0.1` | P7 T1–T4（轻量单用户增强收口）：完成内置离线 GeoNames `Place Index`、历史 GPS 回填与地点浏览全链路（`/api/map/reverse-geocode` 转正、`/api/search/cities|places|explore`、地理搜索与建议、Web `/places` + `/admin` 回填，T1）；完成 `POST /api/search/large-assets` 与 Web `/admin` 大文件排查面板（T2）；完成非破坏图片编辑 `GET/PUT/DELETE /api/assets/{id}/edits`、独立编辑态缓存、`?edited` 媒体输出、Sync v2 `AssetEditsV1` 与 Web 编辑态展示/一键还原（T3）；完成纯 Go `go-webauthn` Passkeys 全部 8 个 `/api/passkeys/*` 接口、多公网域 RPID 隔离、Web 登录页与 `/admin` 通行密钥管理、Chrome CDP 虚拟认证器 E2E 及矩阵收口（153 已实现 / 150 Skip，引用 ADR-0007）（T4） |
