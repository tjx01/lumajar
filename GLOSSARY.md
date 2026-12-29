# LumaJar

A lightweight single-binary Immich-compatible private photo backup and browsing server primarily for Windows NAS (with native Linux/macOS builds), serving both the official Immich iOS app and an embedded Web UI.

## Language

### Media & Lifecycle

**Asset**:
A single photo or video managed by LumaJar, uniquely identified by UUID and deduplicated by its original file's SHA-1 checksum.
_Avoid_: Photo, media item, file, record

**Active Asset**:
An Asset whose original file is intact and not in Trash, organized across the timeline, Archive, or Locked Folder according to its visibility.
_Avoid_: Live asset, normal asset

**Archived Asset**:
An Active Asset whose visibility is set to `archive`, hidden from the main photo timeline while remaining accessible in the Archive view, Albums, and search.
_Avoid_: Hidden asset, muted photo

**Locked Asset**:
An Active Asset whose visibility is set to `locked`, detached from Albums, Stacks, Memories, and Shared Links, and accessible only through an Elevated Session.
_Avoid_: Private photo, vault item, hidden asset

**Asset Metadata**:
Client- or user-authored key-value JSON entries attached to an Asset (such as mobile cloud-ID mappings) that persist independently of file EXIF and replicate via Sync Stream.
_Avoid_: EXIF info, custom tag, sidecar file

**Asset Edit**:
A non-destructive sequence of crop, rotate, or mirror actions recorded against an image Asset so edited previews and downloads can be rendered without modifying the original file.
_Avoid_: Image filter, destructive edit, modified original

**Place Index**:
A static offline gazetteer mapping GPS coordinates to city, state, and country names for local reverse geocoding and place search without external network calls.
_Avoid_: Geo API, map tile, location cache

**Live Photo**:
A still-image Asset paired with a hidden short companion motion video (`livePhotoVideoId`) whose lifecycle follows the parent image.
_Avoid_: Motion photo pair, linked video

**Trashed Asset**:
A soft-deleted Asset held in Trash with its original file and checksum preserved so it can be restored before expiration.
_Avoid_: Deleted asset, soft-deleted tombstone

**Tombstone**:
A permanently purged Asset whose media files have been removed from disk and whose deduplication checksum has been released, kept only so offline clients receive a delete event on next sync.
_Avoid_: Trashed asset, soft delete, ghost record

**Time Bucket**:
A calendar-month grouping of Active Assets used to lazily load the photo timeline in reverse chronological order.
_Avoid_: Month group, date page, timeline slice

**External Library**:
A configured read-only directory outside the main managed storage indexed in place without moving, modifying, or deleting its original files.
_Avoid_: Mounted folder, secondary storage, watch folder

**External Asset**:
An Asset indexed from an External Library that cannot be deleted through LumaJar and transitions to a Tombstone only when removed from disk and rescanned.
_Avoid_: Read-only photo, linked file

**Upload Session**:
A temporary resumable upload record tracking received byte offsets for chunked `/api/uploads` ingestion until finalized into an Asset or expired.
_Avoid_: Partial file, tus job, chunk buffer

### Organization

**Album**:
A user-owned named collection of Active Assets that syncs bidirectionally between the Web UI and the iOS app.
_Avoid_: Folder, gallery, collection

**Download Archive**:
A streamed, uncompressed ZIP package of original Asset files generated on demand for bulk export.
_Avoid_: Export bundle, backup zip

**Memory**:
A materialized `on_this_day` collection of Active Assets from prior years sharing the current calendar month and day, synced via Sync Stream.
_Avoid_: Flashback, throwback, anniversary card

**Tag**:
A user-owned hierarchical label (slash-delimited path such as `Travel/Japan/Kyoto`) attached to Assets for manual organization and search filtering without deleting underlying media.
_Avoid_: Label, category, keyword

**Stack**:
A manually grouped set of two or more Active Assets (such as burst shots or RAW+JPG pairs) collapsed behind a single primary cover Asset in the timeline and synced via Sync Stream.
_Avoid_: Group, burst cluster, photo set

### Synchronization & Verification

**Sync Stream**:
The incremental JSONL event feed (`Sync v2`) that replicates Users, Assets, EXIF, Asset Metadata, Asset Edits, Albums, Memories, and Stacks from LumaJar to mobile clients.
_Avoid_: Poll feed, delta API

**Sync Cursor**:
A per-session, per-entity-type watermark acknowledged by a client to mark which Sync Stream events have already been applied.
_Avoid_: Offset, checkpoint, sync token

**iOS Protocol Harness**:
An automated test client that replays the official Immich iOS app's request sequence and validates responses against the upstream OpenAPI contract.
_Avoid_: Mock client, unit test stub

### Security & Access

**API Key**:
A user-owned revocable secret credential passed via `x-api-key` for CLI or script automation, scoped to explicit permissions and isolated from password, key, and admin management.
_Avoid_: Access token, session key, personal token

**Shared Link**:
A user-created public key or custom slug granting scoped read-only (and optionally password-protected or downloadable) access to an Album or selected Active Assets without account login, with anonymous uploads permanently disabled.
_Avoid_: Public URL, guest token, share code

**Elevated Session**:
An authenticated user session temporarily unlocked with the account PIN or password to view and manage Locked Assets until it expires or is explicitly locked.
_Avoid_: Unlocked token, PIN session, admin session

**Passkey**:
A user-registered WebAuthn public-key credential bound to an HTTPS domain that enables passwordless sign-in to a normal session without bypassing Locked Folder elevation.
_Avoid_: Biometric token, OAuth key, hardware PIN
