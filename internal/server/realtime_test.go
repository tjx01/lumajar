package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
)

type testSocketClient struct {
	t       *testing.T
	conn    *websocket.Conn
	open    map[string]any
	ack     map[string]any
	packets chan string
	done    chan error
}

func wsURL(baseHTTP, path string) string {
	return "ws" + strings.TrimPrefix(baseHTTP, "http") + path
}

func dialRawWS(t *testing.T, url string, hdr http.Header) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: hdr})
}

func readWSText(t *testing.T, conn *websocket.Conn, timeout time.Duration) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_, data, err := conn.Read(ctx)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func connectSocketIO(t *testing.T, baseURL, path string, hdr http.Header, connectPacket string) *testSocketClient {
	t.Helper()
	conn, resp, err := dialRawWS(t, wsURL(baseURL, path), hdr)
	if err != nil {
		t.Fatalf("dial %s: err=%v resp=%v", path, err, resp)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })

	openRaw, err := readWSText(t, conn, 5*time.Second)
	if err != nil {
		t.Fatalf("read open packet: %v", err)
	}
	if !strings.HasPrefix(openRaw, "0{") {
		t.Fatalf("expected Engine.IO open packet, got %q", openRaw)
	}
	var open map[string]any
	if err := json.Unmarshal([]byte(openRaw[1:]), &open); err != nil {
		t.Fatalf("decode open packet %q: %v", openRaw, err)
	}
	assertKeys(t, "EngineIOOpen", open, "sid", "upgrades", "pingInterval", "pingTimeout", "maxPayload")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, []byte(connectPacket)); err != nil {
		t.Fatalf("write connect packet %q: %v", connectPacket, err)
	}

	ackRaw, err := readWSText(t, conn, 5*time.Second)
	if err != nil {
		t.Fatalf("read connect ack: %v", err)
	}
	if !strings.HasPrefix(ackRaw, "40{") {
		t.Fatalf("expected Socket.IO connect ack, got %q", ackRaw)
	}
	var ack map[string]any
	if err := json.Unmarshal([]byte(ackRaw[2:]), &ack); err != nil {
		t.Fatalf("decode connect ack %q: %v", ackRaw, err)
	}
	if sid, _ := ack["sid"].(string); sid == "" {
		t.Fatalf("expected non-empty Socket.IO sid, got %v", ack)
	}

	c := &testSocketClient{
		t:       t,
		conn:    conn,
		open:    open,
		ack:     ack,
		packets: make(chan string, 64),
		done:    make(chan error, 1),
	}
	go func() {
		for {
			_, data, err := conn.Read(context.Background())
			if err != nil {
				c.done <- err
				close(c.packets)
				return
			}
			c.packets <- string(data)
		}
	}()
	return c
}

func (c *testSocketClient) readPacket(timeout time.Duration) (string, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case pkt, ok := <-c.packets:
		if !ok {
			return "", <-c.done
		}
		return pkt, nil
	case <-timer.C:
		return "", context.DeadlineExceeded
	}
}

const wsWait = 5 * time.Second

func (c *testSocketClient) waitClosed(timeout time.Duration) {
	c.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			c.t.Fatalf("expected WebSocket connection to be closed")
		}
		timer := time.NewTimer(rem)
		select {
		case _, ok := <-c.packets:
			timer.Stop()
			if !ok {
				return
			}
		case <-timer.C:
			c.t.Fatalf("expected WebSocket connection to be closed")
		}
	}
}

func (c *testSocketClient) nextEvent(timeout time.Duration) (string, json.RawMessage) {
	c.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			c.t.Fatalf("timed out waiting for Socket.IO event")
		}
		pkt, err := c.readPacket(rem)
		if err != nil {
			c.t.Fatalf("read event packet: %v", err)
		}
		if pkt == "2" {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			_ = c.conn.Write(ctx, websocket.MessageText, []byte("3"))
			cancel()
			continue
		}
		if !strings.HasPrefix(pkt, "42[") {
			c.t.Fatalf("unexpected packet %q while waiting for event", pkt)
		}
		var arr []json.RawMessage
		if err := json.Unmarshal([]byte(pkt[2:]), &arr); err != nil || len(arr) != 2 {
			c.t.Fatalf("malformed event packet %q: %v", pkt, err)
		}
		var name string
		if err := json.Unmarshal(arr[0], &name); err != nil {
			c.t.Fatalf("malformed event name in %q: %v", pkt, err)
		}
		return name, arr[1]
	}
}

func (c *testSocketClient) expectEvent(want string, timeout time.Duration) json.RawMessage {
	c.t.Helper()
	name, data := c.nextEvent(timeout)
	if name != want {
		c.t.Fatalf("expected event %q, got %q (data=%s)", want, name, string(data))
	}
	return data
}

func (c *testSocketClient) expectNoEvent(wait time.Duration) {
	c.t.Helper()
	deadline := time.Now().Add(wait)
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			return
		}
		pkt, err := c.readPacket(rem)
		if err == context.DeadlineExceeded {
			return
		}
		if err != nil {
			c.t.Fatalf("unexpected socket close while expecting no event: %v", err)
		}
		if pkt == "2" {
			continue
		}
		c.t.Fatalf("expected no event, got packet %q", pkt)
	}
}

func loginSession(t *testing.T, h http.Handler, email, password string) (token, sessionID string) {
	t.Helper()
	rr := doJSON(t, h, http.MethodPost, "/api/auth/login", "127.0.0.1:1234", map[string]string{
		"email": email, "password": password,
	}, nil)
	if rr.Code != http.StatusCreated {
		t.Fatalf("login %s: got %d %s", email, rr.Code, rr.Body.String())
	}
	token = decodeMap(t, rr)["accessToken"].(string)

	listRR := doJSON(t, h, http.MethodGet, "/api/sessions", "", nil, map[string]string{
		"Authorization": "Bearer " + token,
	})
	if listRR.Code != http.StatusOK {
		t.Fatalf("list sessions: got %d %s", listRR.Code, listRR.Body.String())
	}
	var sessions []map[string]any
	if err := json.Unmarshal(listRR.Body.Bytes(), &sessions); err != nil {
		t.Fatalf("decode sessions: %v", err)
	}
	for _, s := range sessions {
		if cur, _ := s["current"].(bool); cur {
			return token, s["id"].(string)
		}
	}
	t.Fatalf("current session not found in %v", sessions)
	return "", ""
}

func makeTestJPEG(t *testing.T, seed byte) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 32, 24))
	for y := 0; y < 24; y++ {
		for x := 0; x < 32; x++ {
			img.Set(x, y, color.RGBA{R: seed + byte(x), G: byte(y), B: 120, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func uploadTestPhoto(t *testing.T, h http.Handler, token, filename string, data []byte) string {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("fileCreatedAt", "2026-12-22T10:00:00Z")
	_ = mw.WriteField("fileModifiedAt", "2026-12-22T10:00:00Z")
	_ = mw.WriteField("filename", filename)
	part, err := mw.CreateFormFile("assetData", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/assets", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("upload %s: got %d %s", filename, rr.Code, rr.Body.String())
	}
	return decodeMap(t, rr)["id"].(string)
}

func TestSocketIOHandshakeAndAuth(t *testing.T) {
	srv, store, cfg, _ := newTestEnv(t, nil)
	seedAdmin(t, store, "alice@example.com", "Pass1234!")
	token, _ := loginSession(t, srv.Handler(), "alice@example.com", "Pass1234!")

	apiKeyRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys", "", map[string]any{
		"name":        "ws-key",
		"permissions": []string{"asset.read"},
	}, map[string]string{"Authorization": "Bearer " + token})
	if apiKeyRR.Code != http.StatusCreated {
		t.Fatalf("create api key: got %d %s", apiKeyRR.Code, apiKeyRR.Body.String())
	}
	apiKey := decodeMap(t, apiKeyRR)["secret"].(string)

	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()

	// Unsupported Engine.IO version / transport rejected with 400.
	for _, path := range []string{
		"/api/socket.io/?EIO=3&transport=websocket",
		"/api/socket.io/?EIO=4&transport=polling",
	} {
		_, resp, err := dialRawWS(t, wsURL(hs.URL, path), nil)
		if err == nil || resp == nil || resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s expected 400, got err=%v resp=%v", path, err, resp)
		}
	}

	// Invalid handshake credentials rejected with HTTP 401.
	badHeaders := []http.Header{
		{"Authorization": {"Bearer invalid-tok"}},
		{"Cookie": {"immich_access_token=invalid-tok"}},
		{"x-immich-user-token": {"invalid-tok"}},
		{"x-api-key": {"invalid-key"}},
	}
	for _, hdr := range badHeaders {
		_, resp, err := dialRawWS(t, wsURL(hs.URL, "/api/socket.io/?EIO=4&transport=websocket"), hdr)
		if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("hdr %v expected 401, got err=%v resp=%v", hdr, err, resp)
		}
	}

	// No handshake credential + empty or invalid 40 auth packet returns 44{"message":"unauthorized"} and closes.
	for _, pkt := range []string{"40", `40{"token":"bad-token"}`, `40{bad-json`} {
		conn, _, err := dialRawWS(t, wsURL(hs.URL, "/api/socket.io/?EIO=4&transport=websocket"), nil)
		if err != nil {
			t.Fatalf("dial without auth: %v", err)
		}
		_, err = readWSText(t, conn, time.Second)
		if err != nil {
			t.Fatalf("read open: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = conn.Write(ctx, websocket.MessageText, []byte(pkt))
		cancel()

		rej, err := readWSText(t, conn, time.Second)
		if err != nil {
			t.Fatalf("pkt %q expected 44 rejection, got err=%v", pkt, err)
		}
		if rej != `44{"message":"unauthorized"}` {
			t.Fatalf("pkt %q expected 44 unauthorized, got %q", pkt, rej)
		}
		if _, err := readWSText(t, conn, time.Second); err == nil {
			t.Fatalf("pkt %q expected connection closed after 44", pkt)
		}
		_ = conn.CloseNow()
	}

	// Valid connections via all 4 HTTP credentials + 40{token:...} + both /api/socket.io/ and /api/socket.io paths.
	cases := []struct {
		name   string
		path   string
		hdr    http.Header
		conPkt string
	}{
		{"bearer", "/api/socket.io/?EIO=4&transport=websocket", http.Header{"Authorization": {"Bearer " + token}}, "40"},
		{"cookie", "/api/socket.io?EIO=4&transport=websocket", http.Header{"Cookie": {"immich_access_token=" + token}}, "40"},
		{"user-token", "/api/socket.io/?EIO=4&transport=websocket", http.Header{"x-immich-user-token": {token}}, "40"},
		{"api-key", "/api/socket.io/?EIO=4&transport=websocket", http.Header{"x-api-key": {apiKey}}, "40"},
		{"connect-auth", "/api/socket.io/?EIO=4&transport=websocket", nil, `40{"token":"` + token + `"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := connectSocketIO(t, hs.URL, tc.path, tc.hdr, tc.conPkt)
			_ = c.conn.Close(websocket.StatusNormalClosure, "bye")
		})
	}

	// Ensure /api/socket.io/ never writes to unknown-api.log.
	logPath := filepath.Join(filepath.Dir(cfg.DataDir), "logs", "unknown-api.log")
	if raw, err := os.ReadFile(logPath); err == nil && strings.Contains(string(raw), "socket.io") {
		t.Fatalf("expected no socket.io entries in unknown-api.log, got:\n%s", string(raw))
	}
}

func TestSocketIORevokedBetweenHandshakeAndConnect(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	seedAdmin(t, store, "alice@example.com", "Pass1234!")
	adminTok, _ := loginSession(t, srv.Handler(), "alice@example.com", "Pass1234!")
	victimTok, victimSID := loginSession(t, srv.Handler(), "alice@example.com", "Pass1234!")

	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()

	// Complete HTTP handshake with a valid session token, before sending Socket.IO 40.
	conn, _, err := dialRawWS(t, wsURL(hs.URL, "/api/socket.io/?EIO=4&transport=websocket"),
		http.Header{"Authorization": {"Bearer " + victimTok}})
	if err != nil {
		t.Fatalf("dial victim: %v", err)
	}
	defer conn.CloseNow()

	openRaw, err := readWSText(t, conn, 5*time.Second)
	if err != nil || !strings.HasPrefix(openRaw, "0{") {
		t.Fatalf("expected Engine.IO open packet, got %q (err=%v)", openRaw, err)
	}

	// Revoke the session before the client sends 40.
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/sessions/"+victimSID, "", nil, map[string]string{
		"Authorization": "Bearer " + adminTok,
	}); rr.Code != http.StatusNoContent {
		t.Fatalf("delete victim session: got %d %s", rr.Code, rr.Body.String())
	}

	// Now send 40: server must reject with 44{"message":"unauthorized"} and close the socket.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, []byte("40")); err != nil {
		t.Fatalf("write 40: %v", err)
	}
	rej, err := readWSText(t, conn, 5*time.Second)
	if err != nil {
		t.Fatalf("expected 44 rejection, got err=%v", err)
	}
	if rej != `44{"message":"unauthorized"}` {
		t.Fatalf("expected 44 unauthorized, got %q", rej)
	}
	if _, err := readWSText(t, conn, 5*time.Second); err == nil {
		t.Fatal("expected connection to be closed after 44 rejection")
	}
}

func TestSocketIOHeartbeatAndTimeout(t *testing.T) {
	tmp := t.TempDir()
	cfg := defaultTestConfig(tmp)
	if err := os.MkdirAll(cfg.StorageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	srv, err := New(cfg, store, Options{
		LogsDir:      filepath.Join(tmp, "logs"),
		PingInterval: 100 * time.Millisecond,
		PingTimeout:  150 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	seedAdmin(t, store, "hb@example.com", "Pass1234!")
	token, _ := loginSession(t, srv.Handler(), "hb@example.com", "Pass1234!")

	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()

	// Alive client responds to ping ("2") with pong ("3") and stays connected.
	alive := connectSocketIO(t, hs.URL, "/api/socket.io/?EIO=4&transport=websocket",
		http.Header{"Authorization": {"Bearer " + token}}, "40")
	if alive.open["pingInterval"] != float64(100) || alive.open["pingTimeout"] != float64(150) {
		t.Fatalf("expected custom ping timings 100/150, got %v", alive.open)
	}
	for i := 0; i < 3; i++ {
		pkt, err := alive.readPacket(time.Second)
		if err != nil {
			t.Fatalf("ping %d read failed: %v", i, err)
		}
		if pkt != "2" {
			t.Fatalf("expected ping '2', got %q", pkt)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		if err := alive.conn.Write(ctx, websocket.MessageText, []byte("3")); err != nil {
			cancel()
			t.Fatalf("pong %d write failed: %v", i, err)
		}
		cancel()
	}

	// Silent client ignores ping ("2") and is disconnected by pingTimeout.
	silent := connectSocketIO(t, hs.URL, "/api/socket.io/?EIO=4&transport=websocket",
		http.Header{"Authorization": {"Bearer " + token}}, "40")
	pkt, err := silent.readPacket(time.Second)
	if err != nil || pkt != "2" {
		t.Fatalf("silent expected ping '2', got %q (err=%v)", pkt, err)
	}
	silent.waitClosed(time.Second)
}

func TestSocketIOEventBroadcastAndSessionKick(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	seedAdmin(t, store, "alice@example.com", "Pass1234!")
	bobHash, err := HashPassword("Pass1234!")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateUser(context.Background(), "bob@example.com", "Bob", bobHash, false); err != nil {
		t.Fatal(err)
	}

	aliceTok1, _ := loginSession(t, srv.Handler(), "alice@example.com", "Pass1234!")
	aliceTok2, aliceSid2 := loginSession(t, srv.Handler(), "alice@example.com", "Pass1234!")
	bobTok, _ := loginSession(t, srv.Handler(), "bob@example.com", "Pass1234!")

	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()

	a1 := connectSocketIO(t, hs.URL, "/api/socket.io/?EIO=4&transport=websocket",
		http.Header{"Authorization": {"Bearer " + aliceTok1}}, "40")
	a2 := connectSocketIO(t, hs.URL, "/api/socket.io/?EIO=4&transport=websocket",
		http.Header{"Authorization": {"Bearer " + aliceTok2}}, "40")
	b1 := connectSocketIO(t, hs.URL, "/api/socket.io/?EIO=4&transport=websocket",
		http.Header{"Authorization": {"Bearer " + bobTok}}, "40")

	aliceAuth := map[string]string{"Authorization": "Bearer " + aliceTok1}

	// Upload asset -> on_upload_success + AssetUploadReadyV2 to Alice only.
	assetID1 := uploadTestPhoto(t, srv.Handler(), aliceTok1, "one.jpg", makeTestJPEG(t, 1))
	for _, c := range []*testSocketClient{a1, a2} {
		rawUp := c.expectEvent("on_upload_success", wsWait)
		var up map[string]any
		if err := json.Unmarshal(rawUp, &up); err != nil {
			t.Fatal(err)
		}
		if up["id"] != assetID1 {
			t.Fatalf("on_upload_success expected id %s, got %v", assetID1, up["id"])
		}
		rawReady := c.expectEvent("AssetUploadReadyV2", wsWait)
		var ready map[string]any
		if err := json.Unmarshal(rawReady, &ready); err != nil {
			t.Fatal(err)
		}
		assertKeys(t, "AssetUploadReadyV2", ready, "asset", "exif")
		if ready["asset"].(map[string]any)["id"] != assetID1 {
			t.Fatalf("AssetUploadReadyV2 asset id mismatch: %v", ready)
		}
	}
	b1.expectNoEvent(80 * time.Millisecond)

	// Single PATCH /api/assets/{id} -> on_asset_update.
	if rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/assets/"+assetID1, "", map[string]any{
		"isFavorite": true,
	}, aliceAuth); rr.Code != http.StatusOK {
		t.Fatalf("patch asset: got %d %s", rr.Code, rr.Body.String())
	}
	var upd map[string]any
	if err := json.Unmarshal(a1.expectEvent("on_asset_update", wsWait), &upd); err != nil {
		t.Fatal(err)
	}
	if upd["id"] != assetID1 || upd["isFavorite"] != true {
		t.Fatalf("unexpected on_asset_update: %v", upd)
	}
	_ = a2.expectEvent("on_asset_update", wsWait)

	// Batch PATCH /api/assets exceeding cap does not flood on_asset_update.
	manyIDs := make([]string, 51)
	manyIDs[0] = assetID1
	for i := 1; i < len(manyIDs); i++ {
		manyIDs[i] = fmt.Sprintf("missing-id-%d", i)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/assets", "", map[string]any{
		"ids":        manyIDs,
		"isFavorite": false,
	}, aliceAuth); rr.Code != http.StatusNoContent {
		t.Fatalf("bulk patch asset: got %d %s", rr.Code, rr.Body.String())
	}
	a1.expectNoEvent(80 * time.Millisecond)

	// Small batch PATCH /api/assets emits on_asset_update.
	if rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/assets", "", map[string]any{
		"ids":        []string{assetID1},
		"isFavorite": true,
	}, aliceAuth); rr.Code != http.StatusNoContent {
		t.Fatalf("small bulk patch asset: got %d %s", rr.Code, rr.Body.String())
	}
	_ = a1.expectEvent("on_asset_update", wsWait)
	_ = a2.expectEvent("on_asset_update", wsWait)

	// Album create, update, add asset, remove asset, delete -> on_album_update.
	albRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/albums", "", map[string]any{
		"albumName": "Trip",
	}, aliceAuth)
	if albRR.Code != http.StatusCreated {
		t.Fatalf("create album: got %d %s", albRR.Code, albRR.Body.String())
	}
	albumID := decodeMap(t, albRR)["id"].(string)
	expectAlbumUpdate := func() {
		t.Helper()
		var got string
		if err := json.Unmarshal(a1.expectEvent("on_album_update", wsWait), &got); err != nil {
			t.Fatal(err)
		}
		if got != albumID {
			t.Fatalf("on_album_update expected %s, got %s", albumID, got)
		}
		_ = a2.expectEvent("on_album_update", wsWait)
	}
	expectAlbumUpdate()

	if rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/albums/"+albumID, "", map[string]any{
		"albumName": "Trip 2",
	}, aliceAuth); rr.Code != http.StatusOK {
		t.Fatalf("update album: got %d %s", rr.Code, rr.Body.String())
	}
	expectAlbumUpdate()

	if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/albums/"+albumID+"/assets", "", map[string]any{
		"ids": []string{assetID1},
	}, aliceAuth); rr.Code != http.StatusOK {
		t.Fatalf("add album asset: got %d %s", rr.Code, rr.Body.String())
	}
	expectAlbumUpdate()

	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/albums/"+albumID+"/assets", "", map[string]any{
		"ids": []string{assetID1},
	}, aliceAuth); rr.Code != http.StatusOK {
		t.Fatalf("remove album asset: got %d %s", rr.Code, rr.Body.String())
	}
	expectAlbumUpdate()

	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/albums/"+albumID, "", nil, aliceAuth); rr.Code != http.StatusNoContent {
		t.Fatalf("delete album: got %d %s", rr.Code, rr.Body.String())
	}
	expectAlbumUpdate()

	// Trash -> on_asset_trash.
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{
		"ids":   []string{assetID1},
		"force": false,
	}, aliceAuth); rr.Code != http.StatusNoContent {
		t.Fatalf("trash asset: got %d %s", rr.Code, rr.Body.String())
	}
	var trashed []string
	if err := json.Unmarshal(a1.expectEvent("on_asset_trash", wsWait), &trashed); err != nil {
		t.Fatal(err)
	}
	if len(trashed) != 1 || trashed[0] != assetID1 {
		t.Fatalf("unexpected on_asset_trash: %v", trashed)
	}
	_ = a2.expectEvent("on_asset_trash", wsWait)

	// Restore -> on_asset_restore.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/trash/restore/assets", "", map[string]any{
		"ids": []string{assetID1},
	}, aliceAuth); rr.Code != http.StatusOK {
		t.Fatalf("restore asset: got %d %s", rr.Code, rr.Body.String())
	}
	var restored []string
	if err := json.Unmarshal(a1.expectEvent("on_asset_restore", wsWait), &restored); err != nil {
		t.Fatal(err)
	}
	if len(restored) != 1 || restored[0] != assetID1 {
		t.Fatalf("unexpected on_asset_restore: %v", restored)
	}
	_ = a2.expectEvent("on_asset_restore", wsWait)

	// Trash again then empty trash -> on_asset_delete.
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{
		"ids":   []string{assetID1},
		"force": false,
	}, aliceAuth); rr.Code != http.StatusNoContent {
		t.Fatalf("trash asset again: got %d", rr.Code)
	}
	_ = a1.expectEvent("on_asset_trash", wsWait)
	_ = a2.expectEvent("on_asset_trash", wsWait)

	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/trash/empty", "", nil, aliceAuth); rr.Code != http.StatusOK {
		t.Fatalf("empty trash: got %d %s", rr.Code, rr.Body.String())
	}
	var deletedID string
	if err := json.Unmarshal(a1.expectEvent("on_asset_delete", wsWait), &deletedID); err != nil {
		t.Fatal(err)
	}
	if deletedID != assetID1 {
		t.Fatalf("unexpected on_asset_delete: %q", deletedID)
	}
	_ = a2.expectEvent("on_asset_delete", wsWait)

	// Force delete -> on_asset_delete.
	assetID2 := uploadTestPhoto(t, srv.Handler(), aliceTok1, "two.jpg", makeTestJPEG(t, 2))
	_ = a1.expectEvent("on_upload_success", wsWait)
	_ = a1.expectEvent("AssetUploadReadyV2", wsWait)
	_ = a2.expectEvent("on_upload_success", wsWait)
	_ = a2.expectEvent("AssetUploadReadyV2", wsWait)

	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{
		"ids":   []string{assetID2},
		"force": true,
	}, aliceAuth); rr.Code != http.StatusNoContent {
		t.Fatalf("force delete: got %d", rr.Code)
	}
	var forcedID string
	if err := json.Unmarshal(a1.expectEvent("on_asset_delete", wsWait), &forcedID); err != nil {
		t.Fatal(err)
	}
	if forcedID != assetID2 {
		t.Fatalf("unexpected force on_asset_delete: %q", forcedID)
	}
	_ = a2.expectEvent("on_asset_delete", wsWait)

	// Bob received zero events throughout.
	b1.expectNoEvent(80 * time.Millisecond)

	// Revoke session 2 -> on_session_delete + disconnect for a2 only.
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/sessions/"+aliceSid2, "", nil, aliceAuth); rr.Code != http.StatusNoContent {
		t.Fatalf("delete session 2: got %d %s", rr.Code, rr.Body.String())
	}
	var kickedID string
	if err := json.Unmarshal(a2.expectEvent("on_session_delete", wsWait), &kickedID); err != nil {
		t.Fatal(err)
	}
	if kickedID != aliceSid2 {
		t.Fatalf("expected kicked session %s, got %s", aliceSid2, kickedID)
	}
	a2.waitClosed(wsWait)

	// Change password with invalidateSessions -> kicks session 3, keeps session 1 alive.
	aliceTok3, aliceSid3 := loginSession(t, srv.Handler(), "alice@example.com", "Pass1234!")
	a3 := connectSocketIO(t, hs.URL, "/api/socket.io/?EIO=4&transport=websocket",
		http.Header{"Authorization": {"Bearer " + aliceTok3}}, "40")

	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/change-password", "", map[string]any{
		"password":           "Pass1234!",
		"newPassword":        "NewPass5678!",
		"invalidateSessions": true,
	}, aliceAuth); rr.Code != http.StatusOK {
		t.Fatalf("change password: got %d %s", rr.Code, rr.Body.String())
	}
	if err := json.Unmarshal(a3.expectEvent("on_session_delete", wsWait), &kickedID); err != nil {
		t.Fatal(err)
	}
	if kickedID != aliceSid3 {
		t.Fatalf("expected invalidated session %s, got %s", aliceSid3, kickedID)
	}
	a3.waitClosed(wsWait)

	// DELETE /api/sessions (revoke other sessions) -> kicks session 4, keeps session 1 alive.
	aliceTok4, aliceSid4 := loginSession(t, srv.Handler(), "alice@example.com", "NewPass5678!")
	a4 := connectSocketIO(t, hs.URL, "/api/socket.io/?EIO=4&transport=websocket",
		http.Header{"Authorization": {"Bearer " + aliceTok4}}, "40")

	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/sessions", "", nil, aliceAuth); rr.Code != http.StatusNoContent {
		t.Fatalf("delete other sessions: got %d %s", rr.Code, rr.Body.String())
	}
	if err := json.Unmarshal(a4.expectEvent("on_session_delete", wsWait), &kickedID); err != nil {
		t.Fatal(err)
	}
	if kickedID != aliceSid4 {
		t.Fatalf("expected other session %s kicked, got %s", aliceSid4, kickedID)
	}
	a4.waitClosed(wsWait)

	// Session 1 remained connected through all kicks.
	a1.expectNoEvent(60 * time.Millisecond)

	// Server.Close disconnects remaining active sockets cleanly.
	srv.Close()
	a1.waitClosed(wsWait)
	b1.waitClosed(wsWait)
}

func defaultTestConfig(tmp string) config.Config {
	return config.Config{
		Listen:             ":0",
		DataDir:            filepath.Join(tmp, "data"),
		StorageDir:         filepath.Join(tmp, "library"),
		ServerVersion:      "4.0.1",
		ServerPrerelease:   nil,
		ServerFeatureLevel: 1,
		CaptureUnknownAPI:  true,
		TrustedProxies:     []string{"127.0.0.1", "::1"},
	}
}
