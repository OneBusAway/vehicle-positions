package admin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/notices"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// AdminUIConfig holds the runtime knobs for the admin UI that vary by
// deployment (whether it's served at all, whether proxy headers are trusted
// for client-IP/HTTPS detection, and the feed staleness threshold shown on
// the dashboard's feed-health strip — mirrors main's STALENESS_THRESHOLD).
type AdminUIConfig struct {
	Enabled            bool
	TrustProxy         bool
	StalenessThreshold time.Duration
	ScheduleRefresh    func() ScheduleRefreshStatus
	// RiderStopURL is where the code on a stop's printed sheet goes when its
	// notice has no link of its own.
	RiderStopURL RiderStopURL
}

// ScheduleRefreshStatus is the outcome of the latest static schedule check.
type ScheduleRefreshStatus struct {
	CheckedAt time.Time
	Failed    bool
	FromCache bool
}

// adminStatsStore provides the aggregate counts shown on the admin
// dashboard.
type adminStatsStore interface {
	CountActiveVehicles(ctx context.Context) (int, error)
	CountActiveUsersByRole(ctx context.Context, role string) (int, error)
	CountActiveTrips(ctx context.Context) (int, error)
}

// vehicleEditor is the narrow interface the vehicle edit/deactivate/activate
// pages need: label/agency-tag updates and active-flag toggling. It's kept
// separate from VehicleManager because UpsertVehicle (used by the create
// page) force-reactivates a vehicle, which the edit/deactivate/activate
// flows must not do.
type vehicleEditor interface {
	store.VehicleInfoUpdater
	store.VehicleActivator
}

// userManager is the narrow interface the user CRUD pages need. It's kept
// separate from UserFetcher (used only by the login flow) so the login path
// doesn't depend on write methods it never calls.
type userManager interface {
	store.UserLister
	store.UserGetter
	store.UserCreator
	store.UserUpdater
	store.UserActivator
	store.UserPasswordUpdater
}

// assignmentManager is the narrow interface the user edit page's
// vehicle-assignments section needs.
type assignmentManager interface {
	store.AssignmentCreator
	store.AssignmentDeleter
	store.AssignmentListerByUser
}

// apiKeyPageStore is what the API keys page needs: the key operations the
// JSON API uses, and the count of active keys for the page's headline.
type apiKeyPageStore interface {
	store.APIKeyManager
	store.APIKeyCounter
}

// AlertWebhookAdminStore provides listing and retry operations for alert webhooks.
type AlertWebhookAdminStore interface {
	CountFailedAlertWebhooks(ctx context.Context) (int, error)
	CountRetryableAlertWebhooks(ctx context.Context) (int, error)
	ListFailedAlertWebhooks(ctx context.Context, limit, offset int) ([]alerting.WebhookOutboxEntry, error)
	CountRecentAlertWebhooks(ctx context.Context, filter alerting.WebhookDeliveryFilter) (int, error)
	ListRecentAlertWebhooks(ctx context.Context, filter alerting.WebhookDeliveryFilter) ([]alerting.WebhookOutboxEntry, error)
	GetAlertWebhookOutbox(ctx context.Context, id int64) (alerting.WebhookOutboxEntry, error)
	ListAlertWebhookAttempts(ctx context.Context, outboxID int64, limit, offset int) (alerting.WebhookAttemptPage, error)
	RetryFailedAlertWebhook(ctx context.Context, id int64) (int64, error)
	RetryAllFailedAlertWebhooks(ctx context.Context) (int64, error)
	RecordAlertWebhookTest(ctx context.Context, status int, plain string) error
}

type alertWebhookRetryGuard interface {
	WebhookStatus() *alerting.AlertWebhookStatus
	WakeWebhook()
	WebhookInSettleWindow(time.Time) bool
	KnowsAlertHistoryOpen(int64) bool
	WebhookAllowsKind(string) bool
}

// AdminUI owns the parsed templates and dependencies for all admin pages.
type AdminUI struct {
	tmpl           *embeddedTemplates
	static         *staticAssets
	users          auth.UserFetcher
	signIns        audit.SignInRecorder
	failedSignIns  auth.FailedSignInNoter
	tracker        *tracking.Tracker
	alerts         *alerting.AlertWatcher
	alertsGuard    alertWebhookRetryGuard
	clearedAlerts  alerting.ClearedAlertLister
	alertsRaised   store.AlertsRaisedLister
	reports        *reporting.ServiceReporter
	health         *feedhealth.FeedHealth
	overview       overviewReports
	stats          adminStatsStore
	activeTrips    api.ActiveTripLister
	trips          model.TripLister
	tripEnder      store.TripByIDEnder
	tripTrails     api.TripTrailStore
	tripAlerts     store.TripAlertLister
	vehicles       store.VehicleManager
	vehiclePager   store.VehiclePager
	userPager      store.UserPager
	vehicleEditor  vehicleEditor
	vehicleCreator store.VehicleCreator
	userManager    userManager
	assignments    assignmentManager
	roster         store.AssignmentRosterLister
	importer       store.CSVImporter
	apiKeys        apiKeyPageStore
	auditLog       audit.AuditLogLister
	alertWebhooks  AlertWebhookAdminStore
	notices        *notices.Board
	noticeStore    noticePageStore
	rider          RiderPageSource
	rides          store.RideLister
	rideHistory    store.RideHistorySearcher
	rideDays       store.RideDayCounter
	tokenChecker   store.TokenChecker
	tokenRevoker   store.TokenRevoker
	jwtSecret      []byte
	loginLimiter   *auth.LoginRateLimiter
	cfg            AdminUIConfig
	// mapFile is the agency's map file, which the two map pages draw when
	// there is one.
	mapFile MapFile
}

// SiteStore is what the admin site reads and writes: each of AdminUI's
// dependencies that the database supplies. The server's store implements it.
type SiteStore interface {
	auth.UserFetcher
	audit.SignInRecorder
	auth.FailedSignInNoter
	alerting.ClearedAlertLister
	store.AlertsRaisedLister
	adminStatsStore
	api.ActiveTripLister
	model.TripLister
	store.TripByIDEnder
	api.TripTrailStore
	store.TripAlertLister
	store.VehicleManager
	store.VehiclePager
	store.UserPager
	vehicleEditor
	store.VehicleCreator
	userManager
	assignmentManager
	store.AssignmentRosterLister
	store.CSVImporter
	apiKeyPageStore
	audit.AuditLogLister
	AlertWebhookAdminStore
	noticePageStore
	store.RideLister
	store.RideHistorySearcher
	store.RideDayCounter
	store.TokenChecker
	store.TokenRevoker
}

// NewAdminUI loads the embedded templates and wires the admin UI's
// dependencies. It returns an error rather than panicking so callers can log
// it with context and exit cleanly. store supplies the user, stats, active
// trips, and vehicle dependencies.
func NewAdminUI(store SiteStore, tracker *tracking.Tracker, alerts *alerting.AlertWatcher, reports *reporting.ServiceReporter, health *feedhealth.FeedHealth, jwtSecret []byte, limiter *auth.LoginRateLimiter, cfg AdminUIConfig) (*AdminUI, error) {
	static, err := embeddedStatic()
	if err != nil {
		return nil, err
	}
	tmpl, err := loadTemplates(static)
	if err != nil {
		return nil, err
	}
	return &AdminUI{
		tmpl:           tmpl,
		static:         static,
		users:          store,
		signIns:        store,
		failedSignIns:  store,
		tracker:        tracker,
		alerts:         alerts,
		clearedAlerts:  store,
		alertsRaised:   store,
		reports:        reports,
		health:         health,
		stats:          store,
		activeTrips:    store,
		trips:          store,
		tripEnder:      store,
		tripTrails:     store,
		tripAlerts:     store,
		vehicles:       store,
		vehiclePager:   store,
		userPager:      store,
		vehicleEditor:  store,
		vehicleCreator: store,
		userManager:    store,
		assignments:    store,
		roster:         store,
		importer:       store,
		apiKeys:        store,
		auditLog:       store,
		alertWebhooks:  store,
		notices:        notices.NewBoard(nil, reports.Index),
		noticeStore:    store,
		rider:          api.RiderOff{},
		rides:          store,
		rideHistory:    store,
		rideDays:       store,
		tokenChecker:   store,
		tokenRevoker:   store,
		jwtSecret:      jwtSecret,
		loginLimiter:   limiter,
		cfg:            cfg,
	}, nil
}

// SetRider gives the Rider mode page the rider service to read. NewAdminUI
// starts from api.RiderOff, which main keeps when rider mode is off.
func (ui *AdminUI) SetRider(rider RiderPageSource) { ui.rider = rider }

// SetMapFile gives the two map pages the agency's map file to draw.
func (ui *AdminUI) SetMapFile(f MapFile) { ui.mapFile = f }

// Static serves the site's static files below /static/, which main mounts
// beside the pages that name them.
func (ui *AdminUI) Static() http.Handler { return http.StripPrefix(staticPrefix, ui.static) }

// RegisterAdminUI registers the admin routes on mux. It does not mount
// static assets — that's the caller's responsibility (main's handler
// construction), keeping this function focused on admin routes only.
func RegisterAdminUI(mux *http.ServeMux, ui *AdminUI) {
	// Every page behind the guard answers a bare error with the error page,
	// and so does the guard when it refuses a viewer's form post.
	guard := requireAdminPage(ui.jwtSecret, ui.tokenChecker, ui.cfg.TrustProxy)
	protect := func(next http.Handler) http.Handler { return ui.errorPages(guard(next)) }

	mux.HandleFunc("GET /admin/login", ui.loginPage)
	mux.HandleFunc("POST /admin/login", ui.loginSubmit)
	mux.HandleFunc("POST /admin/logout", ui.logout)
	mux.HandleFunc("GET /admin", ui.rootRedirect)
	mux.HandleFunc("GET /admin/{$}", ui.rootRedirect)
	mux.Handle("GET /admin/more", protect(http.HandlerFunc(ui.morePage)))
	mux.Handle("GET /admin/dashboard", protect(http.HandlerFunc(ui.dashboardPage)))
	mux.Handle("GET /admin/map", protect(http.HandlerFunc(ui.mapPage)))
	mux.Handle("GET /admin/alerts", protect(http.HandlerFunc(ui.alertsPage)))
	mux.Handle("GET /admin/alerts/cleared.csv", protect(http.HandlerFunc(ui.clearedAlertsExport)))
	mux.Handle("POST /admin/alerts/webhooks/retry-all", protect(http.HandlerFunc(ui.retryAllAlertWebhooks)))
	mux.Handle("POST /admin/alerts/webhooks/test", protect(http.HandlerFunc(ui.testAlertWebhook)))
	mux.Handle("GET /admin/alerts/webhooks/{id}", protect(http.HandlerFunc(ui.alertWebhookDetailPage)))
	mux.Handle("POST /admin/alerts/webhooks/{id}/retry", protect(http.HandlerFunc(ui.retryAlertWebhook)))
	mux.Handle("GET /admin/vehicles", protect(http.HandlerFunc(ui.vehiclesPage)))
	mux.Handle("GET /admin/vehicles/new", protect(http.HandlerFunc(ui.vehicleNewPage)))
	mux.Handle("POST /admin/vehicles", protect(http.HandlerFunc(ui.vehicleCreate)))
	mux.Handle("GET /admin/vehicles/{id}/edit", protect(http.HandlerFunc(ui.vehicleEditPage)))
	mux.Handle("POST /admin/vehicles/{id}", protect(http.HandlerFunc(ui.vehicleUpdate)))
	mux.Handle("POST /admin/vehicles/{id}/deactivate", protect(http.HandlerFunc(ui.vehicleDeactivate)))
	mux.Handle("POST /admin/vehicles/{id}/activate", protect(http.HandlerFunc(ui.vehicleActivate)))
	mux.Handle("GET /admin/users", protect(http.HandlerFunc(ui.usersPage)))
	mux.Handle("GET /admin/users/assignments.csv", protect(http.HandlerFunc(ui.assignmentExport)))
	mux.Handle("GET /admin/users/new", protect(http.HandlerFunc(ui.userNewPage)))
	mux.Handle("POST /admin/users", protect(http.HandlerFunc(ui.userCreate)))
	mux.Handle("GET /admin/users/{id}/edit", protect(http.HandlerFunc(ui.userEditPage)))
	mux.Handle("POST /admin/users/{id}", protect(http.HandlerFunc(ui.userUpdate)))
	mux.Handle("POST /admin/users/{id}/deactivate", protect(http.HandlerFunc(ui.userDeactivate)))
	mux.Handle("POST /admin/users/{id}/activate", protect(http.HandlerFunc(ui.userActivate)))
	mux.Handle("POST /admin/users/{id}/vehicles", protect(http.HandlerFunc(ui.userAssignVehicle)))
	mux.Handle("POST /admin/users/{id}/vehicles/{vehicleID}/remove", protect(http.HandlerFunc(ui.userUnassignVehicle)))
	mux.Handle("GET /admin/driver-setup", protect(http.HandlerFunc(ui.driverSetupPage)))
	mux.Handle("GET /admin/import/{kind}", protect(http.HandlerFunc(ui.importPage)))
	mux.Handle("GET /admin/import/{kind}/template.csv", protect(http.HandlerFunc(ui.importTemplate)))
	mux.Handle("POST /admin/import/{kind}", protect(http.HandlerFunc(ui.importUpload)))
	mux.Handle("POST /admin/import/{kind}/confirm", protect(http.HandlerFunc(ui.importConfirm)))
	mux.Handle("GET /admin/trips", protect(http.HandlerFunc(ui.tripsPage)))
	mux.Handle("GET /admin/trips/{id}", protect(http.HandlerFunc(ui.tripDetailPage)))
	mux.Handle("GET /admin/reports", protect(http.HandlerFunc(ui.reportsPage)))
	mux.Handle("GET /admin/reports/drivers", protect(http.HandlerFunc(ui.reportDriversPage)))
	mux.Handle("GET /admin/reports/drivers/{id}", protect(http.HandlerFunc(ui.reportDriverPage)))
	mux.Handle("GET /admin/health", protect(http.HandlerFunc(ui.healthPage)))
	mux.Handle("GET /admin/health/hourly.csv", protect(http.HandlerFunc(ui.healthHourlyExport)))
	mux.Handle("GET /admin/rider", protect(http.HandlerFunc(ui.riderPage)))
	mux.Handle("POST /admin/trips/{id}/end", protect(http.HandlerFunc(ui.tripEnd)))
	mux.Handle("GET /admin/api-keys", protect(http.HandlerFunc(ui.apiKeysPage)))
	mux.Handle("POST /admin/api-keys", protect(http.HandlerFunc(ui.apiKeyCreate)))
	mux.Handle("POST /admin/api-keys/{id}/deactivate", protect(http.HandlerFunc(ui.apiKeyDeactivate)))
	mux.Handle("GET /admin/audit", protect(http.HandlerFunc(ui.auditPage)))
	mux.Handle("GET /admin/notices", protect(http.HandlerFunc(ui.noticesPage)))
	mux.Handle("GET /admin/notices/new", protect(http.HandlerFunc(ui.noticeNewPage)))
	mux.Handle("POST /admin/notices", protect(http.HandlerFunc(ui.noticeCreate)))
	mux.Handle("POST /admin/notices/reach", protect(http.HandlerFunc(ui.noticeReach)))
	mux.Handle("GET /admin/notices/{id}/edit", protect(http.HandlerFunc(ui.noticeEditPage)))
	mux.Handle("GET /admin/notices/{id}/print", protect(http.HandlerFunc(ui.noticePrintPage)))
	mux.Handle("POST /admin/notices/{id}", protect(http.HandlerFunc(ui.noticeUpdate)))
	mux.Handle("POST /admin/notices/{id}/end", protect(http.HandlerFunc(ui.noticeEnd)))
	// An address under /admin/ that is no page: signed in, the error page
	// says so; signed out, the guard sends the visitor to sign in like any
	// other, which tells them nothing about which pages exist.
	mux.Handle("GET /admin/", protect(http.NotFoundHandler()))
}

func (ui *AdminUI) rootRedirect(w http.ResponseWriter, r *http.Request) {
	if _, ok := adminClaimsFromCookie(r, ui.jwtSecret, ui.tokenChecker); ok {
		http.Redirect(w, r, ui.home(r.Context()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
}

// home is where a signed-in admin starts: the live map, or the welcome on
// the Overview while the server has no vehicle or no driver to show on it.
// A count that fails is logged and the admin goes to the map, which does
// not need it.
func (ui *AdminUI) home(ctx context.Context) string {
	vehicles, err := ui.stats.CountActiveVehicles(ctx)
	if err != nil {
		slog.Error("admin home: count active vehicles", "error", err)
		return "/admin/map"
	}
	drivers, err := ui.stats.CountActiveUsersByRole(ctx, model.RoleDriver)
	if err != nil {
		slog.Error("admin home: count active drivers", "error", err)
		return "/admin/map"
	}
	if needsWelcome(vehicles, drivers) {
		return "/admin/dashboard"
	}
	return "/admin/map"
}

func (ui *AdminUI) loginPage(w http.ResponseWriter, r *http.Request) {
	next := loginNext(r.URL.Query().Get("next"))
	if _, ok := adminClaimsFromCookie(r, ui.jwtSecret, ui.tokenChecker); ok {
		if next == "" {
			next = ui.home(r.Context())
		}
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	ui.renderLogin(w, http.StatusOK, "", "", next)
}

// loginSubmit authenticates the form POST. Failure responses are
// intentionally identical (401 "Invalid email or password.") for a wrong
// password, an unknown email, and a deactivated user, and the bcrypt compare
// against auth.DummyHash on unknown email keeps the timing side-channel
// closed — this mirrors the JSON login handler in internal/auth exactly,
// including checking Active only after the password compare succeeds. A
// failure is noted for the audit log without waiting for its row, to keep it
// closed too.
func (ui *AdminUI) loginSubmit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		ui.renderLogin(w, http.StatusBadRequest, "Invalid form submission.", "", "")
		return
	}
	next := loginNext(r.PostFormValue("next"))
	email := r.PostFormValue("email")
	password := r.PostFormValue("password")
	if email == "" || password == "" {
		ui.renderLogin(w, http.StatusUnprocessableEntity, "Email and password are required.", email, next)
		return
	}
	if !ui.loginLimiter.Allow(httpx.ClientIP(r, ui.cfg.TrustProxy), email) {
		httpx.SetRetryAfter(w, ui.loginLimiter.RetryAfter())
		ui.renderLogin(w, http.StatusTooManyRequests, "Too many attempts, try again shortly.", email, next)
		return
	}
	user, err := ui.users.GetUserByEmail(r.Context(), email)
	if err != nil {
		if errors.Is(err, store.ErrUserNotFound) {
			_ = bcrypt.CompareHashAndPassword(auth.DummyHash, []byte(password))
			ui.renderLogin(w, http.StatusUnauthorized, "Invalid email or password.", email, next)
			return
		}
		slog.Error("admin login: database error", "error", err)
		ui.renderLogin(w, http.StatusInternalServerError, "Something went wrong. Try again.", email, next)
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)); err != nil {
		if errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
			ui.failedSignIns.NoteFailedSignIn(user, httpx.ClientIP(r, ui.cfg.TrustProxy), audit.AuditViaAdmin)
		}
		ui.renderLogin(w, http.StatusUnauthorized, "Invalid email or password.", email, next)
		return
	}
	if !user.Active {
		ui.failedSignIns.NoteFailedSignIn(user, httpx.ClientIP(r, ui.cfg.TrustProxy), audit.AuditViaAdmin)
		ui.renderLogin(w, http.StatusUnauthorized, "Invalid email or password.", email, next)
		return
	}
	// Successful authentication: legitimate logins aren't counted toward the
	// brute-force budget (mirrors auth.HandleLogin).
	ui.loginLimiter.RecordSuccess(httpx.ClientIP(r, ui.cfg.TrustProxy), email)
	if !model.AdminUIRole(user.Role) {
		ui.renderLogin(w, http.StatusForbidden, "Admin access required.", email, next)
		return
	}
	// Before the cookie, so a session is never handed out without its row in
	// the audit log, nor to an account that changed since it was read.
	signedInAt, err := ui.signIns.RecordSignIn(audit.WithSessionActor(r, user, audit.AuditViaAdmin, ui.cfg.TrustProxy), user)
	if errors.Is(err, store.ErrAccountChangedMeanwhile) {
		ui.failedSignIns.NoteFailedSignIn(user, httpx.ClientIP(r, ui.cfg.TrustProxy), audit.AuditViaAdmin)
		ui.renderLogin(w, http.StatusUnauthorized, "Invalid email or password.", email, next)
		return
	}
	if err != nil {
		slog.Error("admin login: failed to record the sign-in in the audit log", "sub", user.ID, "error", err)
		ui.renderLogin(w, http.StatusInternalServerError, "Something went wrong. Try again.", email, next)
		return
	}
	token, err := auth.GenerateJWTIssuedAt(user, ui.jwtSecret, auth.SessionLifetime, signedInAt)
	if err != nil {
		slog.Error("admin login: token generation failed", "error", err)
		ui.renderLogin(w, http.StatusInternalServerError, "Something went wrong. Try again.", email, next)
		return
	}
	setSessionCookie(w, r, token, ui.cfg.TrustProxy)
	auth.RecordLastSeen(r.Context(), ui.users, user.ID, "admin login")
	if next == "" {
		next = ui.home(r.Context())
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// renderLogin renders the login form with the given status (renderInto
// writes the status line after a successful render).
func (ui *AdminUI) renderLogin(w http.ResponseWriter, status int, errMsg, email, next string) {
	renderInto(w, status, ui.tmpl.public, "login.html", "login.html", map[string]interface{}{
		"Title": "Sign in", "Error": errMsg, "Email": email, "Next": next,
	})
}

// logout revokes the session's JWT server-side and clears the cookie. The
// route is deliberately unauthenticated (an expired session must still be
// able to log out), so a cookie that no longer validates is simply cleared.
// If the revocation can't be recorded the token is still live, so the cookie
// is kept and the admin is told, matching POST /api/v1/auth/logout's 500:
// clearing it would only hide a session that someone holding a copy of the
// cookie could still use.
func (ui *AdminUI) logout(w http.ResponseWriter, r *http.Request) {
	if err := revokeSessionCookie(r, ui.jwtSecret, ui.tokenRevoker, ui.cfg.TrustProxy); err != nil {
		slog.Error("admin logout: kept the session, revocation failed", "error", err)
		setFlash(w, "logout_failed")
		http.Redirect(w, r, "/admin/dashboard", http.StatusSeeOther)
		return
	}
	clearSessionCookie(w)
	http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
}

// renderAdmin renders an admin page through the shared base.html layout,
// which pulls in the view's {{define "content"}} block, and threads through
// any pending flash message and the shell's data. takeFlash's clearing
// Set-Cookie must land before the status line is committed, which renderInto
// guarantees by calling WriteHeader(status) only after the template has
// rendered successfully.
func (ui *AdminUI) renderAdmin(w http.ResponseWriter, r *http.Request, status int, view string, data map[string]interface{}) {
	ui.renderAdminWithAlerts(w, r, status, view, data, ui.listAlertsForShell(r))
}

// renderAdminWithAlerts is renderAdmin for a page that has listed the open
// alerts itself, so the shell counts the same list the page shows.
func (ui *AdminUI) renderAdminWithAlerts(w http.ResponseWriter, r *http.Request, status int, view string, data map[string]interface{}, alerts []alerting.AlertEntry) {
	data["Flash"] = takeFlash(w, r)
	data["Shell"] = ui.shell(r, alerts)
	renderInto(w, status, ui.tmpl.admin, view, "base.html", data)
}

// reloadData has the page data renders reload itself every `seconds`
// seconds. The browser keeps an address's fragment (the Alerts page's
// #cleared), and told by a Refresh header to reload such an address it only
// scrolls to it, so the page goes on unchanged. So the page is marked
// instead: app.js reloads it with location.reload(), which asks for it again
// and keeps the reader's place, and without scripts a <noscript> refresh asks
// for the address without its fragment.
func reloadData(r *http.Request, seconds string, data map[string]interface{}) map[string]interface{} {
	data["Reload"] = seconds
	data["ReloadURL"] = reloadURL(r)
	return data
}

// reloadURL is the address r asked for, its query encoded anew, so it can go
// in a header or a refresh as it is.
func reloadURL(r *http.Request) string {
	if q := r.URL.Query().Encode(); q != "" {
		return r.URL.Path + "?" + q
	}
	return r.URL.Path
}

// mapPage renders the live map. A trip's trail was once drawn here with
// ?trip_id=N; it has its own page now, so an old link is sent there. A
// trip_id that is not a positive number can't name a trip and is a 404.
func (ui *AdminUI) mapPage(w http.ResponseWriter, r *http.Request) {
	if raw := r.URL.Query().Get("trip_id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 1 {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "/admin/trips/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
		return
	}
	vehicleID := r.URL.Query().Get("vehicle_id")
	if len(vehicleID) > model.MaxVehicleIDLength || !model.VehicleIDPattern.MatchString(vehicleID) {
		vehicleID = ""
	}
	var vehicleLabel string
	if vehicleID != "" {
		vehicleLabel = ui.vehicleLabel(r.Context(), vehicleID)
	}
	ui.renderAdmin(w, r, http.StatusOK, "map.html", map[string]interface{}{
		"Title":        "Live map",
		"FocusVehicle": vehicleID,
		"FocusLabel":   vehicleLabel,
		"Page":         "map",
		"QuietAfter":   int(ui.alerts.Settings().QuietAfter / time.Second),
		// The on-time window, so the card calls a vehicle early, late or on
		// time as the trip page and the Trips list do
		// (reporting.ReportSettings.Verdict). The page names them
		// data-window-*: html/template reads a data-on* attribute as an event
		// handler and writes its value as script.
		"OnTimeEarly": int(ui.reports.Settings().OnTimeEarly / time.Second),
		"OnTimeLate":  int(ui.reports.Settings().OnTimeLate / time.Second),
		"MapFile":     ui.mapFile,
	})
}

// vehicleLabel is what the live map calls the vehicle id: its label, or the
// id when it has none, as the live answer names it. The map works without the
// label, so a failed read is logged and the id stands in for it too.
func (ui *AdminUI) vehicleLabel(ctx context.Context, id string) string {
	v, err := ui.vehicles.GetVehicle(ctx, id)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			slog.Error("map: get linked vehicle", "vehicle_id", id, "error", err)
		}
		return id
	}
	return cmp.Or(v.Label, id)
}

// humanizeAge renders how long ago t was, the one way every admin page writes
// an age: "just now", then whole seconds, minutes and hours.
func humanizeAge(t time.Time) string {
	return ageText(time.Since(t))
}

// ageText is humanizeAge for an age already worked out.
func ageText(age time.Duration) string {
	switch {
	case age < -model.MaxTimestampSkew:
		return humanizeDuration(-age) + " ahead"
	case age < 2*time.Second:
		return "just now"
	case age < time.Minute:
		return fmt.Sprintf("%d s ago", int(age.Seconds()))
	case age < time.Hour:
		return fmt.Sprintf("%d min ago", int(age.Minutes()))
	default:
		return fmt.Sprintf("%d h ago", int(age.Hours()))
	}
}

// humanizeDuration renders a duration in the same compact style as
// humanizeAge, without the "ago" suffix — used for the feed-health strip's
// staleness threshold.
func humanizeDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case int(d.Minutes())%60 == 0:
		return fmt.Sprintf("%d h", int(d.Hours()))
	default:
		return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
	}
}

// adminPageSize is the number of rows shown per page on the admin list
// pages. Each list is queried with adminPageSize+1 so an extra row past the
// page boundary reveals whether there's a next page (HasMore), without a
// separate COUNT query.
const adminPageSize = 50

// maxAdminPage bounds the ?page= query param so the offset arithmetic can
// never overflow into a negative OFFSET; values past it fall back to page 1.
const maxAdminPage = 1_000_000

// adminPageNumber reads the ?page= param for the admin list pages. A
// missing, non-numeric, or out-of-range value falls back to page 1 rather
// than erroring, since it's a bookmarkable/shareable URL param that's easy
// to hand-edit into something invalid.
func adminPageNumber(q url.Values) int {
	if raw := q.Get("page"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 1 && n <= maxAdminPage {
			return n
		}
	}
	return 1
}

// pagerCount is how many rows a list page shows, for the pager under it.
// The lists know only whether there is a next page, never a total, so the
// pager says "50 vehicles shown" and not "of 213".
type pagerCount struct {
	N    int
	Text string
}

func newPagerCount(n int, one, many string) pagerCount {
	if n == 0 {
		return pagerCount{Text: "No " + many}
	}
	return pagerCount{N: n, Text: countOf(n, one, many)}
}

// searchProblem is why a list page refuses the search q, or "". The API's
// message calls it q, a name the page does not show.
func searchProblem(q string) string {
	if httpx.ValidateListQuery(q) != nil {
		return fmt.Sprintf("Search must be at most %d characters", httpx.MaxFieldLength)
	}
	return ""
}

// adminPageOffset converts a page number into the SQL offset for a page of
// adminPageSize rows. maxAdminPage keeps the result well inside int32, the
// offset type the paged store queries take.
func adminPageOffset(page int) int {
	return (page - 1) * adminPageSize
}

// vehicleRow is a single row in the vehicle list table: the vehicle's
// stored fields plus whatever live state we can join in (its last report
// from the tracker and the open alerts, its driver from the active trips).
type vehicleRow struct {
	ID        string
	Label     string
	AgencyTag string
	Active    bool
	Report    vehicleReport
	Driver    string
}

// Name is what the list calls the vehicle: its label, or its id when it has
// none.
func (v vehicleRow) Name() string { return cmp.Or(v.Label, v.ID) }

// vehicleReport is what the list says about a vehicle's last report. State
// is "live" (heard from within the staleness threshold), "quiet" (an open
// alert says it has gone quiet), "waiting" (on a trip, no report yet) or
// "off" (not on a trip).
type vehicleReport struct {
	State string
	Text  string
}

// vehiclesPageURL builds an /admin/vehicles link preserving the current
// filter values with page set to the given page number, for the prev/next
// pagination links and the show/hide-deactivated toggle. Every filter has to
// be threaded through, or page 2 of a search silently shows unfiltered rows.
func vehiclesPageURL(f store.VehicleFilter, page int) string {
	v := url.Values{}
	if f.IncludeInactive {
		v.Set("include_inactive", "1")
	}
	if f.AgencyTag != "" {
		v.Set("agency_tag", f.AgencyTag)
	}
	if f.Q != "" {
		v.Set("q", f.Q)
	}
	v.Set("page", strconv.Itoa(page))
	return "/admin/vehicles?" + v.Encode()
}

// vehiclesPage renders the vehicle list: one page of vehicles from the
// store, joined with the tracker's live last-seen data and the current
// driver (if any) from the active-trips map. Rows are ordered newest-first
// by the store. Inactive vehicles are hidden unless ?include_inactive=1 is
// set; that filter runs in SQL so a page holds a full page of rows.
// A search that is refused is shown with its error, over an empty list.
func (ui *AdminUI) vehiclesPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query := r.URL.Query()

	q := strings.TrimSpace(query.Get("q"))
	page := adminPageNumber(query)

	filter := store.VehicleFilter{
		IncludeInactive: query.Get("include_inactive") == "1",
		AgencyTag:       strings.TrimSpace(query.Get("agency_tag")),
		Q:               q,
		Limit:           adminPageSize + 1,
		Offset:          int32(adminPageOffset(page)),
	}

	status := http.StatusOK
	var vehicles []store.VehicleResponse
	var err error
	problem := searchProblem(q)
	if problem != "" {
		status = http.StatusBadRequest
	} else if vehicles, err = ui.vehiclePager.ListVehiclesPage(ctx, filter); err != nil {
		slog.Error("vehicles: list vehicles page", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	hasMore := len(vehicles) > adminPageSize
	if hasMore {
		vehicles = vehicles[:adminPageSize]
	}

	total, err := ui.stats.CountActiveVehicles(ctx)
	if err != nil {
		slog.Error("vehicles: count active vehicles", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	tripsByVehicle, err := ui.activeTrips.ListActiveTripsByVehicle(ctx)
	if err != nil {
		slog.Error("vehicles: list active trips by vehicle", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	alerts := ui.listAlertsForShell(r)
	quietFor := make(map[string]string)
	for id, a := range quietVehicles(alerts) {
		quietFor[id] = humanizeDuration(time.Duration(a.DurationSeconds) * time.Second)
	}
	lastSeen := make(map[string]string)
	for _, v := range ui.tracker.ActiveVehicles() {
		lastSeen[v.VehicleID] = humanizeAge(v.UpdatedAt)
	}

	rows := make([]vehicleRow, 0, len(vehicles))
	for _, v := range vehicles {
		row := vehicleRow{ID: v.ID, Label: v.Label, AgencyTag: v.AgencyTag, Active: v.Active}
		trip, onTrip := tripsByVehicle[v.ID]
		if onTrip {
			row.Driver = trip.DriverName
		}
		switch {
		case quietFor[v.ID] != "":
			row.Report = vehicleReport{State: "quiet", Text: "Quiet " + quietFor[v.ID]}
		case lastSeen[v.ID] != "":
			row.Report = vehicleReport{State: "live", Text: lastSeen[v.ID]}
		case onTrip:
			row.Report = vehicleReport{State: "waiting", Text: "No report yet"}
		default:
			row.Report = vehicleReport{State: "off", Text: "Not on a trip"}
		}
		rows = append(rows, row)
	}

	// The show/hide-deactivated link flips only that one filter, so a search
	// in progress survives the toggle.
	toggled := filter
	toggled.IncludeInactive = !filter.IncludeInactive

	ui.renderAdminWithAlerts(w, r, status, "vehicles.html", map[string]interface{}{
		"Title":             "Vehicles",
		"Page":              "vehicles",
		"Headline":          vehiclesHeadline(total, ui.fleetNow(alerts).Reporting),
		"Error":             problem,
		"Total":             total,
		"Filtered":          filter.Q != "" || filter.AgencyTag != "",
		"Vehicles":          rows,
		"IncludeInactive":   filter.IncludeInactive,
		"AgencyTag":         filter.AgencyTag,
		"Q":                 filter.Q,
		"Shown":             newPagerCount(len(rows), "vehicle", "vehicles"),
		"PageNum":           page,
		"HasMore":           hasMore,
		"PrevURL":           vehiclesPageURL(filter, page-1),
		"NextURL":           vehiclesPageURL(filter, page+1),
		"ToggleInactiveURL": vehiclesPageURL(toggled, 1),
	}, alerts)
}

// vehiclesHeadline is the Vehicles page's headline: how many vehicles are
// active and how many of them are reporting now.
func vehiclesHeadline(total, reporting int) string {
	if total == 0 {
		return "No vehicles yet"
	}
	now := "none reporting now"
	if reporting > 0 {
		now = strconv.Itoa(reporting) + " reporting now"
	}
	return countOf(total, "vehicle", "vehicles") + ", " + now
}

// countOf writes n with the singular or plural noun: "1 vehicle", "14
// vehicles".
func countOf(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// vehicleFormData carries the vehicle_form.html template's fields for both
// the create and edit flows (distinguished by IsEdit), including any
// submitted values and validation error to re-render on failure.
type vehicleFormData struct {
	IsEdit    bool
	ID        string
	Label     string
	AgencyTag string
	Error     string
	// ErrorField names the field Error is about ("id"), so the form can mark
	// it; empty when the error is about the submission as a whole.
	ErrorField string
	// Active is whether the vehicle being edited is active, which decides
	// the Deactivate or Activate button. It is nil when that was not read (a
	// new vehicle, or a submission that was refused), and the button is then
	// left off.
	Active *bool
}

// Name is the vehicle's label, or its id when it has none.
func (d vehicleFormData) Name() string { return cmp.Or(d.Label, d.ID) }

// IsActive reports whether the vehicle being edited is known to be active.
func (d vehicleFormData) IsActive() bool { return d.Active != nil && *d.Active }

func (ui *AdminUI) renderVehicleForm(w http.ResponseWriter, r *http.Request, status int, data vehicleFormData) {
	title := "New vehicle"
	switch {
	case data.IsEdit && auth.IsViewer(r):
		title = "Vehicle"
	case data.IsEdit:
		title = "Edit vehicle"
	}
	ui.renderAdmin(w, r, status, "vehicle_form.html", map[string]interface{}{
		"Title":       title,
		"Page":        "vehicles",
		"Form":        data,
		"MaxIDLength": model.MaxVehicleIDLength,
	})
}

// vehicleNewPage renders the blank create-vehicle form.
func (ui *AdminUI) vehicleNewPage(w http.ResponseWriter, r *http.Request) {
	ui.renderVehicleForm(w, r, http.StatusOK, vehicleFormData{})
}

// vehicleCreate validates and saves a new vehicle. It reuses
// api.ValidateNewVehicleID and api.ValidateVehicleText, the JSON API's own
// checks, so form and API validation stay in lockstep, and reports the exact
// same error text on failure. A 422 re-renders the form with the submitted
// values so the admin doesn't have to retype everything.
//
// The insert is a single conditional CreateVehicle (ON CONFLICT DO NOTHING)
// rather than a VehicleExists check followed by UpsertVehicle: the
// check-then-act version had a race window where two concurrent creates with
// the same id both passed the check and the loser silently overwrote (and
// force-reactivated) the winner's vehicle.
func (ui *AdminUI) vehicleCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		ui.renderVehicleForm(w, r, http.StatusBadRequest, vehicleFormData{Error: "Invalid form submission."})
		return
	}
	id := r.PostFormValue("id")
	label := strings.TrimSpace(r.PostFormValue("label"))
	agencyTag := strings.TrimSpace(r.PostFormValue("agency_tag"))

	if err := api.ValidateNewVehicleID(id); err != nil {
		ui.renderVehicleForm(w, r, http.StatusUnprocessableEntity, vehicleFormData{ID: id, Label: label, AgencyTag: agencyTag, Error: err.Error(), ErrorField: "id"})
		return
	}
	if err := api.ValidateVehicleText(label, agencyTag); err != nil {
		ui.renderVehicleForm(w, r, http.StatusUnprocessableEntity, vehicleFormData{ID: id, Label: label, AgencyTag: agencyTag, Error: err.Error()})
		return
	}

	created, err := ui.vehicleCreator.CreateVehicle(r.Context(), id, label, agencyTag)
	if err != nil {
		slog.Error("vehicle create: create vehicle", "vehicle_id", id, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if !created {
		ui.renderVehicleForm(w, r, http.StatusUnprocessableEntity, vehicleFormData{ID: id, Label: label, AgencyTag: agencyTag, Error: "vehicle id already exists", ErrorField: "id"})
		return
	}
	setFlash(w, "vehicle_created")
	http.Redirect(w, r, "/admin/vehicles", http.StatusSeeOther)
}

// vehicleEditPage renders the edit form pre-filled with the vehicle's
// current label/agency tag. An unknown id 404s rather than showing a blank
// or error-banner form.
func (ui *AdminUI) vehicleEditPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	v, err := ui.vehicles.GetVehicle(r.Context(), id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		slog.Error("vehicle edit: get vehicle", "vehicle_id", id, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	ui.renderVehicleForm(w, r, http.StatusOK, vehicleFormData{IsEdit: true, ID: v.ID, Label: v.Label, AgencyTag: v.AgencyTag, Active: &v.Active})
}

// vehicleUpdate saves label/agency_tag edits for an existing vehicle. The id
// is read-only in the form (it's part of the URL, not submitted), and this
// uses UpdateVehicleInfo rather than UpsertVehicle so it never touches the
// active flag.
func (ui *AdminUI) vehicleUpdate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := r.ParseForm(); err != nil {
		ui.renderVehicleForm(w, r, http.StatusBadRequest, vehicleFormData{IsEdit: true, ID: id, Error: "Invalid form submission."})
		return
	}
	label := strings.TrimSpace(r.PostFormValue("label"))
	agencyTag := strings.TrimSpace(r.PostFormValue("agency_tag"))

	if err := api.ValidateVehicleText(label, agencyTag); err != nil {
		ui.renderVehicleForm(w, r, http.StatusUnprocessableEntity, vehicleFormData{IsEdit: true, ID: id, Label: label, AgencyTag: agencyTag, Error: err.Error()})
		return
	}

	if err := ui.vehicleEditor.UpdateVehicleInfo(r.Context(), id, label, agencyTag); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		slog.Error("vehicle update: update info", "vehicle_id", id, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	setFlash(w, "vehicle_updated")
	http.Redirect(w, r, "/admin/vehicles", http.StatusSeeOther)
}

// vehicleDeactivate and vehicleActivate toggle a vehicle's active flag via
// setVehicleActive, sharing the same 404/error/flash/redirect handling.
func (ui *AdminUI) vehicleDeactivate(w http.ResponseWriter, r *http.Request) {
	ui.setVehicleActive(w, r, false, "vehicle_deactivated")
}

func (ui *AdminUI) vehicleActivate(w http.ResponseWriter, r *http.Request) {
	ui.setVehicleActive(w, r, true, "vehicle_activated")
}

func (ui *AdminUI) setVehicleActive(w http.ResponseWriter, r *http.Request, active bool, flashCode string) {
	id := r.PathValue("id")
	if err := ui.vehicleEditor.SetVehicleActive(r.Context(), id, active); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		slog.Error("vehicle set active", "vehicle_id", id, "active", active, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if !active {
		// Leave the feed now, not when the last report goes stale.
		ui.tracker.Remove(id)
	}
	setFlash(w, flashCode)
	http.Redirect(w, r, "/admin/vehicles", http.StatusSeeOther)
}

// userRow is a single row in the user list table: the user's stored fields
// plus how many vehicles are currently assigned to them.
type userRow struct {
	ID           int64
	Name         string
	Email        string
	Initials     string
	Role         string
	Active       bool
	VehicleCount int
	LastSeen     string // "never" when the user has not signed in since it was first recorded
}

// MayDrive is how many vehicles a driver is assigned: "1 vehicle", "3
// vehicles".
func (u userRow) MayDrive() string { return countOf(u.VehicleCount, "vehicle", "vehicles") }

// roleLink is one choice of the Drivers and users page's role filter.
type roleLink struct {
	Label   string
	URL     string
	Current bool
}

// usersHeadline is the Drivers and users page's headline, from the counts of
// active accounts. Viewers are named only when there are some, since most
// servers have none.
func usersHeadline(drivers, admins, viewers int) string {
	if drivers == 0 {
		return "No drivers yet"
	}
	if viewers == 0 {
		return countOf(drivers, "driver", "drivers") + " and " + countOf(admins, "admin", "admins")
	}
	return countOf(drivers, "driver", "drivers") + ", " + countOf(admins, "admin", "admins") + " and " + countOf(viewers, "viewer", "viewers")
}

// usersPageURL builds an /admin/users link preserving the current filter
// values with page set to the given page number, for the prev/next
// pagination links and the active-only toggle. Every filter has to be
// threaded through, or page 2 of a search silently shows unfiltered rows.
func usersPageURL(f store.UserFilter, page int) string {
	v := url.Values{}
	if f.Role != "" {
		v.Set("role", f.Role)
	}
	if f.Q != "" {
		v.Set("q", f.Q)
	}
	if f.Seen != "" {
		v.Set("seen", f.Seen)
	}
	if f.ActiveOnly {
		v.Set("active", "1")
	}
	v.Set("page", strconv.Itoa(page))
	return "/admin/users?" + v.Encode()
}

// usersPage renders the user list: one page of users from the store, each
// joined with its assigned-vehicle count via a per-user
// ListAssignmentsByUser call. This is an N+1 query pattern, but it's fine at
// admin scale (dozens of users, not thousands) and keeps the assignment
// store's query surface simple (no bulk "counts by user" query needed just
// for this list). Paging the list bounds it further: at most adminPageSize
// lookups per request, whatever the table holds.
// A search that is refused is shown with its error, over an empty list.
func (ui *AdminUI) usersPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query := r.URL.Query()

	q := strings.TrimSpace(query.Get("q"))
	role := query.Get("role")
	if !model.ValidUserRoleFilter(role) {
		http.Error(w, "role must be driver, admin or viewer", http.StatusBadRequest)
		return
	}
	seen := query.Get("seen")
	if !model.ValidUserSeenFilter(seen) {
		http.Error(w, "seen must be never, recent or older", http.StatusBadRequest)
		return
	}
	page := adminPageNumber(query)

	filter := store.UserFilter{
		Role:       role,
		Q:          q,
		Seen:       seen,
		ActiveOnly: query.Get("active") == "1",
		Limit:      adminPageSize + 1,
		Offset:     int32(adminPageOffset(page)),
	}

	status := http.StatusOK
	var users []store.UserResponse
	var err error
	problem := searchProblem(q)
	if problem != "" {
		status = http.StatusBadRequest
	} else if users, err = ui.userPager.ListUsersPage(ctx, filter); err != nil {
		slog.Error("users: list users page", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	drivers, err := ui.stats.CountActiveUsersByRole(ctx, model.RoleDriver)
	if err != nil {
		slog.Error("users: count active drivers", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	admins, err := ui.stats.CountActiveUsersByRole(ctx, model.RoleAdmin)
	if err != nil {
		slog.Error("users: count active admins", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	viewers, err := ui.stats.CountActiveUsersByRole(ctx, model.RoleViewer)
	if err != nil {
		slog.Error("users: count active viewers", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	hasMore := len(users) > adminPageSize
	if hasMore {
		users = users[:adminPageSize]
	}

	rows := make([]userRow, 0, len(users))
	for _, u := range users {
		assignments, err := ui.assignments.ListAssignmentsByUser(ctx, u.ID)
		if err != nil {
			slog.Error("users: list assignments", "user_id", u.ID, "error", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		row := userRow{
			ID:           u.ID,
			Name:         u.Name,
			Email:        u.Email,
			Initials:     initials(u.Name, u.Email),
			Role:         u.Role,
			Active:       u.Active,
			VehicleCount: len(assignments),
			LastSeen:     "never",
		}
		if u.LastSeenAt != nil {
			row.LastSeen = formatTripTimestamp(*u.LastSeenAt)
		}
		rows = append(rows, row)
	}

	// Each choice of role flips only the role, so a search in progress
	// survives it, and starts over at page 1.
	roles := make([]roleLink, 0, 4)
	for _, choice := range []struct{ role, label string }{{"", "Everyone"}, {model.RoleDriver, "Drivers"}, {model.RoleAdmin, "Admins"}, {model.RoleViewer, "Viewers"}} {
		f := filter
		f.Role = choice.role
		roles = append(roles, roleLink{Label: choice.label, URL: usersPageURL(f, 1), Current: filter.Role == choice.role})
	}

	// The active-only link flips only that one filter, so a search in
	// progress survives the toggle.
	toggled := filter
	toggled.ActiveOnly = !filter.ActiveOnly

	ui.renderAdmin(w, r, status, "users.html", map[string]interface{}{
		"Title":           "Drivers and users",
		"Page":            "users",
		"Headline":        usersHeadline(drivers, admins, viewers),
		"Error":           problem,
		"Users":           rows,
		"Role":            filter.Role,
		"Roles":           roles,
		"Q":               filter.Q,
		"Seen":            filter.Seen,
		"ActiveOnly":      filter.ActiveOnly,
		"Filtered":        filter.Role != "" || filter.Q != "" || filter.Seen != "" || filter.ActiveOnly,
		"Shown":           newPagerCount(len(rows), "account", "accounts"),
		"PageNum":         page,
		"HasMore":         hasMore,
		"PrevURL":         usersPageURL(filter, page-1),
		"NextURL":         usersPageURL(filter, page+1),
		"ToggleActiveURL": usersPageURL(toggled, 1),
	})
}

// assignmentRow is a single currently-assigned vehicle shown in the user
// edit page's assignments section, with the vehicle's label joined in for
// display (assignments themselves only carry the vehicle id).
type assignmentRow struct {
	VehicleID string
	Label     string
	// Deactivated is a vehicle that stays assigned but is not offered to the
	// driver in the app. It is false for a vehicle whose state is not known:
	// the vehicle list is capped, so it may not hold every assigned vehicle.
	Deactivated bool
}

// Name is the vehicle's label, or its id when it has none.
func (a assignmentRow) Name() string { return cmp.Or(a.Label, a.VehicleID) }

// userFormData carries the user_form.html template's fields for both the
// create and edit flows (distinguished by IsEdit), including any submitted
// values and validation error to re-render on failure. Assignments and
// AvailableVehicles are only populated (and only rendered) in edit mode.
type userFormData struct {
	IsEdit bool
	ID     string
	Name   string
	Email  string
	Role   string
	Error  string
	// ErrorField names the field Error is about ("name", "email", "password"
	// or "role"), so the form can mark it; empty when the error is about the
	// submission as a whole.
	ErrorField string
	// Active is whether the account being edited is active, which decides
	// the Deactivate or Activate button and the setup sheet link. It is nil
	// when that was not read (a new user, or a form re-rendered with an
	// error), and those are then left off.
	Active            *bool
	Assignments       []assignmentRow
	AvailableVehicles []store.VehicleResponse
}

// IsActive reports whether the account being edited is known to be active.
func (d userFormData) IsActive() bool { return d.Active != nil && *d.Active }

func (ui *AdminUI) renderUserForm(w http.ResponseWriter, r *http.Request, status int, data userFormData) {
	title := "New user"
	switch {
	case data.IsEdit && auth.IsViewer(r):
		title = "Account"
	case data.IsEdit:
		title = "Edit user"
	}
	ui.renderAdmin(w, r, status, "user_form.html", map[string]interface{}{
		"Title":             title,
		"Page":              "users",
		"Form":              data,
		"MinPasswordLength": auth.MinPasswordLength,
	})
}

// userNewPage renders the blank create-user form.
func (ui *AdminUI) userNewPage(w http.ResponseWriter, r *http.Request) {
	ui.renderUserForm(w, r, http.StatusOK, userFormData{Role: model.RoleDriver})
}

// userCreate validates and saves a new user. A 422 re-renders the form with
// the submitted name/email/role (but never the password) so the admin
// doesn't have to retype everything.
func (ui *AdminUI) userCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		ui.renderUserForm(w, r, http.StatusBadRequest, userFormData{Error: "Invalid form submission."})
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	email := r.PostFormValue("email")
	password := r.PostFormValue("password")
	role := r.PostFormValue("role")

	// The form marks name/email required client-side, but form submissions
	// aren't trustworthy — enforce it server-side with the same error text as
	// the JSON API (api.HandleCreateUser).
	if err := api.ValidateUserName(name); err != nil {
		ui.renderUserForm(w, r, http.StatusUnprocessableEntity, userFormData{Name: name, Email: email, Role: role, Error: err.Error(), ErrorField: "name"})
		return
	}
	if err := api.ValidateUserEmail(email); err != nil {
		ui.renderUserForm(w, r, http.StatusUnprocessableEntity, userFormData{Name: name, Email: email, Role: role, Error: err.Error(), ErrorField: "email"})
		return
	}
	if err := auth.ValidatePassword(password); err != nil {
		ui.renderUserForm(w, r, http.StatusUnprocessableEntity, userFormData{Name: name, Email: email, Role: role, Error: err.Error(), ErrorField: "password"})
		return
	}
	if !model.ValidUserRole(role) {
		ui.renderUserForm(w, r, http.StatusUnprocessableEntity, userFormData{Name: name, Email: email, Role: role, Error: "role must be driver, admin or viewer", ErrorField: "role"})
		return
	}

	if _, err := ui.userManager.CreateUser(r.Context(), name, email, password, role); err != nil {
		if errors.Is(err, store.ErrDuplicateEmail) {
			ui.renderUserForm(w, r, http.StatusUnprocessableEntity, userFormData{Name: name, Email: email, Role: role, Error: "email already exists", ErrorField: "email"})
			return
		}
		slog.Error("user create: create user", "email", email, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	setFlash(w, "user_created")
	http.Redirect(w, r, "/admin/users", http.StatusSeeOther)
}

// buildUserFormData assembles the edit form's assignments section: the
// user's current assignments joined with vehicle labels, and the active
// vehicles not already assigned to them (candidates for the assign
// dropdown).
func (ui *AdminUI) buildUserFormData(ctx context.Context, id int64, name, email, role string) (userFormData, error) {
	assignments, err := ui.assignments.ListAssignmentsByUser(ctx, id)
	if err != nil {
		return userFormData{}, fmt.Errorf("list assignments: %w", err)
	}
	allVehicles, err := ui.vehicles.ListVehicles(ctx)
	if err != nil {
		return userFormData{}, fmt.Errorf("list vehicles: %w", err)
	}

	byID := make(map[string]store.VehicleResponse, len(allVehicles))
	for _, v := range allVehicles {
		byID[v.ID] = v
	}

	assigned := make(map[string]bool, len(assignments))
	rows := make([]assignmentRow, 0, len(assignments))
	for _, a := range assignments {
		assigned[a.VehicleID] = true
		v, known := byID[a.VehicleID]
		rows = append(rows, assignmentRow{VehicleID: a.VehicleID, Label: v.Label, Deactivated: known && !v.Active})
	}

	available := make([]store.VehicleResponse, 0, len(allVehicles))
	for _, v := range allVehicles {
		if v.Active && !assigned[v.ID] {
			available = append(available, v)
		}
	}

	return userFormData{
		IsEdit:            true,
		ID:                strconv.FormatInt(id, 10),
		Name:              name,
		Email:             email,
		Role:              role,
		Assignments:       rows,
		AvailableVehicles: available,
	}, nil
}

// userEditPage renders the edit form pre-filled with the user's current
// name/email/role and the assignments section. An unknown id 404s rather
// than showing a blank or error-banner form.
func (ui *AdminUI) userEditPage(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	u, err := ui.userManager.GetUser(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrUserNotFound) {
			http.NotFound(w, r)
			return
		}
		slog.Error("user edit: get user", "user_id", id, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	data, err := ui.buildUserFormData(r.Context(), u.ID, u.Name, u.Email, u.Role)
	if err != nil {
		slog.Error("user edit: build form data", "user_id", id, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	data.Active = &u.Active
	ui.renderUserForm(w, r, http.StatusOK, data)
}

// renderUserEditError re-renders the edit form for id with the submitted
// name/email/role values, an error message and the field it is about,
// refetching the current assignments/available-vehicles for the assignments
// section so it isn't blank on a validation failure.
func (ui *AdminUI) renderUserEditError(w http.ResponseWriter, r *http.Request, status int, id int64, name, email, role, field, errMsg string) {
	data, err := ui.buildUserFormData(r.Context(), id, name, email, role)
	if err != nil {
		slog.Error("user edit: rebuild form data", "user_id", id, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	data.Error = errMsg
	data.ErrorField = field
	ui.renderUserForm(w, r, status, data)
}

// userUpdate saves name/email/role edits for an existing user. If the
// password field is non-empty, it's validated the same way as the create
// form and, on success, also written via SetUserPasswordAndRevokeSessions.
// Leaving it blank keeps the current password untouched.
func (ui *AdminUI) userUpdate(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		ui.renderUserForm(w, r, http.StatusBadRequest, userFormData{IsEdit: true, ID: idStr, Error: "Invalid form submission."})
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	email := r.PostFormValue("email")
	role := r.PostFormValue("role")
	password := r.PostFormValue("password")

	// Server-side required checks mirroring the JSON API (api.HandleUpdateUser);
	// the form's client-side `required` attributes aren't trustworthy.
	if err := api.ValidateUserName(name); err != nil {
		ui.renderUserEditError(w, r, http.StatusUnprocessableEntity, id, name, email, role, "name", err.Error())
		return
	}
	if err := api.ValidateUserEmail(email); err != nil {
		ui.renderUserEditError(w, r, http.StatusUnprocessableEntity, id, name, email, role, "email", err.Error())
		return
	}
	if !model.ValidUserRole(role) {
		ui.renderUserEditError(w, r, http.StatusUnprocessableEntity, id, name, email, role, "role", "role must be driver, admin or viewer")
		return
	}
	if password != "" {
		if err := auth.ValidatePassword(password); err != nil {
			ui.renderUserEditError(w, r, http.StatusUnprocessableEntity, id, name, email, role, "password", err.Error())
			return
		}
	}

	// Refuse to demote the last active admin: with no active admin left, no
	// one can sign in to the admin UI (and ADMIN_BOOTSTRAP doesn't recover,
	// since bootstrapAdmin counts existing admins regardless of active flag).
	// The check-then-act window here is acceptable for an admin UI guard.
	current, err := ui.userManager.GetUser(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrUserNotFound) {
			http.NotFound(w, r)
			return
		}
		slog.Error("user update: get user", "user_id", id, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if current.Role == model.RoleAdmin && current.Active && role != model.RoleAdmin {
		admins, err := ui.stats.CountActiveUsersByRole(r.Context(), model.RoleAdmin)
		if err != nil {
			slog.Error("user update: count active admins", "error", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		if admins <= 1 {
			ui.renderUserEditError(w, r, http.StatusUnprocessableEntity, id, name, email, role, "role", "cannot demote the last active admin")
			return
		}
	}

	if _, err := ui.userManager.UpdateUser(r.Context(), id, name, email, role); err != nil {
		if errors.Is(err, store.ErrUserNotFound) {
			http.NotFound(w, r)
			return
		}
		if errors.Is(err, store.ErrDuplicateEmail) {
			ui.renderUserEditError(w, r, http.StatusUnprocessableEntity, id, name, email, role, "email", "email already exists")
			return
		}
		if errors.Is(err, store.ErrViewerWithTrip) {
			ui.renderUserEditError(w, r, http.StatusConflict, id, name, email, role, "role", store.ErrViewerWithTrip.Error())
			return
		}
		if errors.Is(err, store.ErrLastActiveAdmin) {
			ui.renderUserEditError(w, r, http.StatusUnprocessableEntity, id, name, email, role, "role", "cannot demote the last active admin")
			return
		}
		slog.Error("user update: update user", "user_id", id, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	if password != "" {
		// Mirrors api.HandleUpdateUser: a password reset must end the sessions
		// the old password left behind, or a stolen refresh token outlives it.
		if err := ui.userManager.SetUserPasswordAndRevokeSessions(r.Context(), id, password); err != nil {
			if errors.Is(err, store.ErrUserNotFound) {
				http.NotFound(w, r)
				return
			}
			slog.Error("user update: change password and revoke refresh tokens", "user_id", id, "error", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
	}

	setFlash(w, "user_updated")
	http.Redirect(w, r, "/admin/users", http.StatusSeeOther)
}

// userDeactivate and userActivate toggle a user's active flag via
// setUserActive, sharing the same 404/error/flash/redirect handling.
func (ui *AdminUI) userDeactivate(w http.ResponseWriter, r *http.Request) {
	ui.setUserActive(w, r, false, "user_deactivated")
}

func (ui *AdminUI) userActivate(w http.ResponseWriter, r *http.Request) {
	ui.setUserActive(w, r, true, "user_activated")
}

func (ui *AdminUI) setUserActive(w http.ResponseWriter, r *http.Request, active bool, flashCode string) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	// Refuse to deactivate the last active admin: with no active admin left,
	// no one can sign in to the admin UI, and restarting with ADMIN_BOOTSTRAP
	// doesn't recover (bootstrapAdmin counts existing admins regardless of
	// active flag), so the lockout would require manual SQL to undo. The
	// check-then-act window here is acceptable for an admin UI guard.
	if !active {
		target, err := ui.userManager.GetUser(r.Context(), id)
		if err != nil {
			if errors.Is(err, store.ErrUserNotFound) {
				http.NotFound(w, r)
				return
			}
			slog.Error("user set active: get user", "user_id", id, "error", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		if target.Role == model.RoleAdmin && target.Active {
			admins, err := ui.stats.CountActiveUsersByRole(r.Context(), model.RoleAdmin)
			if err != nil {
				slog.Error("user set active: count active admins", "error", err)
				http.Error(w, "internal server error", http.StatusInternalServerError)
				return
			}
			if admins <= 1 {
				http.Error(w, "cannot deactivate the last active admin", http.StatusUnprocessableEntity)
				return
			}
		}
	}
	if err := ui.userManager.SetUserActiveAndRevokeSessions(r.Context(), id, active); err != nil {
		if errors.Is(err, store.ErrUserNotFound) {
			http.NotFound(w, r)
			return
		}
		if errors.Is(err, store.ErrLastActiveAdmin) {
			http.Error(w, "cannot deactivate the last active admin", http.StatusUnprocessableEntity)
			return
		}
		slog.Error("user set active", "user_id", id, "active", active, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	setFlash(w, flashCode)
	http.Redirect(w, r, "/admin/users", http.StatusSeeOther)
}

// userAssignVehicle assigns a vehicle (form field vehicle_id) to the user
// and redirects back to the edit page, where the newly-assigned vehicle now
// shows up in the current-assignments list. An empty vehicle_id is a no-op
// (no flash) rather than attempting an assignment with an empty vehicle id.
//
// CreateAssignment's sentinel errors are mapped the same way the JSON API does
// in api.HandleCreateAssignment (assignment_handlers.go): ErrAssignmentExists
// (a double-submit or a race with another admin) is treated as success — the
// end state is what the admin wanted, so it just redirects without a flash —
// ErrVehicleNotFoundFK and ErrUserNotFoundFK (an account deleted since the
// page loaded) 404 rather than surfacing a raw 500, as does an id no vehicle
// can have, and ErrVehicleInactive (the form only offers active vehicles, so a
// vehicle deactivated since the page loaded) is a 409.
func (ui *AdminUI) userAssignVehicle(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form submission", http.StatusBadRequest)
		return
	}
	vehicleID := r.PostFormValue("vehicle_id")
	if vehicleID != "" {
		if err := api.ValidateVehicleID(vehicleID); err != nil {
			http.NotFound(w, r)
			return
		}
		if _, err := ui.assignments.CreateAssignment(r.Context(), id, vehicleID); err != nil {
			if errors.Is(err, store.ErrVehicleNotFoundFK) || errors.Is(err, store.ErrUserNotFoundFK) {
				http.NotFound(w, r)
				return
			}
			if errors.Is(err, store.ErrVehicleInactive) {
				http.Error(w, "vehicle is inactive", http.StatusConflict)
				return
			}
			if errors.Is(err, store.ErrAssignToViewer) {
				http.Error(w, store.ErrAssignToViewer.Error(), http.StatusConflict)
				return
			}
			if !errors.Is(err, store.ErrAssignmentExists) {
				slog.Error("user assign vehicle", "user_id", id, "vehicle_id", vehicleID, "error", err)
				http.Error(w, "internal server error", http.StatusInternalServerError)
				return
			}
			// ErrAssignmentExists: fall through to the redirect below without
			// a flash — the assignment already exists, which is the state
			// the admin wanted.
		} else {
			setFlash(w, "vehicle_assigned")
		}
	}
	http.Redirect(w, r, "/admin/users/"+idStr+"/edit", http.StatusSeeOther)
}

// userUnassignVehicle removes a vehicle assignment (vehicleID from the URL)
// and redirects back to the edit page. An assignment that's already gone
// (e.g. a double-submitted remove) 404s rather than silently succeeding, and
// one the driver is running a trip on is kept, with a flash saying to end the
// trip first.
func (ui *AdminUI) userUnassignVehicle(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	vehicleID := r.PathValue("vehicleID")
	if err := ui.assignments.DeleteAssignment(r.Context(), id, vehicleID); err != nil {
		if errors.Is(err, store.ErrAssignmentNotFound) {
			http.NotFound(w, r)
			return
		}
		if errors.Is(err, store.ErrAssignmentInUse) {
			setFlash(w, "unassign_on_trip")
			http.Redirect(w, r, "/admin/users/"+idStr+"/edit", http.StatusSeeOther)
			return
		}
		slog.Error("user unassign vehicle", "user_id", id, "vehicle_id", vehicleID, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	setFlash(w, "vehicle_unassigned")
	http.Redirect(w, r, "/admin/users/"+idStr+"/edit", http.StatusSeeOther)
}

// tripRow is a single row in the trips table: a trip's joined display fields
// with its route's badge and headsign from the schedule, and its times on the
// page's clock, ready for the template.
type tripRow struct {
	ID           int64
	VehicleLabel string
	DriverName   string
	Route        tripRoute
	Headsign     string
	GtfsTripID   string
	StartClock   string
	StartDay     string
	// EndClock is empty while the trip is running.
	EndClock string
	Duration string
	Status   string
	Active   bool
}

// formatTripTimestamp renders a time in the admin UI's fixed UTC display
// format, regardless of the server's local timezone.
func formatTripTimestamp(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04") + " UTC"
}

// pageLocation is the clock an admin page writes a trip's times on: the
// agency's when a schedule is loaded, else UTC.
func pageLocation(ix *rider.Index) *time.Location {
	if ix == nil {
		return time.UTC
	}
	return ix.Timezone()
}

// formatDay is the day t falls on, on the page's clock: "17 Nov", with the
// year when it is not now's.
func formatDay(t time.Time, loc *time.Location, now time.Time) string {
	local := t.In(loc)
	if local.Year() != now.In(loc).Year() {
		return local.Format("2 Jan 2006")
	}
	return local.Format("2 Jan")
}

// formatMinutes renders how long something took, rounded to the nearest
// minute: "45 min", "1 h 45 min".
func formatMinutes(d time.Duration) string {
	d = d.Round(time.Minute)
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	switch {
	case h == 0:
		return fmt.Sprintf("%d min", m)
	case m == 0:
		return fmt.Sprintf("%d h", h)
	default:
		return fmt.Sprintf("%d h %d min", h, m)
	}
}

// tripsHeadline is the Trips page's headline, from the count of running
// trips.
func tripsHeadline(running int) string {
	switch running {
	case 0:
		return "No trips are running"
	case 1:
		return "1 trip is running"
	default:
		return strconv.Itoa(running) + " trips are running"
	}
}

// statusLink is one choice of the Trips page's status filter.
type statusLink struct {
	Label   string
	URL     string
	Current bool
	// Count is shown beside the label when it is not zero.
	Count int
}

// tripsPageURL builds a link from another admin page to Trips.
func tripsPageURL(status, vehicleID, q string, page int) string {
	return (tripListFilters{VehicleID: vehicleID, Query: q}).url(status, page)
}

type tripListFilters struct {
	VehicleID string
	RouteID   string
	Query     string
	From      string
	Through   string
}

// url keeps the current filters when paging or changing status.
func (f tripListFilters) url(status string, page int) string {
	v := url.Values{"page": {strconv.Itoa(page)}}
	for key, value := range map[string]string{
		"status": status, "vehicle_id": f.VehicleID, "route_id": f.RouteID, "q": f.Query, "from": f.From, "through": f.Through,
	} {
		if value != "" {
			v.Set(key, value)
		}
	}
	return "/admin/trips?" + v.Encode()
}

func parseTripHistoryDate(raw string) (*time.Time, error) {
	if raw == "" {
		return nil, nil
	}
	date, err := time.Parse(time.DateOnly, raw)
	if err != nil || date.Year() < 1 || date.Format(time.DateOnly) != raw {
		return nil, errors.New("expected a calendar date in YYYY-MM-DD format")
	}
	return &date, nil
}

// check reads the start dates, or says which field is wrong and why.
func (f tripListFilters) check() (from, through *time.Time, field, problem string) {
	if problem := searchProblem(f.Query); problem != "" {
		return nil, nil, "q", problem
	}
	if err := model.ValidateTripField("Route ID", f.RouteID); err != nil {
		return nil, nil, "route_id", err.Error()
	}
	from, err := parseTripHistoryDate(f.From)
	if err != nil {
		return nil, nil, "from", "From: " + err.Error()
	}
	through, err = parseTripHistoryDate(f.Through)
	if err != nil {
		return nil, nil, "through", "Through: " + err.Error()
	}
	if from != nil && through != nil && through.Before(*from) {
		return nil, nil, "through", "Through must be on or after From"
	}
	return from, through, "", ""
}

// tripsPage renders the trip history list: real trips from the store,
// filtered by status, vehicle, route, text and start date, adminPageSize per page.
// status must be ""/active/completed (else 400); an invalid or missing page
// falls back to page 1, as on the other admin list pages. Any other filter that
// is refused is shown with its error, over an empty list.
func (ui *AdminUI) tripsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query := r.URL.Query()

	status := query.Get("status")
	if !model.ValidTripStatus(status) {
		http.Error(w, "status must be active or completed", http.StatusBadRequest)
		return
	}
	filters := tripListFilters{
		VehicleID: query.Get("vehicle_id"),
		RouteID:   strings.TrimSpace(query.Get("route_id")),
		Query:     strings.TrimSpace(query.Get("q")),
		From:      query.Get("from"),
		Through:   query.Get("through"),
	}
	from, through, problemField, problem := filters.check()

	page := adminPageNumber(query)
	ix := ui.reports.Index()
	loc := pageLocation(ix)

	filter := model.TripFilter{
		Status:         status,
		VehicleID:      filters.VehicleID,
		RouteID:        filters.RouteID,
		Q:              filters.Query,
		Limit:          adminPageSize + 1,
		Offset:         adminPageOffset(page),
		StartedFrom:    from,
		StartedThrough: through,
	}
	if from != nil || through != nil {
		filter.StartDateLocation = loc
	}

	code := http.StatusOK
	var trips []model.TripSummary
	var err error
	if problem != "" {
		code = http.StatusBadRequest
	} else if trips, err = ui.trips.ListTrips(ctx, filter); err != nil {
		slog.Error("trips: list trips", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	hasMore := len(trips) > adminPageSize
	if hasMore {
		trips = trips[:adminPageSize]
	}

	running, err := ui.stats.CountActiveTrips(ctx)
	if err != nil {
		slog.Error("trips: count active trips", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	vehicles, err := ui.vehicles.ListVehicles(ctx)
	if err != nil {
		slog.Error("trips: list vehicles", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	// A deactivated vehicle keeps its trips, so it can be picked too, after
	// the active ones.
	sort.Slice(vehicles, func(i, j int) bool {
		if vehicles[i].Active != vehicles[j].Active {
			return vehicles[i].Active
		}
		return vehicles[i].ID < vehicles[j].ID
	})

	now := time.Now()
	// The list is worth more than its lateness lines: End trip is on it. When
	// they cannot be read there are none, and the page is shown without them.
	lateness, err := ui.tripsLateness(ctx, trips, ix, now)
	if err != nil {
		slog.Error("trips: work out lateness", "error", err)
	}
	rows := make([]tripRow, 0, len(trips))
	for _, t := range trips {
		row := tripRow{
			ID:           t.ID,
			VehicleLabel: cmp.Or(t.VehicleLabel, t.VehicleID),
			DriverName:   t.DriverName,
			Route:        routeBadge(ix, t.RouteID),
			GtfsTripID:   t.GtfsTripID,
			StartClock:   t.StartTime.In(loc).Format("15:04"),
			StartDay:     formatDay(t.StartTime, loc, now),
			Status:       t.Status,
			Active:       t.Status == "active",
		}
		if ix != nil {
			if info, ok := ix.Trip(t.GtfsTripID); ok {
				row.Headsign = info.Headsign
			}
		}
		if t.EndTime != nil {
			row.EndClock = t.EndTime.In(loc).Format("15:04")
			row.Duration = formatMinutes(t.EndTime.Sub(t.StartTime))
		} else {
			row.Duration = formatMinutes(now.Sub(t.StartTime)) + " so far"
		}
		rows = append(rows, row)
	}

	// Each choice of status flips only the status, so a search in progress
	// survives it, and starts over at page 1.
	statuses := []statusLink{
		{Label: "All", URL: filters.url("", 1), Current: status == ""},
		{Label: "Running", URL: filters.url("active", 1), Current: status == "active", Count: running},
		{Label: "Completed", URL: filters.url("completed", 1), Current: status == "completed"},
	}

	ui.renderAdmin(w, r, code, "trips.html", map[string]interface{}{
		"Title":      "Trips",
		"Page":       "trips",
		"Headline":   tripsHeadline(running),
		"Timezone":   loc.String(),
		"Error":      problem,
		"ErrorField": problemField,
		"Trips":      rows,
		"Lateness":   lateness,
		"Vehicles":   vehicles,
		"Status":     status,
		"Statuses":   statuses,
		"VehicleID":  filters.VehicleID,
		"RouteID":    filters.RouteID,
		"Q":          filters.Query,
		"From":       filters.From,
		"Through":    filters.Through,
		"Filtered":   status != "" || filters != (tripListFilters{}),
		"Shown":      newPagerCount(len(rows), "trip", "trips"),
		"PageNum":    page,
		"HasMore":    hasMore,
		"PrevURL":    filters.url(status, page-1),
		"NextURL":    filters.url(status, page+1),
	})
}

// tripEnd ends a driver's active trip from the Trips page, for a driver
// locked out by a trip their phone no longer knows about; it mirrors
// api.HandleAdminEndTrip. A trip that had already ended (a stale page, or the
// driver ended it first) is not an error: it is ended, which is what the
// admin wanted, so it gets its own flash and the same redirect, as
// ErrAssignmentExists does in userAssignVehicle.
func (ui *AdminUI) tripEnd(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	sub := api.AdminSub(r)
	trip, err := ui.tripEnder.EndTripByID(r.Context(), id)
	switch {
	case err == nil:
		ui.tracker.RemoveTrip(trip.VehicleID, trip.ID)
		slog.Info("admin ended trip", "trip_id", trip.ID, "driver_id", trip.UserID, "vehicle_id", trip.VehicleID, "admin_sub", sub)
		setFlash(w, "trip_ended")
	case errors.Is(err, store.ErrTripNotActive):
		slog.Warn("admin end trip: trip already ended", "trip_id", id, "admin_sub", sub)
		setFlash(w, "trip_already_ended")
	case errors.Is(err, store.ErrTripNotFound):
		slog.Warn("admin end trip: no trip with this id", "trip_id", id, "admin_sub", sub)
		http.NotFound(w, r)
		return
	default:
		slog.Error("failed to end trip by id", "trip_id", id, "admin_sub", sub, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/admin/trips", http.StatusSeeOther)
}

func (ui *AdminUI) webhookGuard() alertWebhookRetryGuard {
	if ui.alertsGuard != nil {
		return ui.alertsGuard
	}
	if ui.alerts == nil {
		return nil
	}
	return ui.alerts
}

// refuseRetryWithoutWebhook reports whether it turned a retry down because no
// webhook is configured. Nothing would send the post, and moving it to pending
// would take it off the Alerts page.
func (ui *AdminUI) refuseRetryWithoutWebhook(w http.ResponseWriter, r *http.Request) bool {
	guard := ui.webhookGuard()
	if guard != nil && guard.WebhookStatus() != nil {
		return false
	}
	setFlash(w, "webhook_off")
	http.Redirect(w, r, "/admin/alerts", http.StatusSeeOther)
	return true
}

func (ui *AdminUI) retryAlertWebhook(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	if ui.refuseRetryWithoutWebhook(w, r) {
		return
	}
	guard := ui.webhookGuard()
	if ui.alertWebhooks != nil {
		if guard != nil {
			entry, err := ui.alertWebhooks.GetAlertWebhookOutbox(r.Context(), id)
			if err != nil {
				if errors.Is(err, store.ErrWebhookOutboxNotFound) {
					setFlash(w, "webhook_already_gone")
					http.Redirect(w, r, "/admin/alerts", http.StatusSeeOther)
					return
				}
				slog.Error("admin: load alert webhook for retry", "id", id, "error", err)
				http.Error(w, "internal server error", http.StatusInternalServerError)
				return
			}
			// A failed raised post for an alert that is still open but not
			// tracked by the running webhook (common just after restart) may be
			// ended-while-down or still-on; retrying can strand or duplicate it.
			// Leave it alone until the server knows the alert is still on (#1659),
			// or explain when its kind is no longer in ALERT_WEBHOOK_KINDS (#1692).
			if entry.EventType == "raised" && entry.AlertHistoryID != nil && !entry.AlertOver && !guard.KnowsAlertHistoryOpen(*entry.AlertHistoryID) {
				var p struct {
					Kind string `json:"kind"`
				}
				_ = json.Unmarshal(entry.Payload, &p)
				flashCode := "webhook_retry_wait"
				if p.Kind != "" && !guard.WebhookAllowsKind(p.Kind) {
					flashCode = "webhook_kind_off"
				}
				setFlash(w, flashCode)
				http.Redirect(w, r, "/admin/alerts", http.StatusSeeOther)
				return
			}
		}
		n, err := ui.alertWebhooks.RetryFailedAlertWebhook(r.Context(), id)
		if err != nil {
			slog.Error("admin: retry alert webhook failed", "id", id, "error", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		if n == 0 {
			setFlash(w, "webhook_already_gone")
			http.Redirect(w, r, "/admin/alerts", http.StatusSeeOther)
			return
		}
	}
	if guard != nil {
		guard.WakeWebhook()
	}
	setFlash(w, "webhook_retried")
	http.Redirect(w, r, "/admin/alerts", http.StatusSeeOther)
}

func (ui *AdminUI) retryAllAlertWebhooks(w http.ResponseWriter, r *http.Request) {
	if ui.refuseRetryWithoutWebhook(w, r) {
		return
	}
	guard := ui.webhookGuard()
	if ui.alertWebhooks != nil {
		if guard != nil && guard.WebhookInSettleWindow(time.Now()) {
			// Open failed raised posts cannot be safely retried until the server
			// knows whether those alerts are still on (#1659).
			setFlash(w, "webhook_retry_wait")
			http.Redirect(w, r, "/admin/alerts", http.StatusSeeOther)
			return
		}
		n, err := ui.alertWebhooks.RetryAllFailedAlertWebhooks(r.Context())
		if err != nil {
			slog.Error("admin: retry all alert webhooks failed", "error", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		if n == 0 {
			setFlash(w, "webhook_already_gone")
			http.Redirect(w, r, "/admin/alerts", http.StatusSeeOther)
			return
		}
	}
	if guard != nil {
		guard.WakeWebhook()
	}
	setFlash(w, "webhooks_retried")
	http.Redirect(w, r, "/admin/alerts", http.StatusSeeOther)
}

func (ui *AdminUI) testAlertWebhook(w http.ResponseWriter, r *http.Request) {
	if ui.alerts == nil || ui.alerts.WebhookStatus() == nil {
		http.NotFound(w, r)
		return
	}
	result := ui.alerts.SendTestWebhook()
	if ui.alertWebhooks != nil {
		if err := ui.alertWebhooks.RecordAlertWebhookTest(r.Context(), result.Status, result.Plain); err != nil {
			slog.Error("admin: record alert webhook test failed", "error", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
	}
	if result.Plain == "" {
		setFlash(w, fmt.Sprintf("webhook_test_sent:%d", result.Status))
	} else if result.Status == 0 && result.Reason != "" {
		setFlash(w, fmt.Sprintf("webhook_test_failed:0:%s", result.Reason))
	} else {
		setFlash(w, fmt.Sprintf("webhook_test_failed:%d", result.Status))
	}
	http.Redirect(w, r, "/admin/alerts", http.StatusSeeOther)
}
