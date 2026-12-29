---
status: accepted
---

# Pure-Go E2E Testing with Isolated Headless Chrome and iOS Protocol Harness

We run end-to-end verification in two pure-Go layers instead of introducing a Node/Playwright stack or macOS/iOS simulator tooling:

1. **iOS Protocol Harness + OpenAPI Contract Validation** (runs inside default `go test ./...`): replays the official Immich `v4.0.1` mobile lifecycle against a real isolated LumaJar server and validates response payloads against `docs/upstream/immich-openapi-specs.json`.
2. **Headless Chrome Web E2E + Cross-Client Sync Assertions** (runs via `go test -tags=e2e ./e2e/...` and gates CI deployment): drives the system-installed Chrome with `--headless=new`, `--mute-audio`, and a per-test `--user-data-dir` temp profile so it never pops windows, plays sound, or interferes with the user's active browser sessions on the Windows NAS.

## Considered Options

- **Node Playwright**: richer browser debugging ecosystem, but adds `package.json`, `node_modules`, and a separate browser download cache to an otherwise single-toolchain Go repository and CI pipeline.
- **Real iOS device / macOS simulator automation**: impossible on a Windows NAS without dedicated macOS hardware and cannot instrument the closed App Store Immich binary.

## Consequences

- Cross-client flows (e.g. Web UI edits verified immediately via the iOS Sync v2 stream) live in one Go test binary with zero Node build dependencies.
- Pure client-side iOS issues (Apple Photos permissions, iOS background scheduling, native AVPlayer quirks) remain outside automated coverage and still warrant a quick manual spot-check when introducing a brand-new protocol family.
