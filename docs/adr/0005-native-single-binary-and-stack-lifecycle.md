---
status: accepted
---

# Native Single-Binary Distribution, Opt-In Map Tiles, and Non-Cascading Stack Deletion

To preserve LumaJar's core identity as a zero-container native binary alternative to Immich's multi-service Docker stack while staying safe for offline/LAN-only open-source deployments and predictable for photo organization, we lock three boundaries:

1. **Native single binary only (no Docker)**: LumaJar targets standalone native executables (primarily Windows `lumajar.exe`, plus Linux/macOS native builds via `storage_unix.go` with zero CGO) and explicitly rejects maintaining a Docker image. Users who want containers already have official Immich.
2. **Opt-in external map tiles with dual-client URL separation**: Map visualization defaults to `map.enabled = false` so offline or LAN-only deployments never emit unexpected external tile requests or render broken maps. When enabled, `config.json` exposes `light_style` and `dark_style` (MapLibre Style JSON URLs consumed natively by the Immich iOS app) alongside an optional `tile_url` (standard XYZ raster tile template consumed by a lightweight embedded JS map in the Web UI without bundling multi-megabyte WebGL MapLibre assets). Reverse geocoding remains out of scope (`[]` stub).
3. **Manual Stacks with non-cascading single-asset deletion**: Stacks are created manually from two or more `Active Assets` and collapse behind a single `primaryAssetId` in the timeline. Soft-deleting or purging a single member never deletes sibling photos in the Stack: if the primary cover is removed, the earliest remaining Active Asset is automatically promoted; if fewer than two active members remain, the Stack automatically dissolves and emits `StackDeleteV1`.

## Considered Options

- **Ship an official Dockerfile alongside native binaries**: familiar to Linux homelab users, but invites container-first assumptions, blurs LumaJar's differentiation from upstream Immich, and adds image maintenance overhead.
- **Bundle MapLibre GL JS into the embedded Web UI**: shares a single style URL with iOS, but adds several megabytes of JS/WASM/CSS assets to the single binary and requires a Node build step.
- **Delete all members when deleting a Stack cover**: matches naive folder deletion, but causes accidental loss of burst or RAW+JPG siblings when pruning unwanted shots.

## Consequences

- `internal/server/storage_unix.go` (`//go:build unix`, computing capacity via `Bsize` without Linux-only `Frsize`) provides cross-platform disk stats using `golang.org/x/sys/unix` so CI or contributors can compile native binaries on Linux and macOS without introducing CGO or containers.
- First-run admin creation (`POST /api/auth/admin-sign-up`) is open solely when the `users` table is empty and permanently locks (`400 Bad Request`) as soon as one user exists, enabling double-click browser onboarding without leaving a public registration surface.
- Stack deletion/dissolution rules must be enforced inside `internal/library` across soft delete, permanent purge, Trash empty, and external-file disappearance scans so `stacks` never reference a `Trashed Asset` or `Tombstone` as `primary_asset_id`.
