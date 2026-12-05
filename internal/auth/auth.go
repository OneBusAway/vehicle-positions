// Package auth is who may use the server: the sign-in, refresh, sign-out and
// password handlers of the JSON API, the session tokens they issue and the
// middleware that checks them, the API keys of the feeds, rider tokens, the
// rate limiters, and the record of failed sign-ins for the audit log.
package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
)

type contextKey string

// ClaimsKey is where a request's context holds its validated JWT claims.
const ClaimsKey contextKey = "claims"

// ContextWithClaims stores validated JWT claims on the context. Shared by
// RequireAuth and requireAdminPage so both middlewares wire claims the same
// way.
func ContextWithClaims(ctx context.Context, claims jwt.MapClaims) context.Context {
	return context.WithValue(ctx, ClaimsKey, claims)
}

// ClaimsError is why a request's JWT claims gave no user ID, with the status
// to answer it with.
type ClaimsError struct {
	Status int
	msg    string
}

func (e *ClaimsError) Error() string { return e.msg }

// UserIDFromClaims extracts the user ID from JWT claims on the request
// context. The error is nil when it has one.
func UserIDFromClaims(r *http.Request) (int64, *ClaimsError) {
	claims, ok := r.Context().Value(ClaimsKey).(jwt.MapClaims)
	if !ok {
		return 0, &ClaimsError{http.StatusInternalServerError, "internal server error"}
	}
	sub, ok := claims["sub"].(string)
	if !ok || sub == "" {
		return 0, &ClaimsError{http.StatusUnauthorized, "invalid token: missing subject"}
	}
	userID, err := strconv.ParseInt(sub, 10, 64)
	if err != nil {
		return 0, &ClaimsError{http.StatusUnauthorized, "invalid token: invalid subject"}
	}
	return userID, nil
}

// IsViewer reports whether the request was made by a viewer, from the role
// requireAdminPage, or RequireAuth for the API, put on the context. A
// viewer's request can only be a read: the guard has refused anything else
// before a page or handler sees it.
func IsViewer(r *http.Request) bool {
	claims, _ := r.Context().Value(ClaimsKey).(jwt.MapClaims)
	role, _ := claims["role"].(string)
	return role == model.RoleViewer
}

// SessionCookieName is the cookie holding the admin UI's browser session
// JWT. RequireAuth falls back to it only when the Authorization header is
// entirely absent (see RequireAuth). Task 7's session helpers reuse it.
const SessionCookieName = "vp_session"

// DummyHash is the hash a password is compared against when a sign-in names
// no account, so refusing it takes as long as refusing a wrong password.
var DummyHash []byte

func init() {
	// Generate a valid hash at startup using the central cost.
	// This ensures our timing side-channel prevention always matches the real hashing time.
	var err error
	DummyHash, err = bcrypt.GenerateFromPassword([]byte("dummy"), store.BcryptCost)
	if err != nil {
		panic("failed to generate dummy hash at startup: " + err.Error())
	}
}

// LoginRequest is the JSON payload for POST /api/v1/auth/login.
type LoginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// LoginResponse is returned by a successful login and by the refresh
// endpoint, so a client can parse both responses with one model.
//
// Token repeats AccessToken verbatim and is deprecated. New clients should
// read access_token, as the Android and iOS apps and the simulator do. Token
// stays in the response permanently, with no planned removal, so that clients
// written against older releases, including tools an agency built itself,
// keep working; TestLoginResponse_BackwardCompatibleJSON holds it there.
type LoginResponse struct {
	Token        string `json:"token"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
}

// UserFetcher is the store interface needed by the login handler: it finds
// the user signing in and records when they did.
type UserFetcher interface {
	GetUserByEmail(ctx context.Context, email string) (*model.User, error)
	UserSeenRecorder
}

// UserSeenRecorder stamps a user's last_seen_at, which the admin Users page
// shows. Password sign-ins and refresh-token renewals both stamp it, because
// a driver whose app renews its session every day may not type a password
// again for months.
type UserSeenRecorder interface {
	UpdateUserLastSeen(ctx context.Context, id int64) error
}

// lastSeenTimeout bounds the last_seen_at write, so a slow database cannot
// hold up a sign-in that has already succeeded.
const lastSeenTimeout = 2 * time.Second

// RecordLastSeen stamps last_seen_at after a successful sign-in or refresh.
// It is a record for the Users page, not a security control, so a failed
// write is logged and the sign-in goes ahead.
func RecordLastSeen(ctx context.Context, recorder UserSeenRecorder, userID int64, where string) {
	ctx, cancel := context.WithTimeout(ctx, lastSeenTimeout)
	defer cancel()
	if err := recorder.UpdateUserLastSeen(ctx, userID); err != nil {
		slog.Error(where+": failed to record last seen", "sub", userID, "error", err)
	}
}

// HandleLogin returns the JSON API login handler. limiter may be nil (e.g. in
// tests that don't exercise rate limiting); trustProxy controls which IP
// httpx.ClientIP() reports to the limiter and to the audit log, which records the
// logins of accounts that may use the admin UI. failures notes the failed
// ones for it without waiting for a write, so a wrong password for such an
// account answers as fast as one for an unknown email. When present, the
// rate-limit check runs before the store is touched.
func HandleLogin(fetcher UserFetcher, refreshTokens store.RefreshTokenCreator, failures FailedSignInNoter, secret []byte, ttls TokenTTLs, limiter *LoginRateLimiter, trustProxy bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || !strings.EqualFold(mediaType, "application/json") {
			httpx.WriteJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "Content-Type must be application/json"})
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, 1<<10)

		var req LoginRequest
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(err, &maxBytesErr) {
				httpx.WriteJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large"})
				return
			}
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + httpx.SanitizeJSONError(err)})
			return
		}
		if err := decoder.Decode(new(json.RawMessage)); err == nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: request body must contain a single JSON object and no trailing data"})
			return
		} else if err != io.EOF {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + httpx.SanitizeJSONError(err)})
			return
		}

		if req.Email == "" || req.Password == "" {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "email and password are required"})
			return
		}

		if limiter != nil && !limiter.Allow(httpx.ClientIP(r, trustProxy), req.Email) {
			httpx.SetRetryAfter(w, limiter.RetryAfter())
			httpx.WriteJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many attempts"})
			return
		}

		user, err := fetcher.GetUserByEmail(r.Context(), req.Email)
		if err != nil {
			if errors.Is(err, store.ErrUserNotFound) {
				_ = bcrypt.CompareHashAndPassword(DummyHash, []byte(req.Password)) // timing side-channel prevention
				httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid email or password"})
				return
			}
			slog.Error("login: database error", "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		err = bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(req.Password))
		if err != nil {
			if errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
				failures.NoteFailedSignIn(user, httpx.ClientIP(r, trustProxy), audit.AuditViaAPI)
				httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid email or password"})
				return
			}
			slog.Error("login: bcrypt error", "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		if !user.Active {
			failures.NoteFailedSignIn(user, httpx.ClientIP(r, trustProxy), audit.AuditViaAPI)
			httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid email or password"})
			return
		}

		// Successful authentication: legitimate logins aren't counted toward
		// the brute-force budget.
		if limiter != nil {
			limiter.RecordSuccess(httpx.ClientIP(r, trustProxy), req.Email)
		}

		// A login that returned an access token but no refresh token would
		// leave the client with a credential it cannot renew, and it would
		// find that out only once the access token expired. Fail the login
		// instead. An admin's or a viewer's login that cannot be recorded in
		// the audit log fails here too: the two are one transaction.
		ctx := audit.WithSessionActor(r, user, audit.AuditViaAPI, trustProxy)
		refreshToken, signedInAt, err := issueRefreshToken(ctx, refreshTokens, user, ttls.Refresh)
		if errors.Is(err, store.ErrAccountChangedMeanwhile) {
			// The password is no longer the account's, or the account is gone or
			// deactivated: the answer to a login that came a moment later.
			failures.NoteFailedSignIn(user, httpx.ClientIP(r, trustProxy), audit.AuditViaAPI)
			httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid email or password"})
			return
		}
		if err != nil {
			slog.Error("login: failed to issue refresh token", "sub", user.ID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		accessToken, err := GenerateJWTIssuedAt(user, secret, ttls.Access, signedInAt)
		if err != nil {
			slog.Error("token generation failed", "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		RecordLastSeen(r.Context(), fetcher, user.ID, "login")
		httpx.WriteJSON(w, http.StatusOK, newLoginResponse(accessToken, refreshToken, ttls.Access))
	}
}

// SessionLifetime is how long the admin UI's browser session JWT stays valid.
// The browser has no refresh flow — the cookie is the whole session — so it
// keeps the 24 hours it has always had rather than following the API access
// token TTL. It also bounds how long a revocation row has to be honoured (see
// revoked_tokens.expires_at).
const SessionLifetime = 24 * time.Hour

const (
	// DefaultAccessTokenTTL bounds how long a copied access token keeps
	// working. It can be this short because both driver apps renew the access
	// token with their refresh token before it expires.
	DefaultAccessTokenTTL  = 15 * time.Minute
	DefaultRefreshTokenTTL = 7 * 24 * time.Hour
)

// TokenTTLs carries the two configurable lifetimes together. Passing one
// value rather than two positional durations makes them impossible to swap at
// a call site.
type TokenTTLs struct {
	Access  time.Duration
	Refresh time.Duration
}

// ValidateTokenTTLs rejects configurations that cannot work: a non-positive
// access TTL issues tokens that are already expired, and a refresh TTL no
// longer than the access TTL leaves nothing to refresh with.
func ValidateTokenTTLs(ttls TokenTTLs) error {
	if ttls.Access <= 0 {
		return fmt.Errorf("ACCESS_TOKEN_TTL must be positive, got %s", ttls.Access)
	}
	if ttls.Refresh <= ttls.Access {
		return fmt.Errorf("REFRESH_TOKEN_TTL (%s) must be longer than ACCESS_TOKEN_TTL (%s)", ttls.Refresh, ttls.Access)
	}
	return nil
}

// newJTI returns a random 128-bit token identifier, hex-encoded. It must come
// from crypto/rand rather than math/rand or a counter: a guessable jti would
// let an attacker pre-emptively revoke other users' tokens.
func newJTI() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate jti: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// GenerateJWTIssuedAt creates a signed JWT valid for ttl that counts as issued
// at now, when the sign-in or the refresh it is for was done under the user
// lock. It is the only path that issues session tokens — the JSON API login,
// the refresh endpoint, and the admin UI's form login all call it — so every
// token carries a jti and can be revoked. The TTL is a parameter because those
// callers no longer agree on one: API access tokens are short and renewable,
// the admin UI's cookie session is not (see SessionLifetime).
//
// iat is whole seconds, as JWT readers expect it; issuedAtClaim is the same
// instant to the microsecond, as Postgres keeps the one it is compared with.
func GenerateJWTIssuedAt(user *model.User, secret []byte, ttl time.Duration, now time.Time) (string, error) {
	jti, err := newJTI()
	if err != nil {
		return "", err
	}

	claims := jwt.MapClaims{
		"sub":   fmt.Sprintf("%d", user.ID),
		"email": user.Email,
		"role":  user.Role,
		"jti":   jti,
		"exp":   now.Add(ttl).Unix(),
		"iat":   now.Unix(),
		"iss":   "vehicle-positions-api",

		issuedAtClaim: now.UnixMicro(),
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(secret)
}

// issuedAtClaim is when a token was issued, in microseconds since 1970: well
// within the whole numbers JSON holds exactly.
const issuedAtClaim = "iat_us"

// tokenIssuedAt is when the token behind claims was issued, and false when it
// does not say. A token issued before issuedAtClaim was added has only iat,
// which is at or before the instant it was issued.
func tokenIssuedAt(claims jwt.MapClaims) (time.Time, bool) {
	if micros, ok := claims[issuedAtClaim].(float64); ok {
		return time.UnixMicro(int64(micros)), true
	}
	issuedAt, _ := claims.GetIssuedAt()
	if issuedAt == nil {
		return time.Time{}, false
	}
	return issuedAt.Time, true
}

// RequireAdmin is middleware that restricts access to admin-role users, and
// lets a viewer read (model.AdminGateAllows).
// It must be chained after RequireAuth, which sets JWT claims on the context.
// It names the admin as the actor of any change the request makes, for the
// audit log, with the address read through trustProxy as httpx.ClientIP reads it.
func RequireAdmin(trustProxy bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			claims, ok := r.Context().Value(ClaimsKey).(jwt.MapClaims)
			if !ok {
				slog.Warn("requireAdmin: claims missing from context")
				httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}

			role, _ := claims["role"].(string)
			if !model.AdminGateAllows(role, r.Method) {
				slog.Warn("requireAdmin: access denied",
					"sub", claims["sub"],
					"role", claims["role"],
					"method", r.Method,
					"path", r.URL.Path,
				)
				httpx.WriteJSON(w, http.StatusForbidden, map[string]string{"error": "admin access required"})
				return
			}

			withActor, err := audit.WithAuditActor(r, claims, trustProxy)
			if err != nil {
				// RequireAuth refuses a staff token whose subject is not a
				// user id, so this is a token that bypassed it.
				slog.Warn("requireAdmin: no actor for the audit log", "error", err, "path", r.URL.Path)
				httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}
			next.ServeHTTP(w, withActor)
		})
	}
}

// ParseSessionToken validates an HS256 session JWT (algorithm, issuer,
// expiry) and returns its claims. It is the single validation path shared by
// the API middleware and the admin UI's cookie session (adminClaimsFromCookie),
// so changes to token validation cannot silently diverge between the two.
//
// It deliberately performs no I/O: revocation is a separate step (CheckRevoked)
// that both callers invoke, so a database dependency never has to be threaded
// through JWT parsing.
//
// WithExpirationRequired rejects a signed token that carries no exp claim.
// GenerateJWTIssuedAt always sets one, and a revocation row needs the expiry to
// record expires_at, so a token without exp is not one this server issued.
func ParseSessionToken(tokenString string, secret []byte) (jwt.MapClaims, error) {
	token, err := jwt.Parse(tokenString, func(t *jwt.Token) (interface{}, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return secret, nil
	}, jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer("vehicle-positions-api"),
		jwt.WithExpirationRequired())
	if err != nil {
		return nil, err
	}
	if !token.Valid {
		return nil, errors.New("token marked invalid")
	}
	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return nil, errors.New("invalid token claims")
	}
	return claims, nil
}

// CheckRevoked reports whether the token behind claims can no longer be used:
// it was logged out, or it is a staff token whose user has since been
// deactivated, deleted, or given another role. Those changes stop new logins
// or change what a new login gets, but an access token already issued would
// otherwise keep its old powers until it expires: a demoted admin's token
// would still pass RequireAdmin. A client turned away for a role change
// refreshes and gets a token for the role the user holds now.
// A deactivation, a role change or the user's own password change ends the
// tokens issued before it for good, so reactivating the user or giving the old
// role back does not revive them. That is decided by tokenIssuedAt. Every token
// GenerateJWTIssuedAt issues says when, so a staff token that doesn't is
// refused.
// It is the second half of validation, kept out of ParseSessionToken so that
// function stays pure; both token paths (the API's Authorization header and
// the admin UI's vp_session cookie) must call it, and
// TestAdminCookiePath_RejectsRevokedToken pins that they do.
func CheckRevoked(ctx context.Context, claims jwt.MapClaims, checker store.TokenChecker) (bool, error) {
	revoked, err := checkJTIRevoked(ctx, claims, checker)
	if err != nil || revoked {
		return revoked, err
	}
	// A rider's sub names a rider, not a users row.
	role, _ := claims["role"].(string)
	if role == model.RoleRider {
		return false, nil
	}
	sub, _ := claims["sub"].(string)
	userID, err := strconv.ParseInt(sub, 10, 64)
	if err != nil {
		return true, nil
	}
	issuedAt, ok := tokenIssuedAt(claims)
	if !ok {
		slog.Warn("rejected staff token without iat", "sub", sub)
		return true, nil
	}
	active, err := checker.IsUserActiveInRole(ctx, userID, role, issuedAt)
	if err != nil {
		return false, err
	}
	return !active, nil
}

// checkJTIRevoked reports whether the token's jti is on the revocation list.
// Every staff token this server issues carries a jti, so a staff token
// without one could never be revoked and is rejected as if it had been.
func checkJTIRevoked(ctx context.Context, claims jwt.MapClaims, checker store.TokenChecker) (bool, error) {
	jti, _ := claims["jti"].(string)
	if jti != "" {
		return checker.IsTokenRevoked(ctx, jti)
	}
	// GenerateRiderJWT issues no jti, so rider sessions are not revocable;
	// there is no rider logout to revoke through today.
	// TODO: give rider tokens a jti and drop this exemption when the
	// rider API grows a sign-out.
	if role, _ := claims["role"].(string); role == model.RoleRider {
		return false, nil
	}
	slog.Warn("rejected staff token without jti", "sub", claims["sub"])
	return true, nil
}

// RequireAuth is middleware that validates the Bearer JWT on the staff API. A
// rider token is signed with the same secret and would otherwise validate
// here, so the role is checked at the door rather than at each handler.
// checker is consulted for every validated token so a logged-out one is
// rejected for the rest of its lifetime.
func RequireAuth(secret []byte, checker store.TokenChecker) func(http.Handler) http.Handler {
	return requireRoles(secret, checker, true, false, model.StaffRoles()...)
}

// RequireDriverAPI is RequireAuth for the driver app's own routes, which a
// viewer is refused with the 403 a rider token gets.
func RequireDriverAPI(secret []byte, checker store.TokenChecker) func(http.Handler) http.Handler {
	return requireRoles(secret, checker, true, false, model.DriverAPIRoles()...)
}

// RequireDriverReports is RequireDriverAPI for the routes a driver's reports
// come in by. While the database is away it answers them as their handlers do,
// so that the apps keep them (httpx.WriteReportFailure). Any other route's 503 would
// mean something else to the apps: the schedule's says the server has none.
func RequireDriverReports(secret []byte, checker store.TokenChecker) func(http.Handler) http.Handler {
	return requireRoles(secret, checker, true, true, model.DriverAPIRoles()...)
}

// requireRoles returns middleware that validates the Bearer JWT and admits
// only the named roles, storing the claims on the request context. When
// allowCookie is set, a request with no Authorization header at all falls back
// to the admin UI's browser session cookie (spec §4.2); a present-but-bad
// header never falls back, and a client that has no browser session — the
// rider API — never accepts a cookie at all. reports is set for the routes
// reports come in by (RequireDriverReports).
func requireRoles(secret []byte, checker store.TokenChecker, allowCookie, reports bool, roles ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			authHeader := r.Header.Get("Authorization")
			var tokenString string
			switch {
			case authHeader == "" && allowCookie:
				c, err := r.Cookie(SessionCookieName)
				if err != nil || c.Value == "" {
					httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "missing or invalid authorization header"})
					return
				}
				tokenString = c.Value
			case strings.HasPrefix(authHeader, "Bearer "):
				tokenString = strings.TrimPrefix(authHeader, "Bearer ")
			default:
				httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "missing or invalid authorization header"})
				return
			}

			claims, err := ParseSessionToken(tokenString, secret)
			if err != nil {
				slog.Warn("token validation failed", "error", err)
				httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token"})
				return
			}
			if role, _ := claims["role"].(string); !slices.Contains(roles, role) {
				slog.Warn("role not permitted",
					"sub", claims["sub"],
					"role", claims["role"],
					"allowed", roles,
					"path", r.URL.Path,
				)
				httpx.WriteJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
				return
			}
			revoked, err := CheckRevoked(r.Context(), claims, checker)
			if err != nil {
				// Fail closed. A rate limiter that can't decide should let
				// the request through — the cost of being wrong is a few
				// unthrottled requests. An auth check that can't decide must
				// not, because the cost of being wrong is an accepted
				// logged-out token.
				slog.Error("revocation check failed", "error", err, "path", r.URL.Path)
				if reports {
					httpx.WriteReportFailure(w, err, "internal server error")
				} else {
					httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
				}
				return
			}
			if revoked {
				// Same 401 body as a malformed token: the client learns the
				// token is unusable, not that it was specifically revoked.
				slog.Warn("rejected revoked token", "sub", claims["sub"], "path", r.URL.Path)
				httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token"})
				return
			}

			ctx := ContextWithClaims(r.Context(), claims)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// HandleLogout revokes the caller's own token and deletes their refresh
// tokens, ending the session server-side rather than relying on the client to
// discard it. It must be wrapped in RequireAuth, which puts the validated
// claims on the context.
//
// Every user may log themselves out, so this is authenticated but not
// admin-gated. Because the admin UI's vp_session cookie carries the same JWT,
// logging out through the API also ends that browser session.
//
// Refresh tokens are not per-device, so logging out on one device invalidates
// refresh on all of them. That is the safe direction — the alternative is a
// logout the client can undo by refreshing — and per-device sessions would
// need a device identifier on refresh_tokens, which is a follow-up.
//
// An admin's or a viewer's logout is recorded in the audit log with the
// revocation, against the address trustProxy says it came from.
func HandleLogout(revoker store.TokenRevoker, refreshTokens store.RefreshTokenDeleter, trustProxy bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		claims, ok := r.Context().Value(ClaimsKey).(jwt.MapClaims)
		if !ok {
			slog.Warn("logout: claims missing from context")
			httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}

		// sub is a string, not a number (JSON number precision, see
		// GenerateJWTIssuedAt), so parse it rather than asserting a float64.
		sub, err := claims.GetSubject()
		if err != nil {
			slog.Warn("logout: unreadable sub claim", "error", err)
			httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token"})
			return
		}
		userID, err := strconv.ParseInt(sub, 10, 64)
		if err != nil {
			slog.Warn("logout: sub claim is not a user ID", "sub", sub, "error", err)
			httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token"})
			return
		}

		// Refresh tokens go first. If this succeeds and the revocation below
		// fails, the caller keeps a working access token until it expires but
		// cannot mint another; the reverse order would leave a revoked access
		// token that a surviving refresh token trades straight back in for a
		// new one, which is a logout that did not log anyone out.
		if err := refreshTokens.DeleteRefreshTokensForUser(r.Context(), userID); err != nil {
			slog.Error("logout: failed to delete refresh tokens", "sub", sub, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		// RequireAuth rejects a staff token without a jti, so one is present.
		jti, _ := claims["jti"].(string)

		// ParseSessionToken requires exp, so a validated token always has one.
		expiresAt, err := claims.GetExpirationTime()
		if err != nil || expiresAt == nil {
			slog.Warn("logout: unreadable exp claim", "sub", sub, "error", err)
			httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token"})
			return
		}

		ctx := audit.WithSessionActor(r, audit.SessionUser(userID, claims), audit.AuditViaAPI, trustProxy)
		if err := revoker.RevokeToken(ctx, jti, userID, expiresAt.Time); err != nil {
			slog.Error("logout: failed to revoke token", "sub", sub, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		slog.Info("token revoked", "sub", sub)
		w.WriteHeader(http.StatusNoContent)
	}
}
