package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReport_DatabaseAway: a report while the database is away is answered 503,
// which both driver apps keep, at each place that asks it something. They drop
// one answered 500.
func TestReport_DatabaseAway(t *testing.T) {
	token, err := authtest.GenerateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: model.RoleDriver}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	now := strconv.FormatInt(time.Now().Unix(), 10)
	live := `{"vehicle_id":"bus-1","latitude":1,"longitude":2,"timestamp":` + now + `}`
	kept := `{"vehicle_id":"bus-1","points":[{"latitude":1,"longitude":2,"timestamp":` + now + `}]}`
	serve := func(store reportStore, checker store.TokenChecker, body string) (int, string) {
		limiter := auth.NewVehicleRateLimiter()
		defer limiter.Stop()
		handler := HandlePostLocation(store, tracker, limiter)
		if body == kept {
			handler = HandlePostLocationHistory(store, limiter)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		auth.RequireDriverReports(authtest.TestSecret, checker)(handler).ServeHTTP(w, req)
		return w.Code, apitest.DecodeError(t, w)
	}
	away, checked := apitest.NewAwayStore(t), authtest.NewFakeRevocations()

	tests := []struct {
		name    string
		store   reportStore
		checker store.TokenChecker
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

// saveAway authorizes every report and saves none, as its database is away.
type saveAway struct{ *store.Store }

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
