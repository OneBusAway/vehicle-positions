package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store/db"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newAwayStore is a store whose database is not there: nothing listens on port
// 1. A pool connects only when it is first asked for something.
func newAwayStore(t *testing.T) *Store {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), "postgres://u:p@127.0.0.1:1/db?sslmode=disable&connect_timeout=2")
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return &Store{pool: pool, queries: db.New(pool)}
}

// TestReport_DatabaseAway: a report while the database is away is answered 503,
// which both driver apps keep, at each place that asks it something. They drop
// one answered 500.
func TestReport_DatabaseAway(t *testing.T) {
	token, err := generateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: model.RoleDriver}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	now := strconv.FormatInt(time.Now().Unix(), 10)
	live := `{"vehicle_id":"bus-1","latitude":1,"longitude":2,"timestamp":` + now + `}`
	kept := `{"vehicle_id":"bus-1","points":[{"latitude":1,"longitude":2,"timestamp":` + now + `}]}`
	serve := func(store reportStore, checker TokenChecker, body string) (int, string) {
		limiter := NewVehicleRateLimiter()
		defer limiter.Stop()
		handler := handlePostLocation(store, tracker, limiter)
		if body == kept {
			handler = handlePostLocationHistory(store, limiter)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		requireDriverReports(testSecret, checker)(handler).ServeHTTP(w, req)
		return w.Code, decodeError(t, w)
	}
	away, checked := newAwayStore(t), newFakeRevocations()

	tests := []struct {
		name    string
		store   reportStore
		checker TokenChecker
		body    string
		code    int
		message string
	}{
		{"the sign-in can't be checked", away, away, live, http.StatusServiceUnavailable, "database unavailable"},
		{"the driver can't be authorized", away, checked, live, http.StatusServiceUnavailable, "database unavailable"},
		{"the report can't be saved", saveAway{away}, checked, live, http.StatusServiceUnavailable, "database unavailable"},
		{"a report the database refuses", saveFails{}, checked, live, http.StatusInternalServerError, "failed to save location"},
		{"the sign-in of kept reports can't be checked", away, away, kept, http.StatusServiceUnavailable, "database unavailable"},
		{"kept reports can't be saved", away, checked, kept, http.StatusServiceUnavailable, "database unavailable"},
		{"kept reports the database refuses", saveFails{}, checked, kept, http.StatusInternalServerError, "failed to save location history"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, message := serve(tt.store, tt.checker, tt.body)
			assert.Equal(t, tt.code, code)
			assert.Equal(t, tt.message, message)
		})
	}
}

// reportStore is what both report handlers need.
type reportStore interface {
	model.LocationStore
	LocationHistorySaver
}

// TestServer_DatabaseAway: while the database is away, the whole server answers
// a report 503 and every other route 500, whoever asks. A 503 from the schedule
// tells the apps that the server has none.
func TestServer_DatabaseAway(t *testing.T) {
	away := newAwayStore(t)
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	limiter := NewVehicleRateLimiter()
	t.Cleanup(limiter.Stop)
	mux := newMux(serverStore{away, &noopStore{}}, tracker, limiter, testSecret, testTTLs, time.Now(), nil, nil, false, false, "",
		nil, testCatalog(t), nil, alerting.NewAlertWatcher(&noopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now))

	checked := map[int]int{}
	for _, route := range extractRegisteredRoutes(t) {
		if !route.auth || route.rider {
			continue
		}
		role := model.RoleDriver
		if route.admin {
			role = model.RoleAdmin
		}
		w := serveAs(t, mux, role, route.method, samplePath(t, route.path))
		want := http.StatusInternalServerError
		if strings.HasPrefix(route.path, "/api/v1/locations") {
			want = http.StatusServiceUnavailable
		}
		assert.Equal(t, want, w.Code, "%s: %s", route, w.Body.String())
		checked[want]++
	}
	assert.Equal(t, 2, checked[http.StatusServiceUnavailable], "both report routes were asked")
	assert.Greater(t, checked[http.StatusInternalServerError], 20)
}

// saveAway authorizes every report and saves none, as its database is away.
type saveAway struct{ *Store }

func (saveAway) AuthorizeLocation(context.Context, *model.LocationReport) error { return nil }

// saveFails authorizes every report and has each refused.
type saveFails struct{}

func (saveFails) AuthorizeLocation(context.Context, *model.LocationReport) error { return nil }
func (saveFails) SaveLocation(context.Context, *model.LocationReport) error {
	return &pgconn.PgError{Code: "23514"}
}
func (saveFails) SaveLocationHistory(context.Context, int64, string, []*model.LocationReport) (int, error) {
	return 0, &pgconn.PgError{Code: "23514"}
}

// TestDatabaseAway_FromPostgres: the errors a real server gives, through the
// pool, when it ends a connection, gives up on a query, or refuses one.
func TestDatabaseAway_FromPostgres(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	_, err := store.pool.Exec(ctx, "SELECT pg_terminate_backend(pg_backend_pid())")
	require.Error(t, err)
	assert.True(t, httpx.DatabaseAway(err), "a connection the server ended: %v", err)

	conn := dedicatedConn(t)
	_, err = conn.Exec(ctx, "SET statement_timeout = '10ms'")
	require.NoError(t, err)
	_, err = conn.Exec(ctx, "SELECT pg_sleep(5)")
	require.Error(t, err)
	assert.True(t, httpx.DatabaseAway(err), "a query that took too long: %v", err)

	_, err = store.pool.Exec(ctx, "SELECT 1/0")
	require.Error(t, err)
	assert.False(t, httpx.DatabaseAway(err), "a query it refuses: %v", err)
}
