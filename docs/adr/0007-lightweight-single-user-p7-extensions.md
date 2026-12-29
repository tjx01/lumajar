---
status: accepted
---

# Admit Lightweight Single-User P7 Extensions (Offline Place Index, Non-Destructive Edits, Passkeys)

We amend the scope boundary in [ADR-0006](0006-single-user-api-boundary-and-locked-folder-isolation.md) to admit four low-memory, pure-Go single-user capabilities as P7 (15 new Immich `v4.0.1` endpoints plus reverse-geocoding promotion), while keeping multi-user/family sharing, AI/ML inference, HLS transcoding, and official Postgres/BullMQ/ops endpoints permanently out of scope.

1. **Embedded offline `Place Index` (reverse geocoding and place discovery)**: Embed a compressed static GeoNames dataset (`cities5000`, `admin1Codes`, `countryInfo`, standard GeoNames names, ~3–4 MB) directly inside `lumajar.exe` with lazy in-memory loading and zero external network calls. Populates `asset_exif` (`city`, `state`, `country`) on ingest and via manual/background backfill, turning on `GET /api/map/reverse-geocode`, `GET /api/search/cities`, `GET /api/search/places`, `GET /api/search/explore` (city group), geo `GET /api/search/suggestions`, and geo filters on `POST /api/search/metadata`.
2. **Large-asset discovery**: Implement `POST /api/search/large-assets` using SQL size ordering with full Locked Folder and Tombstone isolation.
3. **Non-destructive `Asset Edit`**: Implement `GET/PUT/DELETE /api/assets/{id}/edits`, `Sync v2` `AssetEditsV1`, and `?edited=true|false` rendering for static `IMAGE` assets (including `External Assets`) using isolated derived thumbnail/preview caches and on-demand edited full-size export so original files are never modified. Web UI renders edited results and offers one-click revert without building a browser canvas editor.
4. **Opt-in `Passkey` sign-in**: Implement all 8 `/api/passkeys/*` endpoints using pure-Go WebAuthn (no CGO), disabled by default in repository defaults for LAN HTTP compatibility and enabled via HTTPS domain configuration (`domain` + `additional_domains`, turned on in NAS production config for testing). All 6 passkey management endpoints (listing, reading, registration, update, and deletion) require `requireSession` (rejecting `x-api-key`), and passkey sign-in issues a standard session that does not bypass Locked Folder PIN elevation.

## Considered Options

- **Keep P6 as the final API ceiling**: Lowest maintenance, but leaves high-utility, zero-memory single-user iOS features (city search, large-file cleanup, photo crop/rotate sync, and passkey sign-in) unused despite fitting LumaJar's single-binary Go + SQLite design.
- **Load GeoNames data from external user-managed files or bundle full multilingual alternate names**: External files break zero-setup single-binary portability; full multilingual GeoNames dumps inflate the binary by tens of megabytes.
- **Enable Passkeys unconditionally or bypass Locked Folder elevation on Passkey login**: Unconditional enablement breaks LAN HTTP setups; auto-elevating weakens Locked Folder separation on shared/unlocked devices.

## Consequences

- `lumajar.exe` grows by ~3–4 MB for the compressed embedded `Place Index`, with memory allocated lazily only when reverse geocoding is enabled and used.
- `go.mod` adds a pure-Go WebAuthn verification dependency while staying CGO-free for cross-platform single-binary builds.
- Derived media storage maintains separate edited cache artifacts alongside unedited thumbnails so `?edited=false` and edit removal remain instant and lossless.
- Repository default configs keep `passkey.enabled = false` for out-of-the-box LAN/OSS compatibility, while production deployments behind HTTPS reverse proxies can opt in to all P7 capabilities (`map`, `reverse_geocoding`, `passkey`).
