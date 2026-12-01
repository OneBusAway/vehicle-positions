package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeHourStore keeps saved hours in memory, keyed by the hour's start, as
// feed_health_hours does: a save replaces the hour's row. saveErr and listErr,
// when set, fail every call of their kind.
type fakeHourStore struct {
	mu      sync.Mutex
	rows    map[time.Time]feedhealth.HealthHour
	saves   []feedhealth.HealthHour
	saveErr error
	listErr error
}

func newFakeHourStore() *fakeHourStore {
	return &fakeHourStore{rows: make(map[time.Time]feedhealth.HealthHour)}
}

func (f *fakeHourStore) ListFeedHealthHours(_ context.Context, first, last time.Time) ([]feedhealth.HealthHour, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := make([]feedhealth.HealthHour, 0)
	for at := first; !at.After(last); at = at.Add(time.Hour) {
		if row, ok := f.rows[at]; ok {
			out = append(out, row)
		}
	}
	return out, nil
}

func (f *fakeHourStore) SaveFeedHealthHour(_ context.Context, hour feedhealth.HealthHour) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return f.saveErr
	}
	f.saves = append(f.saves, hour)
	f.rows[hour.Hour] = hour
	return nil
}

// healthTestHour is the hour healthTestStart is in.
var healthTestHour = time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)

// newStoredFeedHealth is a feedhealth.FeedHealth on clock that keeps its hours in store.
func newStoredFeedHealth(t *testing.T, clock *healthTestClock, store feedhealth.HealthHourStore) *feedhealth.FeedHealth {
	t.Helper()
	h := feedhealth.NewFeedHealth(clock.now)
	require.NoError(t, h.RestoreHours(context.Background(), store))
	return h
}

// healthTestClock is a clock the tests move by hand, so minute rollover is
// tested without sleeping. It is safe to read from many goroutines.
type healthTestClock struct {
	mu sync.Mutex
	t  time.Time
}

func newHealthTestClock(t time.Time) *healthTestClock { return &healthTestClock{t: t} }

func (c *healthTestClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *healthTestClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// healthTestStart is 30 seconds into a minute, so a test that advances by
// whole minutes never lands on a minute boundary by accident.
var healthTestStart = time.Date(2026, 11, 14, 9, 15, 30, 0, time.UTC)

// sendReport sends a report for vehicleID to path through count, to a handler
// that reads the whole body, as the location handlers do, and answers status.
// vehicle_id comes last in the body, so nothing relies on where it is.
func sendReport(t *testing.T, h *feedhealth.FeedHealth, path, vehicleID string, status int) {
	t.Helper()
	handler := h.Count(feedhealth.HealthReports)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// assert, not require: the concurrent test sends from other goroutines.
		var report model.LocationReport
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&report))
		assert.Equal(t, vehicleID, report.VehicleID, "the handler still reads the whole body")
		httpx.WriteJSON(w, status, nil)
	}))
	body := fmt.Sprintf(`{"latitude":-1.28,"longitude":36.82,"timestamp":1763630000,"vehicle_id":%q}`, vehicleID)
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
}
