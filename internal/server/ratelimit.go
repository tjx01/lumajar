package server

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

type loginAttempt struct {
	id uint64
	ts time.Time
}

type loginLimiter struct {
	mu       sync.Mutex
	maxFails int
	window   time.Duration
	now      func() time.Time
	nextID   uint64
	fails    map[string][]loginAttempt
}

func newLoginLimiter(maxFails int, window time.Duration, now func() time.Time) *loginLimiter {
	if now == nil {
		now = time.Now
	}
	return &loginLimiter{
		maxFails: maxFails,
		window:   window,
		now:      now,
		fails:    make(map[string][]loginAttempt),
	}
}

// Reserve atomically checks the failure window and claims a slot before expensive bcrypt work.
// Call release only when the attempt did not fail due to bad credentials (e.g. 400/500).
func (l *loginLimiter) Reserve(ip string) (func(), bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	cutoff := now.Add(-l.window)
	l.pruneKey(ip, cutoff)
	if len(l.fails[ip]) >= l.maxFails {
		return nil, false
	}
	l.nextID++
	id := l.nextID
	l.fails[ip] = append(l.fails[ip], loginAttempt{id: id, ts: now})
	if len(l.fails) > 1024 {
		for k := range l.fails {
			l.pruneKey(k, cutoff)
		}
	}
	return func() {
		l.release(ip, id)
	}, true
}

func (l *loginLimiter) release(ip string, id uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	list := l.fails[ip]
	for i, a := range list {
		if a.id == id {
			list = append(list[:i], list[i+1:]...)
			if len(list) == 0 {
				delete(l.fails, ip)
			} else {
				l.fails[ip] = list
			}
			return
		}
	}
}

func (l *loginLimiter) Reset(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.fails, ip)
}

func (l *loginLimiter) pruneKey(ip string, cutoff time.Time) {
	list := l.fails[ip]
	if len(list) == 0 {
		return
	}
	keep := 0
	for _, a := range list {
		if a.ts.After(cutoff) {
			list[keep] = a
			keep++
		}
	}
	if keep == 0 {
		delete(l.fails, ip)
		return
	}
	l.fails[ip] = list[:keep]
}

func isTrusted(addr netip.Addr, trusted []netip.Prefix) bool {
	addr = addr.Unmap()
	for _, p := range trusted {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// clientIP trusts X-Forwarded-For only when the TCP peer is listed in trusted proxies,
// and picks the rightmost non-trusted hop to resist spoofed left-hand entries.
func clientIP(r *http.Request, trusted []netip.Prefix) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil {
		return strings.TrimSpace(host)
	}
	peer = peer.Unmap()
	if !isTrusted(peer, trusted) {
		return peer.String()
	}

	var hops []string
	for _, header := range r.Header.Values("X-Forwarded-For") {
		for _, part := range strings.Split(header, ",") {
			if s := strings.TrimSpace(part); s != "" {
				hops = append(hops, s)
			}
		}
	}
	for i := len(hops) - 1; i >= 0; i-- {
		addr, err := netip.ParseAddr(hops[i])
		if err != nil {
			continue
		}
		addr = addr.Unmap()
		if !isTrusted(addr, trusted) {
			return addr.String()
		}
	}
	return peer.String()
}
