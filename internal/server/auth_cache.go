package server

import (
	"context"
	"sync"
	"time"

	"github.com/tjx01/lumajar/internal/db"
)

const (
	authCacheTTL        = 30 * time.Second
	authCacheMaxEntries = 1024
	authTouchThrottle   = time.Minute
)

type cachedSession struct {
	sess      db.Session
	user      db.User
	expiresAt time.Time
}

type cachedAPIKey struct {
	key       db.APIKey
	user      db.User
	expiresAt time.Time
}

// authCache caches session and API key lookups briefly in memory with write-through
// invalidation and per-session write throttling for last_used_at / pin_expires_at.
type authCache struct {
	mu            sync.RWMutex
	now           func() time.Time
	gen           uint64
	sessions      map[string]cachedSession
	apiKeys       map[string]cachedAPIKey
	sessionToHash map[string]string
	keyIDToHash   map[string]string
	lastTouch     map[string]time.Time
	lastPinTouch  map[string]time.Time
}

func newAuthCache(now func() time.Time) *authCache {
	if now == nil {
		now = time.Now
	}
	return &authCache{
		now:           now,
		sessions:      make(map[string]cachedSession),
		apiKeys:       make(map[string]cachedAPIKey),
		sessionToHash: make(map[string]string),
		keyIDToHash:   make(map[string]string),
		lastTouch:     make(map[string]time.Time),
		lastPinTouch:  make(map[string]time.Time),
	}
}

func (c *authCache) getSession(tokenHash string) (db.Session, db.User, uint64, bool) {
	now := c.now().UTC()
	c.mu.RLock()
	gen := c.gen
	entry, ok := c.sessions[tokenHash]
	c.mu.RUnlock()
	if !ok || !now.Before(entry.expiresAt) {
		return db.Session{}, db.User{}, gen, false
	}
	return entry.sess, entry.user, gen, true
}

func (c *authCache) putSession(tokenHash string, sess db.Session, user db.User, gen uint64) {
	now := c.now().UTC()
	c.mu.Lock()
	defer c.mu.Unlock()
	// Drop stale fill if a write-through invalidation occurred while the DB lookup was in flight.
	if c.gen != gen {
		return
	}
	if len(c.sessions) >= authCacheMaxEntries {
		for h, e := range c.sessions {
			if !now.Before(e.expiresAt) {
				delete(c.sessions, h)
				delete(c.sessionToHash, e.sess.ID)
			}
		}
		if len(c.sessions) >= authCacheMaxEntries {
			clear(c.sessions)
			clear(c.sessionToHash)
		}
	}
	if prevHash, ok := c.sessionToHash[sess.ID]; ok && prevHash != tokenHash {
		delete(c.sessions, prevHash)
	}
	c.sessions[tokenHash] = cachedSession{
		sess:      sess,
		user:      user,
		expiresAt: now.Add(authCacheTTL),
	}
	c.sessionToHash[sess.ID] = tokenHash
}

func (c *authCache) getAPIKey(keyHash string) (db.APIKey, db.User, uint64, bool) {
	now := c.now().UTC()
	c.mu.RLock()
	gen := c.gen
	entry, ok := c.apiKeys[keyHash]
	c.mu.RUnlock()
	if !ok || !now.Before(entry.expiresAt) {
		return db.APIKey{}, db.User{}, gen, false
	}
	return entry.key, entry.user, gen, true
}

func (c *authCache) putAPIKey(keyHash string, key db.APIKey, user db.User, gen uint64) {
	now := c.now().UTC()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen != gen {
		return
	}
	if len(c.apiKeys) >= authCacheMaxEntries {
		for h, e := range c.apiKeys {
			if !now.Before(e.expiresAt) {
				delete(c.apiKeys, h)
				delete(c.keyIDToHash, e.key.ID)
			}
		}
		if len(c.apiKeys) >= authCacheMaxEntries {
			clear(c.apiKeys)
			clear(c.keyIDToHash)
		}
	}
	if prevHash, ok := c.keyIDToHash[key.ID]; ok && prevHash != keyHash {
		delete(c.apiKeys, prevHash)
	}
	c.apiKeys[keyHash] = cachedAPIKey{
		key:       key,
		user:      user,
		expiresAt: now.Add(authCacheTTL),
	}
	c.keyIDToHash[key.ID] = keyHash
}

func (c *authCache) invalidateSession(sessionIDs ...string) {
	if len(sessionIDs) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	for _, sid := range sessionIDs {
		if sid == "" {
			continue
		}
		if h, ok := c.sessionToHash[sid]; ok {
			delete(c.sessions, h)
			delete(c.sessionToHash, sid)
		}
		delete(c.lastTouch, sid)
		delete(c.lastPinTouch, sid)
	}
}

func (c *authCache) invalidateAPIKey(keyID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	if keyID == "" {
		return
	}
	if h, ok := c.keyIDToHash[keyID]; ok {
		delete(c.apiKeys, h)
		delete(c.keyIDToHash, keyID)
	}
}

func (c *authCache) invalidateUser(userID string) {
	if userID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	for h, e := range c.sessions {
		if e.user.ID == userID {
			delete(c.sessions, h)
			delete(c.sessionToHash, e.sess.ID)
			delete(c.lastTouch, e.sess.ID)
			delete(c.lastPinTouch, e.sess.ID)
		}
	}
	for h, e := range c.apiKeys {
		if e.user.ID == userID {
			delete(c.apiKeys, h)
			delete(c.keyIDToHash, e.key.ID)
		}
	}
}

func (c *authCache) invalidateAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	clear(c.sessions)
	clear(c.apiKeys)
	clear(c.sessionToHash)
	clear(c.keyIDToHash)
	clear(c.lastTouch)
	clear(c.lastPinTouch)
}

func (c *authCache) pruneTouchLocked(m map[string]time.Time, now time.Time) {
	if len(m) < authCacheMaxEntries {
		return
	}
	for sid, t := range m {
		if now.Sub(t) >= authTouchThrottle || now.Before(t) {
			delete(m, sid)
		}
	}
	if len(m) >= authCacheMaxEntries {
		clear(m)
	}
}

// shouldTouchSession gates TouchSession writes to at most once per minute per session.
func (c *authCache) shouldTouchSession(sessionID string, lastUsedStr string, now time.Time) (bool, uint64) {
	lastUsed, err := time.Parse(time.RFC3339Nano, lastUsedStr)
	hasLastUsed := err == nil

	c.mu.Lock()
	defer c.mu.Unlock()
	gen := c.gen
	if prev, ok := c.lastTouch[sessionID]; ok && !now.Before(prev) && now.Sub(prev) < authTouchThrottle {
		return false, gen
	}
	if hasLastUsed && !now.Before(lastUsed) && now.Sub(lastUsed) < authTouchThrottle {
		c.pruneTouchLocked(c.lastTouch, now)
		c.lastTouch[sessionID] = lastUsed
		return false, gen
	}
	c.pruneTouchLocked(c.lastTouch, now)
	c.lastTouch[sessionID] = now
	return true, gen
}

func (c *authCache) updateSessionLastUsed(sessionID, lastUsed string, gen uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen != gen {
		return
	}
	if h, ok := c.sessionToHash[sessionID]; ok {
		if e, exists := c.sessions[h]; exists {
			e.sess.LastUsed = lastUsed
			c.sessions[h] = e
		}
	}
}

// shouldTouchPinElevation gates pin_expires_at renewal writes to at most once per minute per session.
func (c *authCache) shouldTouchPinElevation(sessionID string, now time.Time) (bool, uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	gen := c.gen
	if prev, ok := c.lastPinTouch[sessionID]; ok && !now.Before(prev) && now.Sub(prev) < authTouchThrottle {
		return false, gen
	}
	c.pruneTouchLocked(c.lastPinTouch, now)
	c.lastPinTouch[sessionID] = now
	return true, gen
}

func (c *authCache) clearPinTouch(sessionID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.lastPinTouch, sessionID)
}

func (c *authCache) updateSessionPinExpiry(sessionID, expiresAt string, gen uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen != gen {
		return
	}
	if h, ok := c.sessionToHash[sessionID]; ok {
		if e, exists := c.sessions[h]; exists {
			e.sess.PinExpiresAt = expiresAt
			c.sessions[h] = e
		}
	}
}

func (s *Server) lookupSession(ctx context.Context, tokenHash string) (db.Session, db.User, error) {
	if sess, user, gen, ok := s.authCache.getSession(tokenHash); ok {
		return sess, user, nil
	} else {
		sess, user, err := s.store.LookupSession(ctx, tokenHash)
		if err != nil {
			return db.Session{}, db.User{}, err
		}
		s.authCache.putSession(tokenHash, sess, user, gen)
		return sess, user, nil
	}
}

func (s *Server) lookupAPIKey(ctx context.Context, keyHash string) (db.APIKey, db.User, error) {
	if key, user, gen, ok := s.authCache.getAPIKey(keyHash); ok {
		return key, user, nil
	} else {
		key, user, err := s.store.LookupAPIKey(ctx, keyHash)
		if err != nil {
			return db.APIKey{}, db.User{}, err
		}
		s.authCache.putAPIKey(keyHash, key, user, gen)
		return key, user, nil
	}
}
