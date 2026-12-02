// Package feedhealthtest holds the feed health test fixtures that the tests
// of more than one package share: a clock the tests move by hand, an hour
// store in memory, and ways to count answers through a FeedHealth as the
// server's routes are counted. It is for tests only, the way net/http/httptest
// is for tests of HTTP handlers.
package feedhealthtest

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
)

// FakeHourStore keeps saved hours in memory, keyed by the hour's start, as
// feed_health_hours does: a save replaces the hour's row. SaveErr and ListErr,
// when set, fail every call of their kind.
type FakeHourStore struct {
	mu      sync.Mutex
	Rows    map[time.Time]feedhealth.HealthHour
	Saves   []feedhealth.HealthHour
	SaveErr error
	ListErr error
}

// NewFakeHourStore is an empty FakeHourStore.
func NewFakeHourStore() *FakeHourStore {
	return &FakeHourStore{Rows: make(map[time.Time]feedhealth.HealthHour)}
}

func (f *FakeHourStore) ListFeedHealthHours(_ context.Context, first, last time.Time) ([]feedhealth.HealthHour, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ListErr != nil {
		return nil, f.ListErr
	}
	out := make([]feedhealth.HealthHour, 0)
	for at := first; !at.After(last); at = at.Add(time.Hour) {
		if row, ok := f.Rows[at]; ok {
			out = append(out, row)
		}
	}
	return out, nil
}

func (f *FakeHourStore) SaveFeedHealthHour(_ context.Context, hour feedhealth.HealthHour) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.SaveErr != nil {
		return f.SaveErr
	}
	f.Saves = append(f.Saves, hour)
	f.Rows[hour.Hour] = hour
	return nil
}

// HealthTestHour is the hour HealthTestStart is in.
var HealthTestHour = time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)

// NewStoredFeedHealth is a feedhealth.FeedHealth on clock that keeps its hours
// in store, started as the server starts it (feedhealth.StartHealthHours). Its
// writer checks once an hour, so a test sees no save until the test ends and
// stops it.
func NewStoredFeedHealth(t *testing.T, clock *HealthTestClock, store feedhealth.HealthHourStore) *feedhealth.FeedHealth {
	t.Helper()
	h := feedhealth.NewFeedHealth(clock.Now)
	writer := feedhealth.StartHealthHours(context.Background(), h, store, time.Hour)
	t.Cleanup(writer.Stop)
	return h
}

// HealthTestClock is a clock the tests move by hand, so minute rollover is
// tested without sleeping. It is safe to read from many goroutines.
type HealthTestClock struct {
	mu sync.Mutex
	t  time.Time
}

// NewHealthTestClock is a HealthTestClock reading t.
func NewHealthTestClock(t time.Time) *HealthTestClock { return &HealthTestClock{t: t} }

// Now is the time the clock reads.
func (c *HealthTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

// Advance moves the clock on by d.
func (c *HealthTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// HealthTestStart is 30 seconds into a minute, so a test that advances by
// whole minutes never lands on a minute boundary by accident.
var HealthTestStart = time.Date(2026, 11, 14, 9, 15, 30, 0, time.UTC)

// SendReport sends a report for vehicleID to path through h.Count, to a handler
// that reads the whole body, as the location handlers do, and answers status.
// vehicle_id comes last in the body, so nothing relies on where it is.
func SendReport(t *testing.T, h *feedhealth.FeedHealth, path, vehicleID string, status int) {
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

// Record counts one answer of status to endpoint, through h.Count, as the
// server's routes are counted. The request is not a live report, so it names
// no vehicle.
func Record(h *feedhealth.FeedHealth, endpoint feedhealth.HealthEndpoint, status int) {
	answer := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
	h.Count(endpoint)(answer).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
}
