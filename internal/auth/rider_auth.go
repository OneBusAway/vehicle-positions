package auth

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/golang-jwt/jwt/v5"
)

// GenerateRiderJWT signs a rider session token. The subject is the rider's
// store id; there is no email claim because riders are anonymous.
func GenerateRiderJWT(riderID string, secret []byte, ttl time.Duration) (string, error) {
	jti, err := newJTI()
	if err != nil {
		return "", err
	}
	now := time.Now()

	claims := jwt.MapClaims{
		"sub":  riderID,
		"role": model.RoleRider,
		"jti":  jti,
		"exp":  now.Add(ttl).Unix(),
		"iat":  now.Unix(),
		"iss":  "vehicle-positions-api",
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(secret)
}

// RequireRider is middleware that validates the Bearer rider JWT on the rider
// API. Unlike RequireAuth there is no cookie fallback — rider tokens belong to
// a mobile client, never to a browser session, so a cookie is never accepted.
// checker is consulted for every validated token so a signed-out one is
// rejected for the rest of its lifetime.
func RequireRider(secret []byte, checker store.TokenChecker) func(http.Handler) http.Handler {
	return requireRoles(secret, checker, false, false, model.RoleRider)
}

// HandleRiderLogout revokes the caller's own rider JWT so it is rejected for
// the rest of its lifetime. It must be wrapped in RequireRider, which puts the
// validated claims on the context.
func HandleRiderLogout(revoker store.RiderTokenRevoker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		riderID, ok := RiderIDFromContext(r.Context())
		if !ok {
			httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token"})
			return
		}
		claims, _ := r.Context().Value(ClaimsKey).(jwt.MapClaims)

		jti, _ := claims["jti"].(string)
		if jti == "" {
			httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token"})
			return
		}

		expiresAt, err := claims.GetExpirationTime()
		if err != nil || expiresAt == nil {
			slog.Warn("rider logout: unreadable exp claim", "rider_id", riderID, "error", err)
			httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token"})
			return
		}

		if err := revoker.RevokeRiderToken(r.Context(), jti, expiresAt.Time); err != nil {
			slog.Error("rider logout: failed to revoke token", "rider_id", riderID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		slog.Info("rider token revoked", "rider_id", riderID)
		w.WriteHeader(http.StatusNoContent)
	}
}

// RiderIDFromContext returns the rider id from claims stored by RequireRider.
// It reports false unless the claims carry the rider role, so a driver or
// admin token can never be mistaken for a rider.
func RiderIDFromContext(ctx context.Context) (string, bool) {
	claims, ok := ctx.Value(ClaimsKey).(jwt.MapClaims)
	if !ok {
		return "", false
	}
	if role, _ := claims["role"].(string); role != model.RoleRider {
		return "", false
	}
	id, ok := claims["sub"].(string)
	if !ok || id == "" {
		return "", false
	}
	return id, true
}

// registrationIPLimit is the number of rider registrations allowed per IP per
// loginWindow.
const registrationIPLimit = 5

// RegistrationRateLimiter guards rider registration with a per-IP fixed
// window. Like LoginRateLimiter it FAILS CLOSED at capacity — registration
// mints credentials, so it must not become unlimited under memory pressure.
type RegistrationRateLimiter struct {
	mu    sync.Mutex
	byIP  map[string]*loginWindowEntry
	limit int
	stop  chan struct{}
	once  sync.Once
}

func NewRegistrationRateLimiter() *RegistrationRateLimiter {
	l := &RegistrationRateLimiter{
		byIP:  make(map[string]*loginWindowEntry),
		limit: registrationIPLimit,
		stop:  make(chan struct{}),
	}
	go l.cleanup()
	return l
}

func (l *RegistrationRateLimiter) Stop() { l.once.Do(func() { close(l.stop) }) }

// Allow reports whether another registration from ip fits inside the current
// window.
func (l *RegistrationRateLimiter) Allow(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return allowInWindow(l.byIP, httpx.RateLimitKey(ip), l.limit, time.Now(), "rider registration")
}

// RetryAfter is how long a refused address waits, as LoginRateLimiter's.
func (l *RegistrationRateLimiter) RetryAfter() time.Duration { return loginWindow }

func (l *RegistrationRateLimiter) cleanup() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			cutoff := time.Now().Add(-2 * loginWindow)
			l.mu.Lock()
			pruneStaleWindows(l.byIP, cutoff)
			l.mu.Unlock()
		case <-l.stop:
			return
		}
	}
}
