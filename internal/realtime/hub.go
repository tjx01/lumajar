package realtime

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	DefaultPingInterval = 25 * time.Second
	DefaultPingTimeout  = 20 * time.Second
	maxPayloadBytes     = 1 << 20 // 1 MiB Engine.IO maxPayload
	maxAuthWait         = 10 * time.Second
	clientSendBufSize   = 64
	defaultWriteTimeout = 5 * time.Second
)

var (
	ErrUnauthorized = errors.New("unauthorized")

	packetPing         = []byte("2")
	packetPong         = []byte("3")
	packetUnauthorized = []byte(`44{"message":"unauthorized"}`)
)

// AuthPrincipal identifies an authenticated Socket.IO client.
// SessionID is empty for API-key connections.
type AuthPrincipal struct {
	UserID    string
	SessionID string
}

type Options struct {
	PingInterval time.Duration
	PingTimeout  time.Duration
	// Authenticate inspects the HTTP upgrade request. Return credPresent=false when no
	// HTTP credential is attached so the client may authenticate via Socket.IO 40{token:...}.
	Authenticate func(ctx context.Context, r *http.Request) (principal AuthPrincipal, credPresent bool, err error)
	// AuthToken validates a token supplied inside a Socket.IO 40{"token":"..."} connect packet.
	AuthToken func(ctx context.Context, token string) (AuthPrincipal, error)
	// SessionActive re-verifies that a session ID still exists before admitting a client into rooms.
	SessionActive func(ctx context.Context, sessionID string) (bool, error)
}

type outboundMsg struct {
	data        []byte
	closeAfter  bool
	closeReason string
}

type client struct {
	conn     *websocket.Conn
	ctx      context.Context
	cancel   context.CancelFunc
	send     chan outboundMsg
	pongCh   chan struct{}
	authDone chan struct{}
	authOnce sync.Once

	principal AuthPrincipal
	joined    bool
	// sessionID tracks the session registered in h.bySession (including pre-join handshake auth).
	sessionID string
	kicked    bool
}

func (c *client) markAuthDone() {
	c.authOnce.Do(func() { close(c.authDone) })
}

func (c *client) enqueue(msg outboundMsg) bool {
	select {
	case c.send <- msg:
		return true
	case <-c.ctx.Done():
		return false
	default:
		return false
	}
}

// Hub implements a minimal Engine.IO v4 + Socket.IO v4 WebSocket server for the default "/" namespace.
type Hub struct {
	pingInterval time.Duration
	pingTimeout  time.Duration
	authWait     time.Duration
	writeTimeout time.Duration
	opts         Options

	mu        sync.RWMutex
	closed    bool
	conns     map[*client]struct{}
	byUser    map[string]map[*client]struct{}
	bySession map[string]map[*client]struct{}
	wg        sync.WaitGroup
}

func NewHub(opts Options) *Hub {
	pi := opts.PingInterval
	if pi <= 0 {
		pi = DefaultPingInterval
	}
	pt := opts.PingTimeout
	if pt <= 0 {
		pt = DefaultPingTimeout
	}
	aw := pt
	if aw > maxAuthWait {
		aw = maxAuthWait
	}
	wt := defaultWriteTimeout
	if pt < wt {
		wt = pt
	}
	return &Hub{
		pingInterval: pi,
		pingTimeout:  pt,
		authWait:     aw,
		writeTimeout: wt,
		opts:         opts,
		conns:        make(map[*client]struct{}),
		byUser:       make(map[string]map[*client]struct{}),
		bySession:    make(map[string]map[*client]struct{}),
	}
}

func (h *Hub) HasUser(userID string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.byUser[userID]) > 0
}

func (h *Hub) EmitToUser(userID, event string, payload any) {
	if !h.HasUser(userID) {
		return
	}
	frame, err := encodeEvent(event, payload)
	if err != nil {
		return
	}
	msg := outboundMsg{data: frame}

	h.mu.RLock()
	defer h.mu.RUnlock()
	for c := range h.byUser[userID] {
		c.enqueue(msg)
	}
}

// KickSession sends event/payload to every active connection belonging to sessionID,
// removes them from all rooms, and closes their sockets after flushing the frame.
func (h *Hub) KickSession(sessionID, event string, payload any) {
	if sessionID == "" {
		return
	}
	h.mu.Lock()
	room := h.bySession[sessionID]
	if len(room) == 0 {
		h.mu.Unlock()
		return
	}
	targets := make([]*client, 0, len(room))
	for c := range room {
		wasJoined := c.joined
		c.kicked = true
		h.removeFromRoomsLocked(c)
		if wasJoined {
			targets = append(targets, c)
		}
	}
	h.mu.Unlock()

	var msg outboundMsg
	if frame, err := encodeEvent(event, payload); err == nil {
		msg = outboundMsg{data: frame, closeAfter: true, closeReason: "session deleted"}
	}
	for _, c := range targets {
		if len(msg.data) == 0 || !c.enqueue(msg) {
			c.cancel()
			_ = c.conn.Close(websocket.StatusNormalClosure, "session deleted")
		}
	}
}

// Close closes every active WebSocket connection and waits for all goroutines to exit.
func (h *Hub) Close() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		h.wg.Wait()
		return
	}
	h.closed = true
	targets := make([]*client, 0, len(h.conns))
	for c := range h.conns {
		targets = append(targets, c)
		h.removeFromRoomsLocked(c)
		delete(h.conns, c)
	}
	h.mu.Unlock()

	for _, c := range targets {
		c.cancel()
		_ = c.conn.Close(websocket.StatusGoingAway, "server shutting down")
	}
	h.wg.Wait()
}

func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.RLock()
	closed := h.closed
	h.mu.RUnlock()
	if closed {
		http.Error(w, "server shutting down", http.StatusServiceUnavailable)
		return
	}

	q := r.URL.Query()
	if eio := q.Get("EIO"); eio != "" && eio != "4" {
		writeJSONError(w, http.StatusBadRequest, "Unsupported Engine.IO version")
		return
	}
	if tr := q.Get("transport"); tr != "" && tr != "websocket" {
		writeJSONError(w, http.StatusBadRequest, "Unsupported Socket.IO transport")
		return
	}

	var (
		hasHandshakeAuth bool
		handshakeAuth    AuthPrincipal
	)
	if h.opts.Authenticate != nil {
		p, present, err := h.opts.Authenticate(r.Context(), r)
		if err != nil {
			if errors.Is(err, ErrUnauthorized) {
				writeJSONError(w, http.StatusUnauthorized, "Authentication required")
				return
			}
			writeJSONError(w, http.StatusInternalServerError, "Authentication lookup failed")
			return
		}
		if present {
			hasHandshakeAuth = true
			handshakeAuth = p
		}
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{})
	if err != nil {
		return
	}
	conn.SetReadLimit(maxPayloadBytes)

	eioSID, err := randomSID()
	if err != nil {
		_ = conn.Close(websocket.StatusInternalError, "sid generation failed")
		return
	}
	sioSID, err := randomSID()
	if err != nil {
		_ = conn.Close(websocket.StatusInternalError, "sid generation failed")
		return
	}

	connCtx, cancel := context.WithCancel(context.Background())
	c := &client{
		conn:     conn,
		ctx:      connCtx,
		cancel:   cancel,
		send:     make(chan outboundMsg, clientSendBufSize),
		pongCh:   make(chan struct{}, 1),
		authDone: make(chan struct{}),
	}
	if hasHandshakeAuth {
		c.principal = handshakeAuth
	}

	if !h.trackConn(c) {
		cancel()
		_ = conn.Close(websocket.StatusGoingAway, "server shutting down")
		return
	}
	defer func() {
		h.untrackConn(c)
		cancel()
		_ = conn.CloseNow()
		h.wg.Done()
	}()

	openPayload, err := json.Marshal(struct {
		SID          string   `json:"sid"`
		Upgrades     []string `json:"upgrades"`
		PingInterval int64    `json:"pingInterval"`
		PingTimeout  int64    `json:"pingTimeout"`
		MaxPayload   int64    `json:"maxPayload"`
	}{
		SID:          eioSID,
		Upgrades:     []string{},
		PingInterval: h.pingInterval.Milliseconds(),
		PingTimeout:  h.pingTimeout.Milliseconds(),
		MaxPayload:   maxPayloadBytes,
	})
	if err != nil {
		return
	}
	c.send <- outboundMsg{data: append([]byte("0"), openPayload...)}

	var (
		writerWG      sync.WaitGroup
		gracefulClose bool
		joined        bool
	)
	writerWG.Add(1)
	go func() {
		defer writerWG.Done()
		h.writeLoop(c)
	}()
	defer func() {
		if !gracefulClose {
			cancel()
		}
		writerWG.Wait()
	}()

	for {
		msgType, data, err := conn.Read(connCtx)
		if err != nil {
			return
		}
		if msgType != websocket.MessageText || len(data) == 0 {
			continue
		}
		pkt := string(data)
		switch {
		case pkt == "1":
			return
		case pkt == "2":
			c.enqueue(outboundMsg{data: packetPong})
		case pkt == "3":
			select {
			case c.pongCh <- struct{}{}:
			default:
			}
		case strings.HasPrefix(pkt, "41"):
			return
		case strings.HasPrefix(pkt, "40"):
			if joined {
				continue
			}
			body := strings.TrimPrefix(pkt, "40")
			if strings.HasPrefix(body, "/") {
				gracefulClose = h.rejectConnect(c, body)
				return
			}
			principal, ok := h.resolveConnectAuth(connCtx, body, hasHandshakeAuth, handshakeAuth)
			if !ok {
				gracefulClose = c.enqueue(outboundMsg{data: packetUnauthorized, closeAfter: true, closeReason: "unauthorized"})
				return
			}
			switch h.joinRooms(connCtx, c, principal) {
			case joinClosed:
				return
			case joinRejected:
				gracefulClose = c.enqueue(outboundMsg{data: packetUnauthorized, closeAfter: true, closeReason: "unauthorized"})
				return
			}
			joined = true
			c.markAuthDone()
			ack, _ := json.Marshal(struct {
				SID string `json:"sid"`
			}{SID: sioSID})
			c.enqueue(outboundMsg{data: append([]byte("40"), ack...)})
		}
	}
}

func (h *Hub) rejectConnect(c *client, body string) bool {
	ns, _, _ := strings.Cut(body, ",")
	return c.enqueue(outboundMsg{
		data:        []byte("44" + ns + `,{"message":"unauthorized"}`),
		closeAfter:  true,
		closeReason: "unauthorized",
	})
}

func (h *Hub) resolveConnectAuth(ctx context.Context, body string, hasHandshake bool, handshake AuthPrincipal) (AuthPrincipal, bool) {
	body = strings.TrimSpace(body)
	if body == "" {
		return handshake, hasHandshake
	}
	var payload struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		return AuthPrincipal{}, false
	}
	tok := strings.TrimSpace(payload.Token)
	if tok == "" {
		return handshake, hasHandshake
	}
	if h.opts.AuthToken == nil {
		return AuthPrincipal{}, false
	}
	p, err := h.opts.AuthToken(ctx, tok)
	if err != nil {
		return AuthPrincipal{}, false
	}
	return p, true
}

func (h *Hub) writeLoop(c *client) {
	pingTimer := time.NewTimer(h.pingInterval)
	defer pingTimer.Stop()
	authTimer := time.NewTimer(h.authWait)
	defer authTimer.Stop()
	authCh := authTimer.C
	waitingPong := false

	for {
		select {
		case <-c.ctx.Done():
			return
		case <-c.authDone:
			authCh = nil
			if !authTimer.Stop() {
				select {
				case <-authTimer.C:
				default:
				}
			}
		case <-authCh:
			wctx, wcancel := context.WithTimeout(c.ctx, h.writeTimeout)
			_ = c.conn.Write(wctx, websocket.MessageText, packetUnauthorized)
			wcancel()
			_ = c.conn.Close(websocket.StatusNormalClosure, "unauthorized")
			c.cancel()
			return
		case msg := <-c.send:
			wctx, wcancel := context.WithTimeout(c.ctx, h.writeTimeout)
			err := c.conn.Write(wctx, websocket.MessageText, msg.data)
			wcancel()
			if err != nil {
				c.cancel()
				return
			}
			if msg.closeAfter {
				_ = c.conn.Close(websocket.StatusNormalClosure, msg.closeReason)
				c.cancel()
				return
			}
		case <-c.pongCh:
			if waitingPong {
				waitingPong = false
				resetTimer(pingTimer, h.pingInterval)
			}
		case <-pingTimer.C:
			if waitingPong {
				_ = c.conn.Close(websocket.StatusGoingAway, "ping timeout")
				c.cancel()
				return
			}
			wctx, wcancel := context.WithTimeout(c.ctx, h.writeTimeout)
			err := c.conn.Write(wctx, websocket.MessageText, packetPing)
			wcancel()
			if err != nil {
				c.cancel()
				return
			}
			waitingPong = true
			resetTimer(pingTimer, h.pingTimeout)
		}
	}
}

type joinResult int

const (
	joinOK joinResult = iota
	joinClosed
	joinRejected
)

func (h *Hub) trackConn(c *client) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	h.conns[c] = struct{}{}
	// Register handshake-authenticated sessions immediately so KickSession marks them kicked before 40 arrives.
	if c.principal.SessionID != "" {
		h.setSessionLocked(c, c.principal.SessionID)
	}
	// Increment inside h.mu so Close() cannot race h.wg.Wait() with h.wg.Add(1).
	h.wg.Add(1)
	return true
}

func (h *Hub) joinRooms(ctx context.Context, c *client, p AuthPrincipal) joinResult {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return joinClosed
	}
	if c.kicked {
		h.mu.Unlock()
		return joinRejected
	}
	if p.SessionID != "" {
		h.setSessionLocked(c, p.SessionID)
	} else if c.sessionID != "" {
		h.clearSessionLocked(c)
	}
	h.mu.Unlock()

	// Re-check session validity outside h.mu after registering in bySession so no revocation falls in the gap.
	if p.SessionID != "" && h.opts.SessionActive != nil {
		active, err := h.opts.SessionActive(ctx, p.SessionID)
		if err != nil || !active {
			h.mu.Lock()
			h.clearSessionLocked(c)
			h.mu.Unlock()
			return joinRejected
		}
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		h.clearSessionLocked(c)
		return joinClosed
	}
	if c.kicked {
		h.clearSessionLocked(c)
		return joinRejected
	}
	c.principal = p
	c.joined = true
	if h.byUser[p.UserID] == nil {
		h.byUser[p.UserID] = make(map[*client]struct{})
	}
	h.byUser[p.UserID][c] = struct{}{}
	return joinOK
}

func (h *Hub) setSessionLocked(c *client, sessionID string) {
	if c.sessionID == sessionID {
		return
	}
	h.clearSessionLocked(c)
	if h.bySession[sessionID] == nil {
		h.bySession[sessionID] = make(map[*client]struct{})
	}
	h.bySession[sessionID][c] = struct{}{}
	c.sessionID = sessionID
}

func (h *Hub) clearSessionLocked(c *client) {
	if c.sessionID == "" {
		return
	}
	if room := h.bySession[c.sessionID]; room != nil {
		delete(room, c)
		if len(room) == 0 {
			delete(h.bySession, c.sessionID)
		}
	}
	c.sessionID = ""
}

func (h *Hub) untrackConn(c *client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.conns, c)
	h.removeFromRoomsLocked(c)
}

func (h *Hub) removeFromRoomsLocked(c *client) {
	h.clearSessionLocked(c)
	if !c.joined {
		return
	}
	if room := h.byUser[c.principal.UserID]; room != nil {
		delete(room, c)
		if len(room) == 0 {
			delete(h.byUser, c.principal.UserID)
		}
	}
	c.joined = false
}

func encodeEvent(event string, payload any) ([]byte, error) {
	body, err := json.Marshal([]any{event, payload})
	if err != nil {
		return nil, err
	}
	return append([]byte("42"), body...), nil
}

func resetTimer(t *time.Timer, d time.Duration) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
	t.Reset(d)
}

func randomSID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"message":    message,
		"error":      http.StatusText(status),
		"statusCode": status,
	})
}
