package admin

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/golang-jwt/jwt/v5"
)

const flashCookieName = "vp_flash"

// flash is a message shown once, on the next admin page rendered. Warn marks
// one that says something did not go through, which the page draws in amber.
type flash struct {
	Text string
	Warn bool
}

// flashMessages maps opaque flash codes to the fixed messages the layout
// renders. Cookie values are attacker-writable, so free text is never
// rendered — unknown codes yield nothing (spec §4.6).
var flashMessages = map[string]flash{
	"vehicle_created":      {Text: "Vehicle created."},
	"vehicle_updated":      {Text: "Vehicle updated."},
	"vehicle_deactivated":  {Text: "Vehicle deactivated."},
	"vehicle_activated":    {Text: "Vehicle reactivated."},
	"user_created":         {Text: "User created."},
	"user_updated":         {Text: "User updated."},
	"user_deactivated":     {Text: "User deactivated."},
	"user_activated":       {Text: "User reactivated."},
	"vehicle_assigned":     {Text: "Vehicle assigned."},
	"vehicle_unassigned":   {Text: "Vehicle unassigned."},
	"unassign_on_trip":     {Text: "The driver is on a trip on this vehicle. End it on Trips, then remove the vehicle.", Warn: true},
	"api_key_deactivated":  {Text: "API key deactivated."},
	"notice_published":     {Text: "Notice published. It is in the feed from its next fetch."},
	"notice_changed":       {Text: "Notice changed. The feed has it from its next fetch."},
	"notice_ended":         {Text: "Notice ended. It leaves the feed with its next fetch."},
	"notice_already_ended": {Text: "That notice had already ended, so it was not changed.", Warn: true},
	"trip_ended":           {Text: "Trip ended. The driver can start a new trip."},
	"trip_already_ended":   {Text: "That trip had already ended."},
	"logout_failed":        {Text: "Couldn't sign out. Try again.", Warn: true},
	"webhook_retried":      {Text: "Alert webhook re-queued for delivery."},
	"webhooks_retried":     {Text: "All failed alert webhooks re-queued for delivery."},
	"webhook_retry_wait":   {Text: "The server is still finding out which alerts are on. Try again in a minute.", Warn: true},
	"webhook_kind_off":     {Text: "That alert kind is turned off in ALERT_WEBHOOK_KINDS, so its failed post was left as it is.", Warn: true},
	"webhook_off":          {Text: "ALERT_WEBHOOK_URL is not set, so nothing would be sent. The failed posts were left as they are.", Warn: true},
	"webhook_already_gone": {Text: "That webhook delivery is no longer failed, was superseded by a newer post, was already pruned, or is for an alert that is already over.", Warn: true},
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, token string, trustProxy bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   int(auth.SessionLifetime.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   httpx.RequestIsSecure(r, trustProxy),
	})
}

// revokeSessionCookie revokes the JWT carried by the session cookie, so
// signing out of the admin UI ends the token itself and not just the browser's
// copy of it, and names its account as the one the audit log records signing
// out. It returns an error only when the revocation write fails, the one case
// where the token is still live and the session must be kept. A missing
// cookie, or one that no longer validates, has nothing to revoke.
func revokeSessionCookie(r *http.Request, secret []byte, revoker store.TokenRevoker, trustProxy bool) error {
	c, err := r.Cookie(auth.SessionCookieName)
	if err != nil || c.Value == "" {
		return nil
	}
	claims, err := auth.ParseSessionToken(c.Value, secret)
	if err != nil {
		slog.Debug("admin logout: session cookie no longer valid, nothing to revoke", "error", err)
		return nil
	}
	jti, _ := claims["jti"].(string)
	if jti == "" {
		slog.Debug("admin logout: session cookie missing jti")
		return nil
	}

	// adminClaimsFromCookie never accepts a token whose sub is not a user ID,
	// so such a cookie is already dead and the caller may clear it.
	sub, err := claims.GetSubject()
	if err != nil {
		slog.Warn("admin logout: unreadable sub claim", "error", err)
		return nil
	}
	userID, err := strconv.ParseInt(sub, 10, 64)
	if err != nil {
		slog.Warn("admin logout: sub claim is not a user ID", "sub", sub, "error", err)
		return nil
	}
	// auth.ParseSessionToken requires exp, so a validated token always has one.
	expiresAt, err := claims.GetExpirationTime()
	if err != nil || expiresAt == nil {
		slog.Warn("admin logout: unreadable exp claim", "sub", sub, "error", err)
		return nil
	}
	ctx := audit.WithSessionActor(r, audit.SessionUser(userID, claims), audit.AuditViaAdmin, trustProxy)
	if err := revoker.RevokeToken(ctx, jti, userID, expiresAt.Time); err != nil {
		return fmt.Errorf("revoke session token for sub %s: %w", sub, err)
	}
	slog.Info("admin session token revoked", "sub", sub)
	return nil
}

func clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// adminClaimsFromCookie validates the session cookie's JWT via the shared
// auth.ParseSessionToken path, rejects a revoked token via the shared
// auth.CheckRevoked path, and additionally requires a role that may use the
// admin UI.
//
// This is the browser half of the revocation enforcement in auth.RequireAuth:
// both carry the same JWT, so a token revoked through POST /api/v1/auth/logout
// must end the admin session too. A checker error is treated as "no session" —
// fail closed, matching auth.RequireAuth.
func adminClaimsFromCookie(r *http.Request, secret []byte, checker store.TokenChecker) (jwt.MapClaims, bool) {
	c, err := r.Cookie(auth.SessionCookieName)
	if err != nil || c.Value == "" {
		return nil, false
	}
	claims, err := auth.ParseSessionToken(c.Value, secret)
	if err != nil {
		return nil, false
	}
	revoked, err := auth.CheckRevoked(r.Context(), claims, checker)
	if err != nil {
		slog.Error("admin session: revocation check failed", "error", err, "path", r.URL.Path)
		return nil, false
	}
	if revoked {
		slog.Warn("admin session: rejected revoked token", "sub", claims["sub"], "path", r.URL.Path)
		return nil, false
	}
	if role, _ := claims["role"].(string); !model.AdminUIRole(role) {
		return nil, false
	}
	return claims, true
}

// requireAdminPage guards HTML admin pages: unauthenticated or non-admin
// visitors are redirected to the login page (303) rather than given JSON. A
// viewer sees every page and is refused every form post, with the same rule
// auth.RequireAdmin applies to the JSON API (model.AdminGateAllows); the
// refusal is a bare 403, which errorPages turns into the page that says why.
// Like auth.RequireAdmin, it names the admin as the actor of any change the
// request makes, for the audit log.
func requireAdminPage(secret []byte, checker store.TokenChecker, trustProxy bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			claims, ok := adminClaimsFromCookie(r, secret, checker)
			if !ok {
				http.Redirect(w, r, loginURL(r), http.StatusSeeOther)
				return
			}
			if role, _ := claims["role"].(string); !model.AdminGateAllows(role, r.Method) {
				slog.Warn("admin session: refused a change from a viewer",
					"sub", claims["sub"], "method", r.Method, "path", r.URL.Path)
				http.Error(w, "a viewer account cannot change anything", http.StatusForbidden)
				return
			}
			// auth.CheckRevoked has already refused a token whose subject is not
			// a user id, so this cannot fail for a session it let through.
			withActor, err := audit.WithAuditActor(r.WithContext(auth.ContextWithClaims(r.Context(), claims)), claims, trustProxy)
			if err != nil {
				slog.Warn("admin session: no actor for the audit log", "error", err, "path", r.URL.Path)
				http.Redirect(w, r, loginURL(r), http.StatusSeeOther)
				return
			}
			next.ServeHTTP(w, withActor)
		})
	}
}

// loginURL sends a GET on to the login page with the page it asked for, so
// signing in can return there. Any other method gets the plain login page:
// sign-in returns with a GET, which cannot resend a form.
func loginURL(r *http.Request) string {
	if r.Method != http.MethodGet {
		return "/admin/login"
	}
	return "/admin/login?" + url.Values{"next": {r.URL.RequestURI()}}.Encode()
}

// loginNext returns the admin page a sign-in may return to, or "" when raw
// is not one. next arrives in a link anyone can write, so only a local page
// under /admin/ is accepted: a scheme or host would send the admin off the
// site, and a path that cleans to somewhere else, or to the login or logout
// page, is not a page to return to. The result is rebuilt from the cleaned
// path, so it always starts with /admin/ whatever the raw text held.
func loginNext(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return ""
	}
	p := path.Clean(u.Path)
	if !strings.HasPrefix(p, "/admin/") || p == "/admin/login" || p == "/admin/logout" {
		return ""
	}
	return (&url.URL{Path: p, RawQuery: u.RawQuery}).RequestURI()
}

func setFlash(w http.ResponseWriter, code string) {
	http.SetCookie(w, &http.Cookie{
		Name: flashCookieName, Value: code, Path: "/", MaxAge: 60,
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
}

// takeFlash reads, clears, and resolves the flash cookie to its message. It
// returns the zero flash when there is none to show, and leaves the cookie
// alone for a page fetched ahead of a click (fetchedAhead): that page may
// never be shown, and the message would be spent on it.
func takeFlash(w http.ResponseWriter, r *http.Request) flash {
	c, err := r.Cookie(flashCookieName)
	if err != nil || c.Value == "" || fetchedAhead(r) {
		return flash{}
	}
	http.SetCookie(w, &http.Cookie{
		Name: flashCookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
	if msg, ok := parseWebhookTestFlash(c.Value); ok {
		return msg
	}
	msg, ok := flashMessages[c.Value]
	if !ok {
		slog.Debug("unknown flash code ignored", "code", c.Value)
		return flash{}
	}
	return msg
}

// parseWebhookTestFlash parses webhook_test_sent:<code> and
// webhook_test_failed:<code>[:<reason>] flash values. Because the flash cookie
// is attacker-writable, only ASCII digits representing an integer in 0..599
// are accepted for the code, and an optional reason is accepted only on
// webhook_test_failed:0 from the fixed allowlist (timeout, tls, connect, url) —
// never free text, signs, or whitespace.
func parseWebhookTestFlash(value string) (flash, bool) {
	var failed bool
	var raw string
	switch {
	case strings.HasPrefix(value, "webhook_test_sent:"):
		raw = strings.TrimPrefix(value, "webhook_test_sent:")
	case strings.HasPrefix(value, "webhook_test_failed:"):
		failed = true
		raw = strings.TrimPrefix(value, "webhook_test_failed:")
	default:
		return flash{}, false
	}
	parts := strings.Split(raw, ":")
	if len(parts) > 2 {
		return flash{}, true
	}
	codeStr := parts[0]
	if codeStr == "" {
		return flash{}, true
	}
	for i := 0; i < len(codeStr); i++ {
		if codeStr[i] < '0' || codeStr[i] > '9' {
			return flash{}, true
		}
	}
	code, err := strconv.Atoi(codeStr)
	if err != nil || code < 0 || code > 599 {
		return flash{}, true
	}
	if len(parts) == 2 {
		if !failed || code != 0 {
			return flash{}, true
		}
		switch parts[1] {
		case "timeout":
			return flash{Text: "Test post failed. No answer from the receiver in time.", Warn: true}, true
		case "tls":
			return flash{Text: "Test post failed. The receiver's certificate is not trusted.", Warn: true}, true
		case "connect":
			return flash{Text: "Test post failed. Could not connect to the receiver.", Warn: true}, true
		case "url":
			return flash{Text: "Test post failed. The webhook URL could not be used.", Warn: true}, true
		default:
			return flash{}, true
		}
	}
	if !failed {
		return flash{Text: fmt.Sprintf("Test post sent. The receiver answered %d.", code)}, true
	}
	if code == 0 {
		return flash{Text: "Test post failed. No answer from the receiver.", Warn: true}, true
	}
	text := fmt.Sprintf("Test post failed. The receiver answered %d.", code)
	if code >= 300 && code <= 399 {
		text = fmt.Sprintf("Test post failed. The receiver answered %d, a redirect, which is not followed.", code)
	}
	return flash{Text: text, Warn: true}, true
}

// fetchedAhead reports whether the browser is fetching the page before the
// admin has asked for it. The shell's script has Chrome fetch a page while the
// pointer rests on its link (web/static/js/app.js), and Chrome marks such a
// request Sec-Purpose: prefetch. The page is shown only if the link is then
// followed, so rendering it must not use up anything meant to be seen once.
func fetchedAhead(r *http.Request) bool {
	return strings.HasPrefix(r.Header.Get("Sec-Purpose"), "prefetch")
}
