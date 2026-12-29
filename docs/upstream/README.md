# 上游 OpenAPI 基线说明

- **来源仓库**：`immich-app/immich`
- **当前锁定版本**：`v4.0.1`（发布时间 `2026-12-21T18:21:58Z`）
- **基线文件**：`immich-openapi-specs.json`（总计 303 个接口，43 个业务分组，含 `OPTIONS /uploads`，统一前缀 `/api`）

## 使用与合规约束

1. 本目录文件仅作为本地开发期对照的**只读协议契约参考**，用于核对接口路径、请求参数、响应字段与版本号变化。
2. 禁止直接从上游仓库复制业务实现代码或前端资源；所有服务端结构体与处理逻辑均独立编写。
3. 如后续公开开源 LumaJar 仓库，建议在 `.gitignore` 中忽略 `docs/upstream/immich-openapi-specs.json`（仅保留本说明文件与下载脚本/命令），保持仓库净室边界清晰。

## 刷新基线命令

```powershell
$tag = "v4.0.1"
curl.exe -sSL -o docs/upstream/immich-openapi-specs.json "https://raw.githubusercontent.com/immich-app/immich/$tag/open-api/immich-openapi-specs.json"
```
