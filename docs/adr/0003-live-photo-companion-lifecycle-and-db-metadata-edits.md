---
status: accepted
---

# Live Photo Companion Lifecycle Cascade and Database-Only Metadata Edits

We manage two core media invariants strictly through SQLite and the `internal/library` lifecycle boundary rather than mutating original files or exposing hidden companion rows to users:

1. **Parent-driven Live Photo companion lifecycle**: A Live Photo consists of a visible still image (`IMAGE`) referencing a `visibility = 'hidden'` companion motion video (`VIDEO`) via `live_photo_video_id`. Soft-deleting (`force: false`) only marks the parent image trashed and leaves the `hidden` companion video with `deleted_at = NULL` (matching Immich, because the iOS Trash screen lists all `deleted_at IS NOT NULL` assets without filtering `visibility <> 'hidden'`). Restoring keeps a fallback that restores any historically soft-deleted companion before its parent. Permanently purging the parent image (`force: true`, Trash expiration, or `POST /api/trash/empty`) cascades to its `hidden` companion video in the same transaction (parent tombstone before companion) and removes both files from disk. Queries that omit an explicit `visibility` filter (such as Trash, Albums, Statistics, and Search) must exclude `visibility = 'hidden'` rows so companion videos never appear as duplicate cards or inflate counts. Download Archives export the parent image file only (matching Immich Web).
2. **Database-only metadata overrides**: Editing `dateTimeOriginal` or `description` updates SQLite (`asset_exif` plus `assets.file_created_at`/`assets.local_date_time`) and advances `sync_seq` for `AssetsV2` + `AssetExifsV1` without modifying original media files on disk or relocating `YYYY/MM/` paths.

## Considered Options

- **Leave companion `.mov` independent on delete/purge**: simpler delete code, but permanently purging a Live Photo leaves an unreferenced `hidden` `.mov` on disk forever because hidden assets are never listed in Trash or Timeline.
- **Write EXIF edits back into original files via ExifTool/ffmpeg**: preserves edits if files are copied out of LumaJar, but introduces an external dependency, risks corrupting HEIC/MOV containers, invalidates SHA-1 deduplication checksums, and breaks the read-only original-file guarantee.

## Consequences

- `internal/library` must expand any permanent-purge target list (`DeleteAssets(force: true)`, `EmptyTrash`, `PurgeExpiredTrash`) to include owned `visibility = 'hidden'` companion videos referenced by `live_photo_video_id`, while soft-delete leaves companions active (`deleted_at IS NULL`); `internal/db` runs an idempotent startup migration to clear `deleted_at` on historically soft-deleted companions still referenced by non-tombstone parents; and `POST /api/admin/scan` may auto-pair same-directory, same-stem still images and short (`<= 10s`) `.mov` files by marking the `.mov` as `hidden`.
- `assets.original_path` remains immutable after ingest even when `dateTimeOriginal` is edited; timeline grouping follows `assets.local_date_time`.
