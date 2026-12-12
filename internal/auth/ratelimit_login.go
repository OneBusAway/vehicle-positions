package auth

import (
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
)

const (
	// loginIPLimit and loginEmailLimit bound the attempts a minute that did
	// not succeed. A successful login hands its attempt back (RecordSuccess),
	// so a shift change with dozens of drivers behind one depot or carrier
	// NAT address is not refused for logging in correctly.
	loginIPLimit     = 10
	loginEmailLimit  = 5
	loginWindow      = time.Minute
	maxTrackedLogins = 10_000
)

type loginWindowEntry struct {
	count       int
	windowStart time.Time
}

// LoginRateLimiter guards login endpoints with per-IP and per-email fixed
// windows. Unlike VehicleRateLimiter it FAILS CLOSED at capacity — an auth
// endpoint must not become unlimited under memory pressure (spec §4.11).
// The driver API and the admin UI each get their own, so a burst of driver
// logins cannot lock the dispatcher out of the admin sign-in.
type LoginRateLimiter struct {
	mu      sync.Mutex
	byIP    map[string]*loginWindowEntry
	byEmail map[string]*loginWindowEntry
	stop    chan struct{}
	once    sync.Once
}

func NewLoginRateLimiter() *LoginRateLimiter {
	l := &LoginRateLimiter{
		byIP:    make(map[string]*loginWindowEntry),
		byEmail: make(map[string]*loginWindowEntry),
		stop:    make(chan struct{}),
	}
	go l.cleanup()
	return l
}

func (l *LoginRateLimiter) Stop() { l.once.Do(func() { close(l.stop) }) }

// Allow checks the IP dimension first and returns false immediately, without
// touching byEmail, when the IP is already blocked. This prevents a single
// IP from spraying distinct emails to fill byEmail up to maxTrackedLogins
// while it is itself IP-blocked, which would otherwise fail every new key
// closed once the map hit capacity (a map-filling DoS from one IP). When the
// IP is not blocked, a single Allow call still consumes budget from both
// dimensions, matching prior behavior.
//
// Sign-in matches an email in any case, so the email's window is keyed
// lower-case: typing it in another case doesn't buy a fresh window.
func (l *LoginRateLimiter) Allow(ip, email string) bool {
	email = strings.ToLower(email)
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if !allowInWindow(l.byIP, httpx.RateLimitKey(ip), loginIPLimit, now, "login") {
		return false
	}
	return allowInWindow(l.byEmail, email, loginEmailLimit, now, "login")
}

// RecordSuccess is called after a successful authentication. It clears the
// per-email window, so an account legitimately signing in several times a
// minute (a shared account, or the driver app plus the admin form) isn't
// 429'd despite zero failed attempts, and it hands the attempt Allow charged
// back to the IP, so only failures use up an address's budget. Allow still
// charges every attempt up front, which bounds the attempts in flight at
// once. An attacker can't trigger either refund without valid credentials.
func (l *LoginRateLimiter) RecordSuccess(ip, email string) {
	email = strings.ToLower(email)
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.byEmail, email)
	if e, ok := l.byIP[httpx.RateLimitKey(ip)]; ok && e.count > 0 {
		e.count--
	}
}

// RetryAfter is how long a refused client waits: at most a window, after
// which the window that refused it has started over. The refresh and rider
// registration limiters' windows are as long.
func (l *LoginRateLimiter) RetryAfter() time.Duration { return loginWindow }

// allowInWindow is the fixed-window admission shared by the login, refresh and
// rider registration limiters; name says which one is speaking when it fails
// closed.
func allowInWindow(m map[string]*loginWindowEntry, key string, limit int, now time.Time, name string) bool {
	e, ok := m[key]
	if !ok {
		if len(m) >= maxTrackedLogins {
			slog.Warn("rate limiter at capacity, failing closed", "limiter", name, "capacity", maxTrackedLogins)
			return false
		}
		m[key] = &loginWindowEntry{count: 1, windowStart: now}
		return true
	}
	if now.Sub(e.windowStart) >= loginWindow {
		e.count = 1
		e.windowStart = now
		return true
	}
	if e.count < math.MaxInt {
		e.count++
	}
	return e.count <= limit
}

// pruneStaleWindows deletes entries whose window started before cutoff.
// Caller must hold the limiter's mutex.
func pruneStaleWindows(m map[string]*loginWindowEntry, cutoff time.Time) {
	for k, e := range m {
		if e.windowStart.Before(cutoff) {
			delete(m, k)
		}
	}
}

func (l *LoginRateLimiter) cleanup() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			cutoff := time.Now().Add(-2 * loginWindow)
			l.mu.Lock()
			pruneStaleWindows(l.byIP, cutoff)
			pruneStaleWindows(l.byEmail, cutoff)
			l.mu.Unlock()
		case <-l.stop:
			return
		}
	}
}
