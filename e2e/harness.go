package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
	"github.com/tjx01/lumajar/internal/server"
)

// TestEnv owns an isolated running LumaJar HTTP server backed by temporary SQLite and storage directories.
type TestEnv struct {
	t         *testing.T
	BaseURL   string
	Server    *server.Server
	Store     *db.Store
	Config    config.Config
	Validator *OpenAPIValidator

	mu         sync.Mutex
	now        time.Time
	server5xx  []string
	mutations  []string
	allow5xx   bool
}

type statusCaptureWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusCaptureWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusCaptureWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

func (w *statusCaptureWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusCaptureWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := w.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, errors.New("hijack not supported")
}

func (w *statusCaptureWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

type TestEnvOptions struct {
	ModifyConfig func(*config.Config)
	FFmpegPath   string
}

func NewTestEnv(t *testing.T, opts TestEnvOptions) *TestEnv {
	t.Helper()

	validator, err := LoadDefaultOpenAPIValidator()
	if err != nil {
		if strings.TrimSpace(os.Getenv("LUMAJAR_OPENAPI_SPEC")) == "" && errors.Is(err, os.ErrNotExist) {
			t.Logf("OpenAPI contract validation disabled (optional upstream spec not found): %v", err)
			validator = nil
		} else {
			t.Fatalf("load OpenAPI validator: %v", err)
		}
	}

	tmp := t.TempDir()
	cfg := config.Config{
		Listen:             "127.0.0.1:0",
		DataDir:            filepath.Join(tmp, "data"),
		StorageDir:         filepath.Join(tmp, "library"),
		FFmpegPath:         opts.FFmpegPath,
		ServerVersion:      "4.0.1",
		ServerPrerelease:   nil,
		ServerFeatureLevel: 1,
		CaptureUnknownAPI:  true,
		TrashDays:          30,
		TrustedProxies:     []string{"127.0.0.1", "::1"},
	}
	if opts.ModifyConfig != nil {
		opts.ModifyConfig(&cfg)
	}
	if err := os.MkdirAll(cfg.StorageDir, 0o755); err != nil {
		t.Fatal(err)
	}

	store, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatalf("open db: %v", err)
	}

	env := &TestEnv{
		t:         t,
		Store:     store,
		Config:    cfg,
		Validator: validator,
		now:       time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC),
	}

	srv, err := server.New(cfg, store, server.Options{
		LogsDir: filepath.Join(tmp, "logs"),
		Now:     env.Now,
	})
	if err != nil {
		_ = store.Close()
		t.Fatalf("new server: %v", err)
	}
	env.Server = srv

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		srv.Close()
		_ = store.Close()
		t.Fatalf("listen: %v", err)
	}
	httpSrv := srv.NewHTTPServer()
	origHandler := httpSrv.Handler
	httpSrv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusCaptureWriter{ResponseWriter: w}
		origHandler.ServeHTTP(rec, r)
		code := rec.status
		if code == 0 {
			code = http.StatusOK
		}
		if code >= 500 && !errors.Is(r.Context().Err(), context.Canceled) {
			// Ignore 5xx written after client-initiated abort (context.Canceled); keep real 5xx and timeouts.
			env.record5xx(fmt.Sprintf("%s %s -> %d", r.Method, r.URL.RequestURI(), code))
		}
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			if strings.HasPrefix(r.URL.Path, "/api/") && !isReadOnlyPostPath(r.Method, r.URL.Path) {
				env.recordMutation(fmt.Sprintf("%s %s -> %d", r.Method, r.URL.Path, code))
			}
		}
	})
	go func() {
		_ = httpSrv.Serve(ln)
	}()

	env.BaseURL = "http://" + ln.Addr().String()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(ctx)
		srv.Close()
		_ = store.Close()
		if errs := env.Server5xx(); len(errs) > 0 && !env.is5xxAllowed() {
			t.Errorf("unexpected HTTP 5xx server response(s) (%d):\n%s", len(errs), strings.Join(errs, "\n"))
		}
	})
	return env
}

func isReadOnlyPostPath(method, path string) bool {
	if method != http.MethodPost {
		return false
	}
	return path == "/api/tags/assets/search" ||
		path == "/api/sync/stream" ||
		path == "/api/download/info" ||
		strings.HasPrefix(path, "/api/search/")
}

func (e *TestEnv) record5xx(entry string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.server5xx = append(e.server5xx, entry)
}

func (e *TestEnv) recordMutation(entry string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.mutations = append(e.mutations, entry)
}

func (e *TestEnv) is5xxAllowed() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.allow5xx
}

func (e *TestEnv) Server5xx() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]string, len(e.server5xx))
	copy(out, e.server5xx)
	return out
}

// MutationsSince returns API write requests (POST/PUT/PATCH/DELETE under /api/) recorded since index start.
func (e *TestEnv) MutationsSince(start int) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if start < 0 || start >= len(e.mutations) {
		return nil
	}
	out := make([]string, len(e.mutations)-start)
	copy(out, e.mutations[start:])
	return out
}

func (e *TestEnv) MutationMark() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.mutations)
}

func (e *TestEnv) Now() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.now
}

func (e *TestEnv) Advance(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.now = e.now.Add(d)
}

func (e *TestEnv) SetNow(t time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.now = t
}

func (e *TestEnv) SeedUser(email, name, password string, isAdmin bool) db.User {
	e.t.Helper()
	hash, err := server.HashPassword(password)
	if err != nil {
		e.t.Fatalf("hash password: %v", err)
	}
	u, err := e.Store.CreateUser(context.Background(), email, name, hash, isAdmin)
	if err != nil {
		e.t.Fatalf("create user %s: %v", email, err)
	}
	return u
}

func (e *TestEnv) NewIOSClient() *IOSClient {
	e.t.Helper()
	return NewIOSClient(e.BaseURL, e.Validator)
}

// WaitForThumbs polls SQLite until each asset has a generated thumbnail path or the timeout expires.
func (e *TestEnv) WaitForThumbs(ownerID string, timeout time.Duration, assetIDs ...string) {
	e.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		allReady := true
		for _, id := range assetIDs {
			asset, _, _, err := e.Store.GetAsset(context.Background(), id, ownerID)
			if err != nil {
				e.t.Fatalf("WaitForThumbs GetAsset(%s): %v", id, err)
			}
			if asset.ThumbPath == "" {
				allReady = false
				break
			}
		}
		if allReady {
			return
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("timed out after %v waiting for thumbnails of %v", timeout, assetIDs)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// restartableJar mimics iOS NSURLSession persistence across app restarts by discarding session-only cookies.
type restartableJar struct {
	mu         sync.Mutex
	inner      *cookiejar.Jar
	persistent map[string]bool
}

func newRestartableJar() *restartableJar {
	jar, _ := cookiejar.New(nil)
	return &restartableJar{
		inner:      jar,
		persistent: make(map[string]bool),
	}
}

func (j *restartableJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, c := range cookies {
		key := u.Host + "|" + c.Name
		if c.MaxAge < 0 {
			delete(j.persistent, key)
		} else if c.MaxAge > 0 || !c.Expires.IsZero() {
			j.persistent[key] = true
		} else {
			delete(j.persistent, key)
		}
	}
	j.inner.SetCookies(u, cookies)
}

func (j *restartableJar) Cookies(u *url.URL) []*http.Cookie {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.inner.Cookies(u)
}

func (j *restartableJar) KeepPersistentOnly(targetURL string) {
	u, err := url.Parse(targetURL)
	if err != nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	existing := j.inner.Cookies(u)
	fresh, _ := cookiejar.New(nil)
	var kept []*http.Cookie
	for _, c := range existing {
		if j.persistent[u.Host+"|"+c.Name] {
			kept = append(kept, c)
		}
	}
	fresh.SetCookies(u, kept)
	j.inner = fresh
}

// IOSClient replays the Immich v4.0.1 iOS client request lifecycle and validates responses against OpenAPI.
type IOSClient struct {
	BaseURL     string
	APIEndpoint string
	Client      *http.Client
	Validator   *OpenAPIValidator
	jar         *restartableJar
	AccessToken string
	UserID      string
	LastCookies []*http.Cookie
}

func NewIOSClient(baseURL string, validator *OpenAPIValidator) *IOSClient {
	jar := newRestartableJar()
	return &IOSClient{
		BaseURL:     strings.TrimRight(baseURL, "/"),
		APIEndpoint: "/api",
		jar:         jar,
		Client: &http.Client{
			Jar:     jar,
			Timeout: 30 * time.Second,
		},
		Validator: validator,
	}
}

func (c *IOSClient) SimulateAppRestart() {
	c.AccessToken = ""
	c.jar.KeepPersistentOnly(c.BaseURL + c.APIEndpoint)
}

func (c *IOSClient) Do(method, path string, body io.Reader, headers map[string]string) (*http.Response, []byte, error) {
	req, err := http.NewRequest(method, c.BaseURL+path, body)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("User-Agent", "Immich-iOS/4.0.1")
	if c.AccessToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.AccessToken)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.Client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp, nil, err
	}
	if setCookies := resp.Cookies(); len(setCookies) > 0 {
		c.LastCookies = setCookies
	}
	if c.Validator != nil {
		if err := c.Validator.ValidateResponse(method, path, resp.StatusCode, resp.Header.Get("Content-Type"), data); err != nil {
			return resp, data, err
		}
	}
	return resp, data, nil
}

func (c *IOSClient) DoJSON(method, path string, payload any, out any) (*http.Response, []byte, error) {
	var body io.Reader
	headers := map[string]string{}
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, nil, err
		}
		body = bytes.NewReader(encoded)
		headers["Content-Type"] = "application/json"
	}
	resp, data, err := c.Do(method, path, body, headers)
	if err != nil {
		return resp, data, err
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp, data, fmt.Errorf("decode %s %s response: %w (body: %s)", method, path, err, string(data))
		}
	}
	return resp, data, nil
}

func (c *IOSClient) Discover() (string, error) {
	var body struct {
		API struct {
			Endpoint string `json:"endpoint"`
		} `json:"api"`
	}
	resp, raw, err := c.DoJSON(http.MethodGet, "/.well-known/immich", nil, &body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("discover status %d: %s", resp.StatusCode, string(raw))
	}
	if body.API.Endpoint == "" {
		return "", fmt.Errorf("discover returned empty api.endpoint: %s", string(raw))
	}
	c.APIEndpoint = strings.TrimRight(body.API.Endpoint, "/")
	return c.APIEndpoint, nil
}

func (c *IOSClient) Login(email, password string) (map[string]any, error) {
	var out map[string]any
	resp, raw, err := c.DoJSON(http.MethodPost, c.APIEndpoint+"/auth/login", map[string]string{
		"email":    email,
		"password": password,
	}, &out)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("login status %d: %s", resp.StatusCode, string(raw))
	}
	tok, _ := out["accessToken"].(string)
	if tok == "" {
		return nil, fmt.Errorf("login response missing accessToken: %s", string(raw))
	}
	c.AccessToken = tok
	c.UserID, _ = out["userId"].(string)
	return out, nil
}

func (c *IOSClient) Logout() error {
	resp, raw, err := c.DoJSON(http.MethodPost, c.APIEndpoint+"/auth/logout", nil, nil)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("logout status %d: %s", resp.StatusCode, string(raw))
	}
	c.AccessToken = ""
	return nil
}

type CheckAssetItem struct {
	ID       string `json:"id"`
	Checksum string `json:"checksum"`
}

type CheckAssetResult struct {
	ID        string `json:"id"`
	Action    string `json:"action"`
	AssetID   string `json:"assetId,omitempty"`
	IsTrashed *bool  `json:"isTrashed,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

func (c *IOSClient) BulkUploadCheck(items []CheckAssetItem) ([]CheckAssetResult, error) {
	var out struct {
		Results []CheckAssetResult `json:"results"`
	}
	resp, raw, err := c.DoJSON(http.MethodPost, c.APIEndpoint+"/assets/bulk-upload-check", map[string]any{
		"assets": items,
	}, &out)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("bulk-upload-check status %d: %s", resp.StatusCode, string(raw))
	}
	return out.Results, nil
}

type UploadResult struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

func (c *IOSClient) UploadAsset(filename string, data []byte, fields map[string]string, checksum string) (int, UploadResult, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			return 0, UploadResult{}, err
		}
	}
	fw, err := mw.CreateFormFile("assetData", filename)
	if err != nil {
		return 0, UploadResult{}, err
	}
	if _, err := fw.Write(data); err != nil {
		return 0, UploadResult{}, err
	}
	if err := mw.Close(); err != nil {
		return 0, UploadResult{}, err
	}

	headers := map[string]string{"Content-Type": mw.FormDataContentType()}
	if checksum != "" {
		headers["x-immich-checksum"] = checksum
	}
	resp, raw, err := c.Do(http.MethodPost, c.APIEndpoint+"/assets", &buf, headers)
	if err != nil {
		return 0, UploadResult{}, err
	}
	var out UploadResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return resp.StatusCode, out, fmt.Errorf("decode upload response: %w (body: %s)", err, string(raw))
	}
	return resp.StatusCode, out, nil
}

func (c *IOSClient) DeleteAssets(ids []string, force bool) error {
	resp, raw, err := c.DoJSON(http.MethodDelete, c.APIEndpoint+"/assets", map[string]any{
		"ids":   ids,
		"force": force,
	}, nil)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("delete assets status %d: %s", resp.StatusCode, string(raw))
	}
	return nil
}

func (c *IOSClient) RestoreTrash() (int, error) {
	var out struct {
		Count int `json:"count"`
	}
	resp, raw, err := c.DoJSON(http.MethodPost, c.APIEndpoint+"/trash/restore", nil, &out)
	if err != nil {
		return 0, err
	}
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("restore trash status %d: %s", resp.StatusCode, string(raw))
	}
	return out.Count, nil
}

func (c *IOSClient) RestoreTrashAssets(ids []string) (int, error) {
	var out struct {
		Count int `json:"count"`
	}
	resp, raw, err := c.DoJSON(http.MethodPost, c.APIEndpoint+"/trash/restore/assets", map[string]any{
		"ids": ids,
	}, &out)
	if err != nil {
		return 0, err
	}
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("restore trash assets status %d: %s", resp.StatusCode, string(raw))
	}
	return out.Count, nil
}

func (c *IOSClient) EmptyTrash() (int, error) {
	var out struct {
		Count int `json:"count"`
	}
	resp, raw, err := c.DoJSON(http.MethodPost, c.APIEndpoint+"/trash/empty", nil, &out)
	if err != nil {
		return 0, err
	}
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("empty trash status %d: %s", resp.StatusCode, string(raw))
	}
	return out.Count, nil
}

type SyncEvent struct {
	Type string         `json:"type"`
	Data map[string]any `json:"data"`
	Ack  string         `json:"ack"`
}

func (c *IOSClient) SyncStream(reset bool, types []string) ([]SyncEvent, error) {
	resp, raw, err := c.DoJSON(http.MethodPost, c.APIEndpoint+"/sync/stream", map[string]any{
		"reset": reset,
		"types": types,
	}, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("sync/stream status %d: %s", resp.StatusCode, string(raw))
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/jsonl" {
		return nil, fmt.Errorf("sync/stream unexpected Content-Type %q", ct)
	}
	var events []SyncEvent
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev SyncEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			return nil, fmt.Errorf("decode sync line %q: %w", line, err)
		}
		if ev.Ack == "" {
			return nil, fmt.Errorf("sync line missing non-empty ack: %s", line)
		}
		events = append(events, ev)
	}
	return events, scanner.Err()
}

type SyncAckItem struct {
	Ack  string `json:"ack"`
	Type string `json:"type"`
}

func (c *IOSClient) GetSyncAck() ([]SyncAckItem, error) {
	var items []SyncAckItem
	resp, raw, err := c.DoJSON(http.MethodGet, c.APIEndpoint+"/sync/ack", nil, &items)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET sync/ack status %d: %s", resp.StatusCode, string(raw))
	}
	return items, nil
}

func (c *IOSClient) PostSyncAck(acks []string) error {
	resp, raw, err := c.DoJSON(http.MethodPost, c.APIEndpoint+"/sync/ack", map[string]any{
		"acks": acks,
	}, nil)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("POST sync/ack status %d: %s", resp.StatusCode, string(raw))
	}
	return nil
}

func (c *IOSClient) DeleteSyncAck(types []string) error {
	var payload any
	if len(types) > 0 {
		payload = map[string]any{"types": types}
	}
	resp, raw, err := c.DoJSON(http.MethodDelete, c.APIEndpoint+"/sync/ack", payload, nil)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("DELETE sync/ack status %d: %s", resp.StatusCode, string(raw))
	}
	return nil
}

// BatchLastAcksByType mirrors Immich iOS _processBatch: acks the last event of each contiguous type batch.
func BatchLastAcksByType(events []SyncEvent) []string {
	var out []string
	for i := 0; i < len(events); {
		j := i + 1
		for j < len(events) && events[j].Type == events[i].Type {
			j++
		}
		out = append(out, events[j-1].Ack)
		i = j
	}
	return out
}

type DownloadArchiveInfo struct {
	AssetIDs []string `json:"assetIds"`
	Size     int64    `json:"size"`
}

type DownloadInfoResponse struct {
	Archives  []DownloadArchiveInfo `json:"archives"`
	TotalSize int64                 `json:"totalSize"`
}

func (c *IOSClient) DownloadInfo(payload map[string]any) (DownloadInfoResponse, error) {
	var out DownloadInfoResponse
	resp, raw, err := c.DoJSON(http.MethodPost, c.APIEndpoint+"/download/info", payload, &out)
	if err != nil {
		return out, err
	}
	if resp.StatusCode != http.StatusCreated {
		return out, fmt.Errorf("download/info status %d: %s", resp.StatusCode, string(raw))
	}
	return out, nil
}

func (c *IOSClient) DownloadArchive(assetIDs []string, archiveName string) (*http.Response, []byte, error) {
	payload := map[string]any{"assetIds": assetIDs}
	if archiveName != "" {
		payload["archiveName"] = archiveName
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, err
	}
	return c.Do(http.MethodPost, c.APIEndpoint+"/download/archive", bytes.NewReader(encoded), map[string]string{
		"Content-Type": "application/json",
	})
}
