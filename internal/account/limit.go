// SPDX-License-Identifier: Apache-2.0
package account

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"
)

// limiter is a fixed window per key, as the api package's: it stops a loop,
// which is all it is for.
type limiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	start  time.Time
	counts map[string]int
	now    func() time.Time
}

func newLimiter(max int, window time.Duration, now func() time.Time) *limiter {
	return &limiter{max: max, window: window, counts: map[string]int{}, now: now}
}

// allow counts one more and reports whether it is within the limit.
func (l *limiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.turn()
	l.counts[key]++
	return l.counts[key] <= l.max
}

// full reports whether the limit is reached, without counting: for what
// counts only when it turns out bad.
func (l *limiter) full(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.turn()
	return l.counts[key] >= l.max
}

func (l *limiter) turn() {
	now := l.now()
	if now.Sub(l.start) >= l.window || now.Before(l.start) {
		l.start, l.counts = now, map[string]int{}
	}
}

// gate lets so many through at once. The next ones wait for a moment: a
// provider that is slow is not asked by everybody at once, and nobody is
// refused for how many came before them.
type gate struct {
	slots chan struct{}
	wait  time.Duration
}

func newGate(most int, wait time.Duration) *gate {
	return &gate{slots: make(chan struct{}, most), wait: wait}
}

// enter waits for a place and reports whether there is one. Whoever is in
// leaves.
func (g *gate) enter(ctx context.Context) bool {
	select {
	case g.slots <- struct{}{}:
		return true
	default:
	}
	t := time.NewTimer(g.wait)
	defer t.Stop()
	select {
	case g.slots <- struct{}{}:
		return true
	case <-t.C:
	case <-ctx.Done():
	}
	return false
}

func (g *gate) leave() { <-g.slots }

// spent remembers what was used once, for at least life and at most twice
// that. It is the memory of this process: a deploy forgets it.
type spent struct {
	mu          sync.Mutex
	life        time.Duration
	start       time.Time
	now, before map[string]struct{}
	clock       func() time.Time
}

func newSpent(life time.Duration, clock func() time.Time) *spent {
	return &spent{life: life, now: map[string]struct{}{}, clock: clock}
}

// first reports whether key is used for the first time, and it is used then.
func (s *spent) first(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now := s.clock(); now.Sub(s.start) >= s.life {
		if s.before = s.now; now.Sub(s.start) >= 2*s.life {
			s.before = nil
		}
		s.start, s.now = now, map[string]struct{}{}
	}
	_, a := s.now[key]
	_, b := s.before[key]
	s.now[key] = struct{}{}
	return !a && !b
}

// ipKey counts an IPv6 address by its /64.
func ipKey(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil || addr.Unmap().Is4() {
		return ip
	}
	p, err := addr.Prefix(64)
	if err != nil {
		return ip
	}
	return p.String()
}

// clientIP trusts CF-Connecting-IP: the service is reachable only through
// the Cloudflare Tunnel. It is a key for the limiter and is never logged.
func clientIP(r *http.Request) string {
	if ip := r.Header.Get("CF-Connecting-IP"); net.ParseIP(ip) != nil {
		return ipKey(ip)
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return ipKey(host)
}
