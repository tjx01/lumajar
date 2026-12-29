---
status: accepted
---

# Permanent Single-User API Boundary and Locked Folder Isolation

> **Amended by [ADR-0007](0007-lightweight-single-user-p7-extensions.md)**: offline `Place Index` reverse geocoding, non-destructive `Asset Edit`, `Passkey` sign-in, and `POST /api/search/large-assets` are admitted into scope for P7 as zero-AI, pure-Go single-user capabilities; multi-user/family sharing, AI/ML, HLS transcoding, and official ops/admin endpoints remain permanently excluded.

After P0–P5 cover core backup, Sync v2, media lifecycle, sharing, memories, stacks, tags, profile, and opt-in GPS maps (113 of 303 Immich `v4.0.1` endpoints), LumaJar locks two long-term boundaries for the remaining API surface:

1. **Permanent single-user, zero-AI, zero-transcode, zero-external-data API ceiling**: Roughly 165 remaining upstream endpoints are permanently closed as `Skip` (or kept as safe empty `Stub`s), including multi-user/family sharing (`Users (admin)`, `Partners`, shared-album collaborators, `Activities`), AI/ML (`People`, `Faces`, `Cluster groups`, `Duplicates`, `OCR`, smart search), official Postgres/BullMQ/plugin/workflow/admin operations, enterprise SSO (`OAuth`, `Passkeys`), HLS transcoding, non-destructive `Asset Edits`, offline reverse-geocoding datasets, and redundant API layers (`Libraries`, `Notifications` writes, `Asset files`). Only ~25 lightweight single-user endpoints remain in scope as the protocol-closure milestone (P6): Locked Folder / PIN elevation, persisted `Asset Metadata`, partial `POST /api/assets/jobs` (`regenerate-thumbnail` and `refresh-metadata` executed, unsupported jobs silent `204`), remote sync-reset / API key rotation / onboarding persistence, and read-only album/search/server/heatmap stats.
2. **Locked Folder auto-detachment and fail-closed PIN isolation**: Transitioning an Asset to `visibility = "locked"` transactionally detaches it from Albums, Stacks, Memories, and Shared Links (while retaining private Tags, which remain excluded outside Elevated Sessions). Un-elevated sessions and all API Keys never see Locked Assets in queries or statistics and receive `403` on direct detail/media/download requests. PIN verification is rate-limited (5 failed attempts/minute), grants a 15-minute sliding Elevated Session window, and clearing the PIN (`DELETE /api/auth/pin-code`) leaves existing Locked Assets locked rather than auto-exposing them (unlocking remains available via account password or a newly set PIN). `Sync Stream` still replicates `AssetV2` records carrying `visibility = "locked"` so signed-in mobile clients know which items moved into Locked Folder, while HTTP detail and media endpoints strictly enforce `isElevated`.

## Considered Options

- **Expand to multi-user family accounts and partner sharing**: Doubles authorization, query filtering, and Sync v2 (`Partner*` / `AlbumAssetsV2`) complexity for a personal single-account NAS server.
- **Keep Locked Assets attached to Albums/Stacks or auto-unlock on PIN reset**: Simpler transitions, but risks leaking private photos through album covers, stack counts, shared links, or accidental PIN removal.
- **Filter Locked Assets out of Sync Stream completely**: Hides locked metadata from synced devices, but breaks the official Immich iOS app's Locked Folder view and prevents cross-device lock transitions from disappearing off the mobile timeline.
- **Return `400` for unsupported `POST /api/assets/jobs` enum values (`refresh-faces`, `transcode-video`)**: Strictly accurate, but causes noisy client error toasts when mobile apps trigger bulk refresh actions.

## Consequences

- `docs/immich-api-matrix.md` and future specs treat the 165 excluded endpoints as explicitly out of scope rather than open backlog; introducing multi-user accounts or AI/ML later requires a deliberate architectural superseding ADR.
- All Asset visibility transitions to `locked` must flow through `internal/library` so Album, Stack, Memory, and Shared Link detachment happens in the same transaction as the `sync_seq` bump.
- All six PIN and session lock/unlock endpoints (`POST/PUT/DELETE /api/auth/pin-code`, `POST /api/auth/session/lock|unlock`, `POST /api/sessions/{id}/lock`), `PATCH /api/sessions/{id}`, and `POST /api/api-keys/{id}/rotate` require `requireSession` (API Keys rejected with `403`).
- `asset_metadata` persistence enforces per-value (`64 KiB`) and per-asset (`32` keys) guardrails and purges rows atomically when an Asset becomes a `Tombstone`.
