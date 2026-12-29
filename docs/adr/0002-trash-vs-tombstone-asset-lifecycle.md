---
status: accepted
---

# Distinguish Trashed Assets from Purged Tombstones in the Assets Table

We keep permanently deleted assets as tombstone rows rather than physically deleting them from SQLite, while distinguishing them from restorable Trash items:

- **Trashed Asset** (soft delete): `deleted_at IS NOT NULL` and `original_path <> ''`. Media files and the original 20-byte SHA-1 `checksum` remain intact so the user can restore the item within the retention window (`trash_days`, default 30 days) and duplicate uploads do not silently recreate a trashed copy.
- **Tombstone** (permanent purge / Trash expiration): `deleted_at IS NOT NULL` and `original_path = ''`. Disk files are deleted and `checksum` is replaced with a unique sentinel (`deleted:<id>`) so the same photo can be re-uploaded later, while the row stays with a bumped `sync_seq` to emit `AssetDeleteV1` to offline clients.

## Considered Options

- **Hard `DELETE FROM assets` on permanent purge**: simpler queries, but offline iOS clients whose Sync Cursor predates the deletion would never receive `AssetDeleteV1` and would keep stale ghost items on the device.
- **Separate `asset_tombstones` table**: cleaner separation of concerns, but requires unioning two tables during Sync v2 cursor scans and migrating existing P0/P1 production data.

## Consequences

- Every Trash query, count, and restore path must filter on `deleted_at IS NOT NULL AND original_path <> ''`, never on `deleted_at IS NOT NULL` alone.
- Sync v2 must emit `AssetV2` (with `deletedAt` populated) for Trashed Assets and `AssetDeleteV1` for Tombstones.
