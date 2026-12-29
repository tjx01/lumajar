---
status: accepted
---

# Strictly Read-Only External Libraries and Non-Uploading Shared Links

To support indexing existing NAS photo archives and sharing photos in both public-domain and LAN-only open-source deployments without compromising host filesystem safety or opening unauthenticated write surfaces, we establish two permanent boundaries:

1. **External Libraries are statically declared and strictly read-only**: External Libraries are declared solely in `config.json` (never added or mutated via Web/HTTP APIs to prevent arbitrary host filesystem exposure). Indexed External Assets record their source library identifier alongside a library-relative path, are never moved or deleted on disk by LumaJar, and reject client delete requests (`400 Bad Request`, guiding users to Archive instead). An External Asset transitions to a `Tombstone` (releasing its checksum and deleting generated thumbnails) only when the backing file disappears from disk and a scan detects its absence.
2. **Shared Links are read-only and defer URL construction to `externalDomain` fallback**: Shared Links support `ALBUM` and `INDIVIDUAL` sharing with optional expiration, bcrypt-hashed password protection (rate-limited via `/api/shared-links/login` with a scoped `HttpOnly` cookie), metadata visibility toggle, download toggle, and custom slugs, but permanently disable anonymous uploads (`allowUpload` is always `false`). Following Immich `v4.0.1`, the server exposes an optional `external_domain` config setting through `GET /api/config` and `GET /api/server/config`; when configured, clients build share URLs against it, and when omitted (LAN-only or reverse-proxied local deployments), iOS and Web fall back to the active server origin with zero extra setup.

## Considered Options

- **Allow deleting External Assets in LumaJar with a skip-list/blocklist**: lets users hide deleted External Assets without touching disk, but requires a persistent exclusion table, complicates deduplication and re-import semantics, and blurs the contract with Archive.
- **Allow Web `/admin` UI to mount arbitrary host paths**: more convenient than editing `config.json`, but turns any compromised admin session into full read access over the host OS filesystem.
- **Support `allowUpload` on Shared Links**: matches full Immich feature parity, but exposes an unauthenticated disk-fill and malware-upload surface on home NAS instances.

## Consequences

- `assets` must distinguish managed-library paths from External Library paths (e.g., via an `external_library` column) so all disk reads, folder views, and purge routines resolve roots safely and never call `os.Remove` on external paths.
- Local scans must reconcile both `storage_dir` and configured External Libraries, pruning missing External Assets into `Tombstone` rows only when the configured External Library root itself is mounted and readable (preventing accidental mass tombstoning when an external drive is offline).
- When no Shared Links exist, all public `/share/*` and `/s/*` routes return `404`, leaving purely private deployments with zero anonymous surface.
