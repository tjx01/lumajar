package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
	"github.com/tjx01/lumajar/internal/geo"
	"github.com/tjx01/lumajar/internal/library"
	"github.com/tjx01/lumajar/internal/media"
	"github.com/tjx01/lumajar/internal/realtime"
	"github.com/tjx01/lumajar/internal/syncv2"
)

var mediaQueueSize = 1024

type Options struct {
	LogsDir      string
	Now          func() time.Time
	MediaWorkers int
	GeoResolver  geo.Resolver
	FFmpegRunner func(ctx context.Context, bin string, args ...string) error
	PingInterval time.Duration
	PingTimeout  time.Duration
}

type Server struct {
	cfg            config.Config
	store          *db.Store
	verMajor       int
	verMinor       int
	verPatch       int
	trustedProxies    []netip.Prefix
	limiter           *loginLimiter
	passkeyLimiter    *loginLimiter
	signUpLimiter     *loginLimiter
	sharedLinkLimiter *loginLimiter
	pinLimiter        *loginLimiter
	passkeyRPs        map[string]*passkeyRP
	passkeyChallenges *passkeyChallengeStore
	now               func() time.Time
	startedAt      time.Time
	logsDir        string
	unknownLogMu   sync.Mutex
	tasks          *taskSupervisor
	memoryMu       sync.Mutex
	lastMemoryDay  string
	webAssets      map[string]staticEntry
	library        *library.Library
	uploads        *uploadCoordinator
	authCache      *authCache
	hub            *realtime.Hub
	sync           *syncv2.Engine
	mux            *http.ServeMux
	handler        http.Handler
}

func New(cfg config.Config, store *db.Store, opts Options) (*Server, error) {
	major, minor, patch, err := cfg.ParseVersion()
	if err != nil {
		return nil, err
	}
	trusted, err := cfg.ParseTrustedProxies()
	if err != nil {
		return nil, err
	}
	passkeyRPs, err := initPasskeyRPs(cfg)
	if err != nil {
		return nil, err
	}
	logsDir := opts.LogsDir
	if logsDir == "" {
		logsDir = cfg.LogsDir()
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	store.SetNowFunc(nowFn)

	workers := opts.MediaWorkers
	if workers == 0 {
		workers = 2
	}
	var s *Server
	mediaProc := media.NewProcessor(store, media.ProcessorOptions{
		Workers:      workers,
		FFmpegPath:   cfg.FFmpegPath,
		ThumbsDir:    cfg.ThumbsDir(),
		QueueSize:    mediaQueueSize,
		FFmpegRunner: opts.FFmpegRunner,
		OnComplete: func(job media.Job) {
			if s != nil {
				s.handleMediaComplete(job)
			}
		},
		OnFailure: func(job media.Job, err error) {
			if s != nil && s.library != nil {
				s.library.RecordMediaFailure(job.AssetID)
			}
		},
	})
	geoResolver := resolveGeoOption(cfg, opts.GeoResolver)
	s = &Server{
		cfg:            cfg,
		store:          store,
		verMajor:       major,
		verMinor:       minor,
		verPatch:       patch,
		trustedProxies:    trusted,
		limiter:           newLoginLimiter(10, time.Minute, nowFn),
		passkeyLimiter:    newLoginLimiter(10, time.Minute, nowFn),
		signUpLimiter:     newLoginLimiter(10, time.Minute, nowFn),
		sharedLinkLimiter: newLoginLimiter(10, time.Minute, nowFn),
		pinLimiter:        newLoginLimiter(5, time.Minute, nowFn),
		passkeyRPs:        passkeyRPs,
		passkeyChallenges: newPasskeyChallengeStore(passkeyChallengeMaxEntries, passkeyChallengeTTL, nowFn),
		now:               nowFn,
		startedAt:      nowFn().UTC(),
		logsDir:        logsDir,
		tasks:          newTaskSupervisor(nowFn),
		uploads:        newUploadCoordinator(),
		authCache:      newAuthCache(nowFn),
		webAssets:      loadStaticAssets(cfg.ServerVersion),
		sync:           syncv2.New(store, syncv2.Options{Now: nowFn}),
		mux:            http.NewServeMux(),
	}
	s.hub = realtime.NewHub(realtime.Options{
		PingInterval:  opts.PingInterval,
		PingTimeout:   opts.PingTimeout,
		Authenticate:  s.authenticateSocket,
		AuthToken:     s.authenticateSocketToken,
		SessionActive: s.isSocketSessionActive,
	})
	s.library = library.New(store, library.Options{
		StorageDir:           cfg.StorageDir,
		ExternalLibraries:    cfg.ExternalLibraries,
		ThumbsDir:            cfg.ThumbsDir(),
		TrashDays:            cfg.TrashDays,
		Now:                  nowFn,
		Media:                mediaProc,
		Geo:                  geoResolver,
		OnEvent:              s.handleLibraryEvent,
		OnMediaQueueOverflow: func() {
			if s != nil {
				s.triggerMediaBackfill()
			}
		},
	})
	s.registerRoutes()
	s.handler = gzipMiddleware(s.mux)
	s.startMaintenanceLoop()
	return s, nil
}

func (s *Server) Close() {
	if s.tasks != nil {
		s.tasks.close()
	}
	if s.hub != nil {
		s.hub.Close()
	}
	if s.library != nil {
		s.library.Close()
	}
}

func (s *Server) Handler() http.Handler {
	return s.handler
}

func (s *Server) Library() *library.Library {
	return s.library
}

func (s *Server) NewHTTPServer() *http.Server {
	// Intentionally omit ReadTimeout/WriteTimeout so large video uploads and long Sync v2 streams are never cut off.
	return &http.Server{
		Addr:              s.cfg.Listen,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

func (s *Server) registerRoutes() {
	// Public discovery endpoint (do not register under /api/ so clients configured with .../api get 404).
	s.mux.HandleFunc("GET /.well-known/immich", s.handleWellKnownImmich)

	// Public handshake & config endpoints.
	s.mux.HandleFunc("GET /api/server/ping", s.handlePing)
	s.mux.HandleFunc("GET /api/server/version", s.handleVersion)
	s.mux.HandleFunc("GET /api/server/media-types", s.handleMediaTypes)
	s.mux.HandleFunc("GET /api/public/config", s.handlePublicConfig)
	s.mux.HandleFunc("GET /api/public/config/defaults", s.handlePublicConfigDefaults)
	s.mux.HandleFunc("GET /api/server/config", s.handleServerConfig)
	s.mux.HandleFunc("GET /api/server/features", s.handleServerFeatures)

	// Authentication entry points (separate limiters so first-run sign-up never blocks auto-login).
	s.mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	s.mux.HandleFunc("POST /api/auth/admin-sign-up", s.handleAdminSignUp)

	// Passkeys (WebAuthn). Management endpoints strictly require session auth (reject x-api-key).
	s.mux.HandleFunc("GET /api/passkeys", s.requireSession(s.handleListPasskeys))
	s.mux.HandleFunc("GET /api/passkeys/{id}", s.requireSession(s.handleGetPasskey))
	s.mux.HandleFunc("PATCH /api/passkeys/{id}", s.requireSession(s.handleUpdatePasskey))
	s.mux.HandleFunc("DELETE /api/passkeys/{id}", s.requireSession(s.handleDeletePasskey))
	s.mux.HandleFunc("POST /api/passkeys/registration/start", s.requireSession(s.handlePasskeyRegistrationStart))
	s.mux.HandleFunc("POST /api/passkeys/registration/finish", s.requireSession(s.handlePasskeyRegistrationFinish))
	s.mux.HandleFunc("POST /api/passkeys/authentication/start", s.handlePasskeyAuthenticationStart)
	s.mux.HandleFunc("POST /api/passkeys/authentication/finish", s.handlePasskeyAuthenticationFinish)

	// Authenticated endpoints (granular Immich v4.0.1 permissions).
	s.mux.HandleFunc("GET /api/server/about", s.requirePerm("server.about", s.handleAbout))
	s.mux.HandleFunc("GET /api/server/storage", s.requirePerm("server.storage", s.handleStorage))
	s.mux.HandleFunc("GET /api/server/statistics", s.requirePerm("server.statistics", s.handleGetServerStatistics))
	s.mux.HandleFunc("GET /api/server/version-check", s.requirePerm("server.versionCheck", s.handleVersionCheck))
	s.mux.HandleFunc("GET /api/server/license", s.requirePerm("serverLicense.read", s.handleLicenseNotFound))
	s.mux.HandleFunc("GET /api/config", s.requirePerm("userConfig.read", s.handleUserConfig))
	s.mux.HandleFunc("GET /api/config/defaults", s.requirePerm("userConfig.read", s.handleUserConfigDefaults))
	s.mux.HandleFunc("POST /api/auth/logout", s.requireSession(s.handleLogout))
	s.mux.HandleFunc("POST /api/auth/change-password", s.requireSession(s.handleChangePassword))
	s.mux.HandleFunc("POST /api/auth/validateToken", s.requirePerm(apiKeyAccessReadOnly, s.handleValidateToken))
	s.mux.HandleFunc("GET /api/auth/status", s.requirePerm(apiKeyAccessReadOnly, s.handleAuthStatus))
	s.mux.HandleFunc("POST /api/auth/pin-code", s.requireSession(s.handleSetupPinCode))
	s.mux.HandleFunc("PUT /api/auth/pin-code", s.requireSession(s.handleChangePinCode))
	s.mux.HandleFunc("DELETE /api/auth/pin-code", s.requireSession(s.handleResetPinCode))
	s.mux.HandleFunc("POST /api/auth/session/lock", s.requireSession(s.handleLockAuthSession))
	s.mux.HandleFunc("POST /api/auth/session/unlock", s.requireSession(s.handleUnlockAuthSession))

	// Session management endpoints (session-auth only).
	s.mux.HandleFunc("GET /api/sessions", s.requireSession(s.handleListSessions))
	s.mux.HandleFunc("DELETE /api/sessions", s.requireSession(s.handleDeleteOtherSessions))
	s.mux.HandleFunc("PATCH /api/sessions/{id}", s.requireSession(s.handleUpdateSession))
	s.mux.HandleFunc("DELETE /api/sessions/{id}", s.requireSession(s.handleDeleteSession))
	s.mux.HandleFunc("POST /api/sessions/{id}/lock", s.requireSession(s.handleLockSession))

	// API key management endpoints (/me requires api_key auth; management requires session auth).
	s.mux.HandleFunc("GET /api/api-keys", s.requireSession(s.handleListAPIKeys))
	s.mux.HandleFunc("POST /api/api-keys", s.requireSession(s.handleCreateAPIKey))
	s.mux.HandleFunc("GET /api/api-keys/me", s.requirePerm(apiKeyAccessReadOnly, s.handleGetMyAPIKey))
	s.mux.HandleFunc("GET /api/api-keys/{id}", s.requireSession(s.handleGetAPIKey))
	s.mux.HandleFunc("PATCH /api/api-keys/{id}", s.requireSession(s.handleUpdateAPIKey))
	s.mux.HandleFunc("POST /api/api-keys/{id}/rotate", s.requireSession(s.handleRotateAPIKey))
	s.mux.HandleFunc("DELETE /api/api-keys/{id}", s.requireSession(s.handleDeleteAPIKey))
	s.mux.HandleFunc("GET /api/users/me", s.requirePerm("user.read", s.handleGetMe))
	s.mux.HandleFunc("GET /api/users/me/calendar-heatmap", s.requirePerm("user.read", s.handleGetMyCalendarHeatmap))
	s.mux.HandleFunc("PATCH /api/users/me", s.requirePerm("user.update", s.handleUpdateMe))
	s.mux.HandleFunc("GET /api/users/me/onboarding", s.requirePerm("userOnboarding.read", s.handleGetMyOnboarding))
	s.mux.HandleFunc("PUT /api/users/me/onboarding", s.requirePerm("userOnboarding.update", s.handleUpdateMyOnboarding))
	s.mux.HandleFunc("DELETE /api/users/me/onboarding", s.requirePerm("userOnboarding.delete", s.handleDeleteMyOnboarding))
	s.mux.HandleFunc("GET /api/users/me/preferences", s.requirePerm("userPreference.read", s.handleGetMyPreferences))
	s.mux.HandleFunc("PATCH /api/users/me/preferences", s.requirePerm("userPreference.update", s.handleUpdateMyPreferences))
	s.mux.HandleFunc("GET /api/users/me/license", s.requirePerm("userLicense.read", s.handleLicenseNotFound))
	s.mux.HandleFunc("POST /api/users/profile-image", s.requirePerm("userProfileImage.update", s.handleUploadProfileImage))
	s.mux.HandleFunc("DELETE /api/users/profile-image", s.requirePerm("userProfileImage.delete", s.handleDeleteProfileImage))
	s.mux.HandleFunc("GET /api/users/{id}/profile-image", s.requirePerm("userProfileImage.read", s.handleProfileImage))

	// Sync v2 streaming endpoints (session-scoped cursors).
	s.mux.HandleFunc("POST /api/sync/stream", s.requireSession(s.handleSyncStream))
	s.mux.HandleFunc("GET /api/sync/ack", s.requireSession(s.handleGetSyncAck))
	s.mux.HandleFunc("POST /api/sync/ack", s.requireSession(s.handleSetSyncAck))
	s.mux.HandleFunc("DELETE /api/sync/ack", s.requireSession(s.handleDeleteSyncAck))

	// Timeline bucket queries.
	s.mux.HandleFunc("GET /api/timeline/buckets", s.requirePerm("asset.read", s.handleGetTimeBuckets))
	s.mux.HandleFunc("GET /api/timeline/bucket", s.requirePerm("asset.read", s.handleGetTimeBucket))

	// Asset deduplication, upload, retrieval, playback & deletion.
	s.mux.HandleFunc("POST /api/assets/bulk-upload-check", s.requirePerm("asset.upload", s.handleBulkUploadCheck))
	s.mux.HandleFunc("GET /api/assets/statistics", s.requirePerm("asset.statistics", s.handleGetAssetStatistics))
	s.mux.HandleFunc("POST /api/assets", s.requirePerm("asset.upload", s.handleUploadAsset))

	// v4 resumable uploads (OPTIONS is public; all other methods including GET/HEAD require asset.upload or all).
	s.mux.HandleFunc("OPTIONS /api/uploads", s.handleUploadOptions)
	s.mux.HandleFunc("POST /api/uploads", s.requirePerm("asset.upload", s.handleStartUpload))
	s.mux.HandleFunc("GET /api/uploads/{id}", s.requirePerm("asset.upload", s.handleGetUploadStatus))
	s.mux.HandleFunc("PATCH /api/uploads/{id}", s.requirePerm("asset.upload", s.handleResumeUpload))
	s.mux.HandleFunc("DELETE /api/uploads/{id}", s.requirePerm("asset.upload", s.handleCancelUpload))
	s.mux.HandleFunc("PUT /api/uploads/{id}/sidecar", s.requirePerm("asset.upload", s.handleUploadSidecar))
	s.mux.HandleFunc("PATCH /api/assets", s.requirePerm("asset.update", s.handleUpdateAssets))
	s.mux.HandleFunc("DELETE /api/assets", s.requirePerm("asset.delete", s.handleDeleteAssets))
	s.mux.HandleFunc("POST /api/assets/jobs", s.requirePerm("job.create", s.handleAssetJobs))
	s.mux.HandleFunc("PUT /api/assets/metadata", s.requirePerm("asset.update", s.handleUpdateAssetMetadata))
	s.mux.HandleFunc("DELETE /api/assets/metadata", s.requirePerm("asset.update", s.handleDeleteAssetMetadata))
	s.mux.HandleFunc("GET /api/assets/{id}/metadata", s.requirePerm("asset.read", s.handleListAssetMetadata))
	s.mux.HandleFunc("PUT /api/assets/{id}/metadata", s.requirePerm("asset.update", s.handleUpsertAssetMetadata))
	s.mux.HandleFunc("GET /api/assets/{id}/metadata/{key}", s.requirePerm("asset.read", s.handleGetAssetMetadataKey))
	s.mux.HandleFunc("DELETE /api/assets/{id}/metadata/{key}", s.requirePerm("asset.update", s.handleDeleteAssetMetadataKey))
	s.mux.HandleFunc("GET /api/assets/{id}/edits", s.requirePerm("asset.edit.get", s.handleGetAssetEdits))
	s.mux.HandleFunc("PUT /api/assets/{id}/edits", s.requirePerm("asset.edit.create", s.handlePutAssetEdits))
	s.mux.HandleFunc("DELETE /api/assets/{id}/edits", s.requirePerm("asset.edit.delete", s.handleDeleteAssetEdits))
	s.mux.HandleFunc("GET /api/assets/{id}", s.requirePermOrSharedLink("asset.read", false, s.handleGetAsset))
	s.mux.HandleFunc("PATCH /api/assets/{id}", s.requirePerm("asset.update", s.handleUpdateAsset))
	s.mux.HandleFunc("GET /api/assets/{id}/thumbnail", s.requirePermOrSharedLink("asset.view", false, s.handleGetAssetThumbnail))
	s.mux.HandleFunc("GET /api/assets/{id}/original", s.requirePermOrSharedLink("asset.download", true, s.handleGetAssetOriginal))
	s.mux.HandleFunc("GET /api/assets/{id}/video/playback", s.requirePermOrSharedLink("asset.view", false, s.handleGetAssetVideoPlayback))

	// Trash restore and empty endpoints.
	s.mux.HandleFunc("POST /api/trash/restore", s.requirePerm("asset.delete", s.handleRestoreTrash))
	s.mux.HandleFunc("POST /api/trash/restore/assets", s.requirePerm("asset.delete", s.handleRestoreTrashAssets))
	s.mux.HandleFunc("POST /api/trash/empty", s.requirePerm("asset.delete", s.handleEmptyTrash))

	// Albums management endpoints.
	s.mux.HandleFunc("GET /api/albums", s.requirePerm("album.read", s.handleListAlbums))
	s.mux.HandleFunc("POST /api/albums", s.requirePerm("album.create", s.handleCreateAlbum))
	s.mux.HandleFunc("PUT /api/albums/assets", s.requirePerm("albumAsset.create", s.handleAddAssetsToAlbums))
	s.mux.HandleFunc("GET /api/albums/statistics", s.requirePerm("album.statistics", s.handleGetAlbumStatistics))
	s.mux.HandleFunc("GET /api/albums/{id}", s.requirePermOrSharedLink("album.read", false, s.handleGetAlbum))
	s.mux.HandleFunc("PATCH /api/albums/{id}", s.requirePerm("album.update", s.handleUpdateAlbum))
	s.mux.HandleFunc("DELETE /api/albums/{id}", s.requirePerm("album.delete", s.handleDeleteAlbum))
	s.mux.HandleFunc("GET /api/albums/{id}/map-markers", s.requirePermOrSharedLink("album.read", false, s.handleGetAlbumMapMarkers))
	s.mux.HandleFunc("PUT /api/albums/{id}/assets", s.requirePerm("albumAsset.create", s.handleAddAlbumAssets))
	s.mux.HandleFunc("DELETE /api/albums/{id}/assets", s.requirePerm("albumAsset.delete", s.handleRemoveAlbumAssets))

	// Stacks management endpoints (granular API key permissions per OpenAPI v4.0.1).
	s.mux.HandleFunc("GET /api/stacks", s.requirePerm("stack.read", s.handleListStacks))
	s.mux.HandleFunc("POST /api/stacks", s.requirePerm("stack.create", s.handleCreateStack))
	s.mux.HandleFunc("DELETE /api/stacks", s.requirePerm("stack.delete", s.handleDeleteStacks))
	s.mux.HandleFunc("GET /api/stacks/{id}", s.requirePerm("stack.read", s.handleGetStack))
	s.mux.HandleFunc("PATCH /api/stacks/{id}", s.requirePerm("stack.update", s.handleUpdateStack))
	s.mux.HandleFunc("DELETE /api/stacks/{id}", s.requirePerm("stack.delete", s.handleDeleteStack))
	s.mux.HandleFunc("DELETE /api/stacks/{id}/assets/{assetId}", s.requirePerm("stack.update", s.handleRemoveAssetFromStack))

	// Tags management endpoints (granular API key permissions per OpenAPI v4.0.1).
	s.mux.HandleFunc("GET /api/tags", s.requirePerm("tag.read", s.handleListTags))
	s.mux.HandleFunc("POST /api/tags", s.requirePerm("tag.create", s.handleCreateTag))
	s.mux.HandleFunc("PUT /api/tags", s.requirePerm("tag.create", s.handleUpsertTags))
	s.mux.HandleFunc("PUT /api/tags/assets", s.requirePerm("tag.asset", s.handleBulkTagAssets))
	s.mux.HandleFunc("DELETE /api/tags/assets", s.requirePerm("tag.asset", s.handleBulkUntagAssets))
	s.mux.HandleFunc("POST /api/tags/assets/search", s.requirePerm("tag.read", s.handleQueryTagsForAssets))
	s.mux.HandleFunc("GET /api/tags/{id}", s.requirePerm("tag.read", s.handleGetTag))
	s.mux.HandleFunc("PATCH /api/tags/{id}", s.requirePerm("tag.update", s.handleUpdateTag))
	s.mux.HandleFunc("DELETE /api/tags/{id}", s.requirePerm("tag.delete", s.handleDeleteTag))
	s.mux.HandleFunc("PUT /api/tags/{id}/assets", s.requirePerm("tag.asset", s.handleTagAssets))
	s.mux.HandleFunc("DELETE /api/tags/{id}/assets", s.requirePerm("tag.asset", s.handleUntagAssets))

	// Read-only shared links endpoints (management requires session or sharedLink.* / all API key).
	s.mux.HandleFunc("GET /api/shared-links/me", s.handleGetMySharedLink)
	s.mux.HandleFunc("POST /api/shared-links/login", s.handleLoginSharedLink)
	s.mux.HandleFunc("GET /api/shared-links", s.requirePerm("sharedLink.read", s.handleListSharedLinks))
	s.mux.HandleFunc("POST /api/shared-links", s.requirePerm("sharedLink.create", s.handleCreateSharedLink))
	s.mux.HandleFunc("GET /api/shared-links/{id}", s.requirePerm("sharedLink.read", s.handleGetSharedLink))
	s.mux.HandleFunc("PATCH /api/shared-links/{id}", s.requirePerm("sharedLink.update", s.handleUpdateSharedLink))
	s.mux.HandleFunc("DELETE /api/shared-links/{id}", s.requirePerm("sharedLink.delete", s.handleDeleteSharedLink))
	s.mux.HandleFunc("PUT /api/shared-links/{id}/assets", s.requirePerm("sharedLink.update", s.handleAddSharedLinkAssets))
	s.mux.HandleFunc("DELETE /api/shared-links/{id}/assets", s.requirePerm("sharedLink.update", s.handleRemoveSharedLinkAssets))

	// Bulk download archive endpoints (asset.download or shared link with allowDownload).
	s.mux.HandleFunc("POST /api/download/info", s.requirePermOrSharedLink("asset.download", true, s.handleDownloadInfo))
	s.mux.HandleFunc("POST /api/download/archive", s.requirePermOrSharedLink("asset.download", true, s.handleDownloadArchive))

	// Metadata search and EXIF suggestions endpoints.
	s.mux.HandleFunc("POST /api/search/metadata", s.requirePerm("asset.read", s.handleSearchMetadata))
	s.mux.HandleFunc("POST /api/search/random", s.requirePerm("asset.read", s.handleSearchRandom))
	s.mux.HandleFunc("POST /api/search/large-assets", s.requirePerm("asset.read", s.handleSearchLargeAssets))
	s.mux.HandleFunc("POST /api/search/statistics", s.requirePerm("asset.statistics", s.handleSearchStatistics))
	s.mux.HandleFunc("GET /api/search/suggestions", s.requirePerm("asset.read", s.handleSearchSuggestions))
	s.mux.HandleFunc("GET /api/search/cities", s.requirePerm("asset.read", s.handleSearchCities))
	s.mux.HandleFunc("GET /api/search/places", s.requirePerm("asset.read", s.handleSearchPlaces))
	s.mux.HandleFunc("GET /api/search/explore", s.requirePerm("asset.read", s.handleSearchExplore))

	// Folder view endpoints.
	s.mux.HandleFunc("GET /api/view/folder/unique-paths", s.requirePerm("folder.read", s.handleGetUniqueFolderPaths))
	s.mux.HandleFunc("GET /api/view/folder", s.requirePerm("folder.read", s.handleGetAssetsByFolder))

	// Opt-in pure GPS map endpoints (OpenAPI v4.0.1 permissions: map.read / map.search).
	s.mux.HandleFunc("GET /api/map/markers", s.requirePerm("map.read", s.handleGetMapMarkers))
	s.mux.HandleFunc("GET /api/map/reverse-geocode", s.requirePerm("map.search", s.handleReverseGeocode))

	// LumaJar admin & maintenance endpoints.
	s.mux.HandleFunc("GET /api/admin/status", s.requireAdmin(s.handleAdminStatus))
	s.mux.HandleFunc("GET /api/admin/unknown-api", s.requireAdmin(s.handleAdminUnknownAPI))
	s.mux.HandleFunc("POST /api/admin/scan", s.requireAdmin(s.handleAdminScan))
	s.mux.HandleFunc("POST /api/admin/geocode/backfill", s.requireAdmin(s.handleAdminGeocodeBackfill))

	// Memories endpoints (materialized on_this_day + CRUD; granular memory.* / memoryAsset.*).
	s.mux.HandleFunc("GET /api/memories", s.requirePerm("memory.read", s.handleListMemories))
	s.mux.HandleFunc("GET /api/memories/statistics", s.requirePerm("memory.statistics", s.handleGetMemoryStatistics))
	s.mux.HandleFunc("POST /api/memories", s.requirePerm("memory.create", s.handleCreateMemory))
	s.mux.HandleFunc("GET /api/memories/{id}", s.requirePerm("memory.read", s.handleGetMemory))
	s.mux.HandleFunc("PATCH /api/memories/{id}", s.requirePerm("memory.update", s.handleUpdateMemory))
	s.mux.HandleFunc("DELETE /api/memories/{id}", s.requirePerm("memory.delete", s.handleDeleteMemory))
	s.mux.HandleFunc("PUT /api/memories/{id}/assets", s.requirePerm("memoryAsset.create", s.handleAddMemoryAssets))
	s.mux.HandleFunc("DELETE /api/memories/{id}/assets", s.requirePerm("memoryAsset.delete", s.handleRemoveMemoryAssets))

	// Safe empty-array stubs for home screen initialization.
	s.mux.HandleFunc("GET /api/partners", s.requirePerm("partner.read", s.handleEmptyArray))
	s.mux.HandleFunc("GET /api/notifications", s.requirePerm("notification.read", s.handleEmptyArray))

	// Socket.IO v4 WebSocket realtime endpoint (Engine.IO v4).
	s.mux.Handle("GET /api/socket.io", s.hub)
	s.mux.Handle("GET /api/socket.io/", s.hub)

	// Fallback for any unmatched /api/* route.
	s.mux.HandleFunc("/api/", s.handleUnknownAPI)

	// Embedded Web UI assets and SPA whitelist routes.
	s.mux.HandleFunc("/", s.handleWeb)
}

func (s *Server) handleUnknownAPI(w http.ResponseWriter, r *http.Request) {
	if s.cfg.CaptureUnknownAPI {
		s.recordUnknownAPI(r)
	}
	writeError(w, http.StatusNotFound, fmt.Sprintf("Cannot %s %s", r.Method, r.URL.Path))
}

func (s *Server) recordUnknownAPI(r *http.Request) {
	headers := make(map[string]string, len(r.Header))
	for name, vals := range r.Header {
		if isSensitiveName(name) {
			headers[name] = "[REDACTED]"
			continue
		}
		headers[name] = strings.Join(vals, ", ")
	}
	query := r.URL.Query()
	for key := range query {
		if isSensitiveName(key) {
			query.Set(key, "[REDACTED]")
		}
	}
	entry := map[string]any{
		"time":    time.Now().UTC().Format(time.RFC3339Nano),
		"method":  r.Method,
		"path":    r.URL.Path,
		"query":   query.Encode(),
		"headers": headers,
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return
	}
	line = append(line, '\n')

	s.unknownLogMu.Lock()
	defer s.unknownLogMu.Unlock()
	if err := os.MkdirAll(s.logsDir, 0o755); err != nil {
		return
	}
	logPath := filepath.Join(s.logsDir, "unknown-api.log")
	if fi, err := os.Stat(logPath); err == nil && fi.Size()+int64(len(line)) > maxUnknownAPILogBytes {
		_ = os.Rename(logPath, logPath+".1")
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(line)
}

const maxUnknownAPILogBytes int64 = 2 << 20 // 2 MiB active cap (+ one .1 backup)

func isSensitiveName(name string) bool {
	lower := strings.ToLower(name)
	for _, marker := range []string{"authorization", "cookie", "token", "password", "secret", "api-key", "apikey"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{
		"message":    message,
		"error":      http.StatusText(status),
		"statusCode": status,
	})
}

func nullableString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
