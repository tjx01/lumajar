# LumaJar

English | [简体中文](README.zh-CN.md)

A lightweight, single-binary private photo backup and browsing server compatible with the official Immich mobile app API (unofficial clean-room implementation).

LumaJar is built with Go and pure-Go SQLite (WAL mode), requiring zero CGO, zero Node.js build steps, and zero Docker containers. It runs natively on Windows, Linux, and macOS as a single executable with embedded Web UI assets.

> **No Docker by design.** LumaJar intentionally focuses on standalone native binaries for home servers and NAS boxes. If you prefer containers or need multi-user/AI features, use the official [Immich](https://immich.app/) stack.

## Features

- **Native Single Binary**: Compiles cleanly with `CGO_ENABLED=0` on Windows (`amd64`), Linux (`amd64`/`arm64`), and macOS (`arm64`). Low idle memory footprint with embedded Web UI and offline place index.
- **Immich iOS Backup & Sync**: Compatible with Immich `v4.0.1` login, `/.well-known/immich` discovery, SHA-1 deduplication, traditional and v4 resumable uploads (`/api/uploads`), Sync v2 JSONL streaming (`AssetsV2`, `AssetExifsV1`, `AssetMetadataV1`, `AssetEditsV1`, `AlbumsV2`/`AlbumsV3`, `StacksV1`, `MemoriesV1`/`V2`, `AuthUsersV2`, `UsersV1`), and Socket.IO v4 realtime events.
- **Library Organization (Zero AI)**:
  - **Albums & Favorites**: Full album CRUD, covers, sorting, pinning, multi-album batch actions, album statistics, and favorites.
  - **Stacks**: Manual burst / RAW+JPG stacking with timeline cover collapse, lightbox sibling switching, and non-cascading single-asset deletion (automatic cover promotion and `< 2` dissolution).
  - **Hierarchical Tags**: Slash-delimited manual tags (e.g. `Travel/Japan/Kyoto`) with cascading rename/delete and timeline/search filtering.
  - **Memories & Calendar Heatmap**: Pure-SQL `on_this_day` local-timezone memories and activity heatmap.
  - **Trash, Archive & Large Assets**: Configurable trash retention with automatic purge, library-only archive/date/description editing, custom asset metadata, and large-asset discovery for storage cleanup.
  - **Metadata Search & Bulk Download**: Filename, description, camera/lens EXIF, date, city/country, tag, and stack filtering, random discovery, plus streaming `Store` ZIP downloads.
- **Media, Non-Destructive Edits & External Libraries**:
  - Live Photo pairing and playback, plus optional portable `ffmpeg` for HEIC/video thumbnails and previews.
  - Non-destructive image edits (`crop`, `rotate`, `mirror`) synced via Sync v2 with isolated edited thumbnail/preview caches and one-click revert (original files are never modified).
  - Read-only external library scanning (`/api/view/folder*` and Web `/folders`) with disappearance protection.
- **Offline Place Discovery, Opt-In Map & Sharing**:
  - Embedded offline GeoNames place index (`internal/geo/places.tsv.gz`, zero external network traffic) for reverse geocoding, `/places` browsing, and city/country search filters.
  - Opt-in pure EXIF GPS footprint map (`map.enabled: false` by default for zero external network traffic in offline LAN deployments).
  - Password-protected, expiring read-only shared links (`/share/{key}`, `/s/{slug}`) with local QR generation.
- **Account, Privacy & Security**:
  - **Locked Folder**: PIN-protected private vault with session elevation, automatic isolation from albums/shares/search/memories, and dedicated Web `/locked` view.
  - **Passkeys (WebAuthn)**: Pure-Go, opt-in passwordless sign-in (`passkey.enabled: false` by default for LAN HTTP compatibility; supports primary + additional HTTPS domains with RPID isolation).
  - Profile, avatar upload/delete, and strongly typed client preferences persisted in SQLite.
  - First-run browser onboarding (`/auth/setup`, permanently locked after the first admin exists) and CLI fallback (`init-admin`).
  - Session management with remote resync trigger, scoped & rotatable API keys (`x-api-key`), password change, and proxy-aware rate limiting.

## Quick Start

### 1. Download or Build

Prebuilt single-file binaries for Windows (`amd64`), Linux (`amd64`/`arm64`), and macOS (`arm64`) are published on [GitHub Releases](https://github.com/tjx01/lumajar/releases).

Or build from source with Go 1.27+ (no C compiler or Node.js required):

```bash
# Install directly
CGO_ENABLED=0 go install github.com/tjx01/lumajar/cmd/lumajar@latest

# Or build from a local clone
# Windows
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o lumajar.exe ./cmd/lumajar

# Linux (amd64 / arm64)
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o lumajar ./cmd/lumajar
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o lumajar ./cmd/lumajar

# macOS (Apple Silicon)
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o lumajar ./cmd/lumajar
```

### 2. Configure and Run

Copy `config.example.json` to `config.json` and adjust paths as needed (or start without a config file to use defaults: `listen: ":2283"`, `data_dir: "data"`, `storage_dir: "library"`):

```bash
./lumajar -config config.json
```

### 3. Create the First Admin Account

- **Browser Setup (Recommended)**: Open `http://localhost:2283` in your browser. When the database is empty, LumaJar automatically redirects to `/auth/setup` to create the first admin account and sign you in. Once one user exists, `POST /api/auth/admin-sign-up` is permanently locked (`400 Bad Request`).
- **CLI Fallback**:
  ```bash
  ./lumajar init-admin -config config.json -email admin@example.com -password "ChangeMe123!" -name "Admin"
  ```

## Configuration Reference (`config.json`)

| Key | Default | Description |
| --- | --- | --- |
| `listen` | `":2283"` | Listen address (dual-stack on supported hosts). |
| `data_dir` | `"data"` | Directory for `lumajar.db`, thumbnails, profile images, upload temp files, and logs. |
| `storage_dir` | `"library"` | Root directory for uploaded originals stored under `YYYY/MM/`. |
| `external_libraries` | `[]` | Read-only external photo directories, e.g. `[{"name":"archive","path":"/path/to/photos"}]`. Must not overlap `storage_dir` or `data_dir`. |
| `external_domain` | `""` | Optional public base URL (e.g. `https://photos.example.com`) used when generating share links. |
| `ffmpeg_path` | `""` | Path to a portable `ffmpeg` binary for HEIC/video thumbnail and preview generation. |
| `server_version` | `"4.0.1"` | Reported Immich-compatible server version. |
| `server_prerelease` | `null` | Optional prerelease integer for `/api/server/version`. |
| `server_feature_level` | `1` | Feature level reported in `/api/server/version`. |
| `capture_unknown_api` | `true` | Logs unmatched `/api/*` requests (with secrets redacted) to `<data_dir>/logs/unknown-api.log`. |
| `trash_days` | `30` | Days before soft-deleted assets are permanently purged (`0` disables auto-purge). |
| `download_archive_max_bytes` | `4294967296` | Max total bytes per streaming ZIP download (4 GiB). |
| `trusted_proxies` | `["127.0.0.1", "::1"]` | Proxy IPs/CIDRs allowed to supply `X-Forwarded-For` and `X-Forwarded-*` headers. |
| `map.enabled` | `false` | Enables `/api/map/markers` and Web `/map`. Keep `false` on strictly offline LANs. |
| `map.light_style` / `map.dark_style` | OpenFreeMap defaults when enabled | MapLibre Style JSON URLs consumed by the official Immich mobile app. |
| `map.tile_url` | OSM XYZ default when enabled | XYZ raster tile URL template consumed by the embedded lightweight Web `/map` view. |
| `reverse_geocoding.enabled` | `true` | Enables embedded offline GeoNames reverse geocoding (`city`/`state`/`country`) on ingest and backfill. |
| `passkey.enabled` | `false` | Enables WebAuthn Passkeys (`/api/passkeys/*`). Requires HTTPS (`https://...` origins). |
| `passkey.domain` | `""` | Primary HTTPS origin for Passkey registration and login (e.g. `https://photos.example.com`). |
| `passkey.additional_domains` | `[]` | Optional extra HTTPS origins allowed for Passkey login (RPID-isolated per domain). |

## Portable `ffmpeg` (HEIC & Video Thumbnails)

Standard JPEG/PNG/WebP thumbnails work out of the box in pure Go. For HEIC/HEIF photos and video poster frames, place a portable `ffmpeg` binary anywhere on disk and point `ffmpeg_path` to it (e.g. `C:\path\to\ffmpeg.exe` on Windows or `/usr/bin/ffmpeg` on Linux/macOS).

## Connecting the Immich Mobile App

1. Point the official Immich app server URL to `http://<your-lan-ip>:2283` (or your HTTPS reverse proxy URL). LumaJar serves `GET /.well-known/immich` so appending `/api` is optional.
2. Sign in with the admin email and password created during setup.
3. Enable background backup for your albums.

## Compatibility Scope

LumaJar implements 153 core single-user backup, browsing, organization, sharing, locked folder, offline place discovery, non-destructive edit, and passkey endpoints of Immich `v4.0.1`. The following are intentionally out of scope:

- Docker images / `docker-compose.yml`
- Multi-user admin management (`Users (admin)`), partner sharing, and shared album comments/activities
- AI/ML features (facial recognition, CLIP smart search, OCR, visual duplicate detection)
- Real-time HLS video transcoding and complex color/filter editors
- Official Postgres/Redis/BullMQ maintenance and telemetry queues

See [docs/immich-api-matrix.md](docs/immich-api-matrix.md) for the full 303-endpoint matrix and changelog.

## Development & Tests

```bash
go vet ./...
go test ./...

# Run with full Immich v4.0.1 OpenAPI contract validation
# (first fetch docs/upstream/immich-openapi-specs.json; see docs/upstream/README.md)
LUMAJAR_OPENAPI_SPEC=docs/upstream/immich-openapi-specs.json go test ./...

# Run headless Chrome E2E suite (requires Chrome/Chromium installed locally)
go test -tags=e2e ./e2e/...
```

## Legal & License

- **License**: Released under the [MIT License](LICENSE).
- **Third-Party Notices**: See [THIRD_PARTY_NOTICES](THIRD_PARTY_NOTICES) for GeoNames (CC BY 4.0) attribution.
- **Trademark & Clean-Room Notice**: LumaJar is an unofficial, independent clean-room implementation targeting public REST API specifications. It is not affiliated with or endorsed by Immich or FUTO, and it does not copy, modify, or redistribute any AGPLv3 source code or frontend assets from the upstream Immich repository.

## Documentation

- [CHANGELOG.md](CHANGELOG.md) - Release notes and version history
- [docs/immich-api-matrix.md](docs/immich-api-matrix.md) - Endpoint compatibility matrix and changelog
- [docs/upstream/README.md](docs/upstream/README.md) - Upstream OpenAPI baseline and update workflow
- [GLOSSARY.md](GLOSSARY.md) - Domain glossary
