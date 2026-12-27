package feedhealth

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

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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

func TestClassifyStatus(t *testing.T) {
	tests := []struct {
		status int
		want   healthOutcome
	}{
		{http.StatusOK, outcomeOK},
		{http.StatusCreated, outcomeOK},
		{http.StatusNoContent, outcomeOK},
		{399, outcomeOK},
		{http.StatusBadRequest, outcomeInvalid},
		{http.StatusConflict, outcomeInvalid},
		{http.StatusRequestEntityTooLarge, outcomeInvalid},
		{http.StatusUnsupportedMediaType, outcomeInvalid},
		{499, outcomeInvalid},
		{http.StatusUnauthorized, outcomeDenied},
		{http.StatusForbidden, outcomeDenied},
		{http.StatusTooManyRequests, outcomeRateLimited},
		{http.StatusInternalServerError, outcomeServerError},
		{http.StatusBadGateway, outcomeServerError},
		{http.StatusServiceUnavailable, outcomeServerError},
	}
	for _, tc := range tests {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			assert.Equal(t, tc.want, classifyStatus(tc.status), "status %d", tc.status)
		})
	}
}

// TestFeedHealth_RecordReadsTheClockUnderTheLock: record reads the minute with
// the lock held, so two answers cannot reach the
// buckets out of order.
func TestFeedHealth_RecordReadsTheClockUnderTheLock(t *testing.T) {
	var h *FeedHealth
	held := false
	h = NewFeedHealth(func() time.Time {
		// NewFeedHealth reads the clock too, before there is a lock to hold.
		if h != nil {
			held = !h.mu.TryLock()
			if !held {
				h.mu.Unlock()
			}
		}
		return healthTestStart
	})

	h.record(HealthReports, http.StatusCreated)

	assert.True(t, held)
}

func TestFeedHealth_CountsLandInTheMinuteTheyHappened(t *testing.T) {
	clock := newHealthTestClock(healthTestStart)
	h := NewFeedHealth(clock.now)

	h.record(HealthReports, http.StatusCreated)
	h.record(HealthReports, http.StatusCreated)
	clock.advance(time.Minute)
	h.record(HealthReports, http.StatusBadRequest)
	h.record(HealthFeed, http.StatusOK)

	snap := h.Snapshot()
	require.Len(t, snap.Minutes, healthWindowMinutes)

	last := snap.Minutes[healthWindowMinutes-1]
	prev := snap.Minutes[healthWindowMinutes-2]
	assert.Equal(t, time.Date(2026, 11, 14, 9, 16, 0, 0, time.UTC), last.Minute, "the last row is the minute in progress")
	assert.Equal(t, time.Date(2026, 11, 14, 9, 15, 0, 0, time.UTC), prev.Minute)
	assert.Equal(t, ReportOutcomes{Invalid: 1}, last.Reports)
	assert.Equal(t, FeedOutcomes{Served: 1}, last.Feed)
	assert.Equal(t, ReportOutcomes{Accepted: 2}, prev.Reports)
	assert.Equal(t, FeedOutcomes{}, prev.Feed)

	assert.Equal(t, time.Date(2026, 11, 14, 8, 17, 0, 0, time.UTC), snap.Minutes[0].Minute, "the first row is 59 minutes before the last")
	assert.Equal(t, ReportOutcomes{Accepted: 2, Invalid: 1}, snap.LastHour.Reports)
	assert.Equal(t, snap.LastHour, snap.Total)
	assert.Equal(t, healthTestStart, snap.Since)
}

func TestFeedHealth_MinutesAreConsecutive(t *testing.T) {
	clock := newHealthTestClock(healthTestStart)
	h := NewFeedHealth(clock.now)

	snap := h.Snapshot()
	require.Len(t, snap.Minutes, healthWindowMinutes)
	for i := 1; i < len(snap.Minutes); i++ {
		assert.Equal(t, time.Minute, snap.Minutes[i].Minute.Sub(snap.Minutes[i-1].Minute), "row %d", i)
	}
}

func TestFeedHealth_AMinuteLeavesTheHourAfterSixtyMinutes(t *testing.T) {
	clock := newHealthTestClock(healthTestStart)
	h := NewFeedHealth(clock.now)
	h.record(HealthReports, http.StatusCreated)

	clock.advance(59 * time.Minute)
	snap := h.Snapshot()
	assert.Equal(t, uint64(1), snap.Minutes[0].Reports.Accepted, "59 minutes on, the report is the oldest row")
	assert.Equal(t, uint64(1), snap.LastHour.Reports.Accepted)

	clock.advance(time.Minute)
	snap = h.Snapshot()
	assert.Equal(t, uint64(0), snap.LastHour.Reports.Accepted, "60 minutes on, the report has left the hour")
	assert.Equal(t, uint64(1), snap.Total.Reports.Accepted, "but it stays in the total")
}

// The ring has one bucket per minute of the hour, so a minute an hour later
// writes to the same bucket. The old counts must be cleared, not added to.
func TestFeedHealth_ReusedBucketStartsFromZero(t *testing.T) {
	clock := newHealthTestClock(healthTestStart)
	h := NewFeedHealth(clock.now)
	h.record(HealthReports, http.StatusCreated)
	h.record(HealthReports, http.StatusCreated)

	clock.advance(healthWindowMinutes * time.Minute)
	h.record(HealthReports, http.StatusBadRequest)

	snap := h.Snapshot()
	assert.Equal(t, ReportOutcomes{Invalid: 1}, snap.Minutes[healthWindowMinutes-1].Reports)
	assert.Equal(t, ReportOutcomes{Invalid: 1}, snap.LastHour.Reports)
	assert.Equal(t, ReportOutcomes{Accepted: 2, Invalid: 1}, snap.Total.Reports)
}

// A bucket left over from an earlier hour, never overwritten because nothing
// came in during its minute since, must read as empty.
func TestFeedHealth_StaleBucketReadsAsEmpty(t *testing.T) {
	clock := newHealthTestClock(healthTestStart)
	h := NewFeedHealth(clock.now)
	h.record(HealthFeed, http.StatusOK)

	clock.advance(3 * time.Hour)
	snap := h.Snapshot()
	assert.Equal(t, FeedOutcomes{}, snap.LastHour.Feed)
	for _, m := range snap.Minutes {
		assert.Equal(t, FeedOutcomes{}, m.Feed, "minute %s", m.Minute)
	}
	assert.Equal(t, FeedOutcomes{Served: 1}, snap.Total.Feed)
}

func TestFeedHealth_ConcurrentRecords(t *testing.T) {
	clock := newHealthTestClock(healthTestStart)
	h := NewFeedHealth(clock.now)

	const workers, each = 16, 250
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range each {
				if i == 0 && j%50 == 0 {
					clock.advance(time.Minute)
				}
				h.record(HealthReports, http.StatusCreated)
				h.record(HealthFeed, http.StatusUnauthorized)
				if j%25 == 0 {
					h.Snapshot()
				}
			}
		}()
	}
	wg.Wait()

	snap := h.Snapshot()
	assert.Equal(t, uint64(workers*each), snap.Total.Reports.Accepted)
	assert.Equal(t, uint64(workers*each), snap.Total.Feed.Refused)
	assert.Equal(t, snap.Total, snap.LastHour, "every record happened within the hour")
}

func TestNewHealthPeriod_MapsEveryOutcome(t *testing.T) {
	var c HealthCounts
	for o := range numHealthOutcomes {
		c[HealthReports][o] = uint64(10 + o)
		c[HealthFeed][o] = uint64(20 + o)
	}

	p := NewHealthPeriod(c)
	assert.Equal(t, ReportOutcomes{Accepted: 10, Invalid: 11, Unauthorized: 12, RateLimited: 13, ServerError: 14, Ignored: 15}, p.Reports)
	// A 429 on the feed is a fetch not served, counted with bad requests.
	assert.Equal(t, FeedOutcomes{Served: 20, Invalid: 21 + 23, Refused: 22, ServerError: 24}, p.Feed)
}

func TestOutcomeTotals(t *testing.T) {
	r := ReportOutcomes{Accepted: 1, Invalid: 2, Unauthorized: 4, RateLimited: 8, ServerError: 16, Ignored: 32}
	assert.Equal(t, uint64(30), r.Rejected(), "an ignored report was not turned away")
	assert.Equal(t, uint64(63), r.Total())

	f := FeedOutcomes{Served: 1, Refused: 2, Invalid: 4, ServerError: 8}
	assert.Equal(t, uint64(15), f.Total())
}

func TestFeedHealthCount_RecordsTheStatusWritten(t *testing.T) {
	tests := []struct {
		name     string
		endpoint HealthEndpoint
		handler  http.HandlerFunc
		want     HealthPeriod
	}{
		{
			name:     "report accepted",
			endpoint: HealthReports,
			handler:  func(w http.ResponseWriter, r *http.Request) { httpx.WriteJSON(w, http.StatusCreated, nil) },
			want:     HealthPeriod{Reports: ReportOutcomes{Accepted: 1}},
		},
		{
			name:     "report invalid",
			endpoint: HealthReports,
			handler:  func(w http.ResponseWriter, r *http.Request) { httpx.WriteJSON(w, http.StatusBadRequest, nil) },
			want:     HealthPeriod{Reports: ReportOutcomes{Invalid: 1}},
		},
		{
			name:     "report wrong content type",
			endpoint: HealthReports,
			handler:  func(w http.ResponseWriter, r *http.Request) { httpx.WriteJSON(w, http.StatusUnsupportedMediaType, nil) },
			want:     HealthPeriod{Reports: ReportOutcomes{Invalid: 1}},
		},
		{
			name:     "report with no running trip",
			endpoint: HealthReports,
			handler:  func(w http.ResponseWriter, r *http.Request) { httpx.WriteJSON(w, http.StatusConflict, nil) },
			want:     HealthPeriod{Reports: ReportOutcomes{Invalid: 1}},
		},
		{
			name:     "report signed out",
			endpoint: HealthReports,
			handler:  func(w http.ResponseWriter, r *http.Request) { httpx.WriteJSON(w, http.StatusUnauthorized, nil) },
			want:     HealthPeriod{Reports: ReportOutcomes{Unauthorized: 1}},
		},
		{
			name:     "report forbidden",
			endpoint: HealthReports,
			handler:  func(w http.ResponseWriter, r *http.Request) { httpx.WriteJSON(w, http.StatusForbidden, nil) },
			want:     HealthPeriod{Reports: ReportOutcomes{Unauthorized: 1}},
		},
		{
			name:     "report rate limited",
			endpoint: HealthReports,
			handler:  func(w http.ResponseWriter, r *http.Request) { httpx.WriteJSON(w, http.StatusTooManyRequests, nil) },
			want:     HealthPeriod{Reports: ReportOutcomes{RateLimited: 1}},
		},
		{
			name:     "report server error",
			endpoint: HealthReports,
			handler:  func(w http.ResponseWriter, r *http.Request) { httpx.WriteJSON(w, http.StatusInternalServerError, nil) },
			want:     HealthPeriod{Reports: ReportOutcomes{ServerError: 1}},
		},
		{
			name:     "feed served with a body and no WriteHeader",
			endpoint: HealthFeed,
			handler:  func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("feed")) },
			want:     HealthPeriod{Feed: FeedOutcomes{Served: 1}},
		},
		{
			name:     "feed served with nothing written",
			endpoint: HealthFeed,
			handler:  func(w http.ResponseWriter, r *http.Request) {},
			want:     HealthPeriod{Feed: FeedOutcomes{Served: 1}},
		},
		{
			name:     "feed refused key",
			endpoint: HealthFeed,
			handler:  func(w http.ResponseWriter, r *http.Request) { httpx.WriteJSON(w, http.StatusUnauthorized, nil) },
			want:     HealthPeriod{Feed: FeedOutcomes{Refused: 1}},
		},
		{
			name:     "feed bad source",
			endpoint: HealthFeed,
			handler:  func(w http.ResponseWriter, r *http.Request) { httpx.WriteJSON(w, http.StatusBadRequest, nil) },
			want:     HealthPeriod{Feed: FeedOutcomes{Invalid: 1}},
		},
		{
			name:     "feed server error",
			endpoint: HealthFeed,
			handler:  func(w http.ResponseWriter, r *http.Request) { httpx.WriteJSON(w, http.StatusInternalServerError, nil) },
			want:     HealthPeriod{Feed: FeedOutcomes{ServerError: 1}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := NewFeedHealth(newHealthTestClock(healthTestStart).now)
			handler := h.Count(tc.endpoint)(tc.handler)

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))

			snap := h.Snapshot()
			assert.Equal(t, tc.want, snap.LastHour)
			assert.Equal(t, tc.want, snap.Total)
		})
	}
}

// The wrapper must pass the response through untouched: the client still gets
// the status and body the handler wrote.
func TestFeedHealthCount_PassesTheResponseThrough(t *testing.T) {
	h := NewFeedHealth(newHealthTestClock(healthTestStart).now)
	handler := h.Count(HealthReports)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate limit exceeded"})
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))

	assert.Equal(t, http.StatusTooManyRequests, rec.Code)
	assert.JSONEq(t, `{"error":"rate limit exceeded"}`, rec.Body.String())
}

func TestHandleFeedHealth(t *testing.T) {
	clock := newHealthTestClock(healthTestStart)
	h := NewFeedHealth(clock.now)
	h.record(HealthReports, http.StatusCreated)
	h.record(HealthFeed, http.StatusUnauthorized)

	rec := httptest.NewRecorder()
	HandleFeedHealth(h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/health", nil))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))

	var body struct {
		Since    string `json:"since"`
		LastHour struct {
			Reports map[string]uint64 `json:"reports"`
			Feed    map[string]uint64 `json:"feed"`
		} `json:"last_hour"`
		Total struct {
			Reports map[string]uint64 `json:"reports"`
			Feed    map[string]uint64 `json:"feed"`
		} `json:"total"`
		Minutes []struct {
			Minute  string            `json:"minute"`
			Reports map[string]uint64 `json:"reports"`
			Feed    map[string]uint64 `json:"feed"`
		} `json:"minutes"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))

	assert.Equal(t, "2026-11-14T09:15:30Z", body.Since)
	wantReports := map[string]uint64{"accepted": 1, "ignored": 0, "invalid": 0, "unauthorized": 0, "rate_limited": 0, "server_error": 0}
	wantFeed := map[string]uint64{"served": 0, "refused": 1, "invalid": 0, "server_error": 0}
	assert.Equal(t, wantReports, body.LastHour.Reports)
	assert.Equal(t, wantFeed, body.LastHour.Feed)
	assert.Equal(t, wantReports, body.Total.Reports)
	assert.Equal(t, wantFeed, body.Total.Feed)
	require.Len(t, body.Minutes, healthWindowMinutes)
	assert.Equal(t, "2026-11-14T09:15:00Z", body.Minutes[healthWindowMinutes-1].Minute)
	assert.Equal(t, wantReports, body.Minutes[healthWindowMinutes-1].Reports)
}

// sendReport sends a report for vehicleID to path through count, to a handler
// that reads the whole body, as the location handlers do, and answers status.
// vehicle_id comes last in the body, so nothing relies on where it is.
func sendReport(t *testing.T, h *FeedHealth, path, vehicleID string, status int) {
	t.Helper()
	handler := h.Count(HealthReports)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// assert, not require: the concurrent test sends from other goroutines.
		var report model.LocationReport
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&report))
		assert.Equal(t, vehicleID, report.VehicleID, "the handler still reads the whole body")
		httpx.WriteJSON(w, status, nil)
	}))
	body := fmt.Sprintf(`{"latitude":-1.28,"longitude":36.82,"timestamp":1763630000,"vehicle_id":%q}`, vehicleID)
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
}

// vehiclesByMinute is how many vehicles each minute of the hour counts,
// oldest first.
func vehiclesByMinute(h *FeedHealth) []int {
	minutes := h.Snapshot().Minutes
	out := make([]int, 0, len(minutes))
	for _, m := range minutes {
		out = append(out, m.Vehicles)
	}
	return out
}

func TestFeedHealth_AVehicleCountsOnceAMinute(t *testing.T) {
	clock := newHealthTestClock(healthTestStart)
	h := NewFeedHealth(clock.now)

	sendReport(t, h, liveReportPath, "bus-1", http.StatusCreated)
	clock.advance(10 * time.Second)
	sendReport(t, h, liveReportPath, "bus-1", http.StatusCreated)
	vehicles := vehiclesByMinute(h)
	assert.Equal(t, 1, vehicles[healthWindowMinutes-1], "two reports from one vehicle in a minute count once")

	sendReport(t, h, liveReportPath, "bus-2", http.StatusCreated)
	vehicles = vehiclesByMinute(h)
	assert.Equal(t, 2, vehicles[healthWindowMinutes-1], "two vehicles count twice")

	clock.advance(20 * time.Second)
	sendReport(t, h, liveReportPath, "bus-1", http.StatusCreated)
	vehicles = vehiclesByMinute(h)
	assert.Equal(t, []int{2, 1}, vehicles[healthWindowMinutes-2:], "the next minute counts it again")
	assert.Equal(t, uint64(4), h.Snapshot().LastHour.Reports.Accepted, "every report still counts as accepted")
}

// A report the server turned away does not make its vehicle one reporting,
// nor does a history upload: its points are the phone's offline backlog.
func TestFeedHealth_OnlyAcceptedLiveReportsCountAVehicle(t *testing.T) {
	h := NewFeedHealth(newHealthTestClock(healthTestStart).now)

	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusConflict, http.StatusTooManyRequests, http.StatusInternalServerError} {
		sendReport(t, h, liveReportPath, "bus-1", status)
	}
	sendReport(t, h, "/api/v1/locations/history", "bus-2", http.StatusCreated)

	assert.Equal(t, make([]int, healthWindowMinutes), vehiclesByMinute(h))
	assert.Equal(t, uint64(1), h.Snapshot().LastHour.Reports.Accepted)
}

// The live route answers 200, not 201, for a report whose fix it ignored. That
// is not an accepted report and not a vehicle reporting: the feed has no
// position from it, and Alerts shows the vehicle as gone quiet.
func TestFeedHealth_AnIgnoredLiveReportIsNotAccepted(t *testing.T) {
	clock := newHealthTestClock(healthTestStart)
	store := newFakeHourStore()
	h := newStoredFeedHealth(t, clock, store)

	sendReport(t, h, liveReportPath, "bus-1", http.StatusOK)
	sendReport(t, h, liveReportPath, "bus-1", http.StatusOK)

	snap := h.Snapshot()
	assert.Equal(t, ReportOutcomes{Ignored: 2}, snap.LastHour.Reports)
	assert.Equal(t, ReportOutcomes{Ignored: 2}, snap.Total.Reports)
	assert.Equal(t, make([]int, healthWindowMinutes), vehiclesByMinute(h), "an ignored report does not count its vehicle")

	sendReport(t, h, liveReportPath, "bus-1", http.StatusCreated)
	assert.Equal(t, ReportOutcomes{Accepted: 1, Ignored: 2}, h.Snapshot().LastHour.Reports)
	assert.Equal(t, 1, vehiclesByMinute(h)[healthWindowMinutes-1], "the report the server took does")

	// The hour keeps the count when it closes.
	clock.advance(time.Hour)
	h.record(HealthFeed, http.StatusOK)
	h.saveClosedHours(context.Background())
	assert.Equal(t, []HealthHour{{Hour: healthTestHour, Reports: ReportOutcomes{Accepted: 1, Ignored: 2}, Vehicles: 1}}, store.saved())
}

// Only the live route ignores a report. A 200 from the history upload, or
// from the feed, is the success it always was.
func TestFeedHealth_A200ElsewhereIsStillASuccess(t *testing.T) {
	h := NewFeedHealth(newHealthTestClock(healthTestStart).now)

	sendReport(t, h, "/api/v1/locations/history", "bus-1", http.StatusOK)
	h.Count(HealthFeed)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, liveReportPath, nil))

	snap := h.Snapshot()
	assert.Equal(t, ReportOutcomes{Accepted: 1}, snap.LastHour.Reports)
	assert.Equal(t, FeedOutcomes{Served: 1}, snap.LastHour.Feed)
}

func TestFeedHealth_VehiclesLeaveTheHourAfterSixtyMinutes(t *testing.T) {
	clock := newHealthTestClock(healthTestStart)
	h := NewFeedHealth(clock.now)
	sendReport(t, h, liveReportPath, "bus-1", http.StatusCreated)
	sendReport(t, h, liveReportPath, "bus-2", http.StatusCreated)

	clock.advance(59 * time.Minute)
	assert.Equal(t, 2, vehiclesByMinute(h)[0], "still the oldest minute of the hour")

	clock.advance(time.Minute)
	assert.Equal(t, make([]int, healthWindowMinutes), vehiclesByMinute(h), "an hour on, the minute has left")

	// The minute an hour on reuses the bucket, and starts it from nothing.
	sendReport(t, h, liveReportPath, "bus-1", http.StatusCreated)
	assert.Equal(t, 1, vehiclesByMinute(h)[healthWindowMinutes-1])
}

func TestFeedHealth_ConcurrentVehicles(t *testing.T) {
	h := NewFeedHealth(newHealthTestClock(healthTestStart).now)

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 50 {
				sendReport(t, h, liveReportPath, fmt.Sprintf("bus-%d", (g+i)%10), http.StatusCreated)
			}
		}()
	}
	wg.Wait()

	assert.Equal(t, 10, vehiclesByMinute(h)[healthWindowMinutes-1])
	assert.Equal(t, uint64(400), h.Snapshot().LastHour.Reports.Accepted)
}

// TestHandleFeedHealth_VehiclesEachMinute: the health answer carries how many
// vehicles had a live report accepted in each minute, as the Health page draws
// it.
func TestHandleFeedHealth_VehiclesEachMinute(t *testing.T) {
	clock := newHealthTestClock(healthTestStart)
	h := NewFeedHealth(clock.now)
	sendReport(t, h, "/api/v1/locations", "bus-1", http.StatusCreated)
	sendReport(t, h, "/api/v1/locations", "bus-1", http.StatusCreated)
	clock.advance(time.Minute)
	sendReport(t, h, "/api/v1/locations", "bus-1", http.StatusCreated)
	sendReport(t, h, "/api/v1/locations", "bus-2", http.StatusCreated)

	rec := httptest.NewRecorder()
	HandleFeedHealth(h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/health", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	var body struct {
		Minutes []map[string]json.RawMessage `json:"minutes"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Minutes, healthWindowMinutes)
	last := healthWindowMinutes - 1
	assert.Equal(t, "0", string(body.Minutes[0]["vehicles"]), "a minute with no reports counts no vehicles")
	assert.Equal(t, "1", string(body.Minutes[last-1]["vehicles"]), "a vehicle counts once in its minute")
	assert.Equal(t, "2", string(body.Minutes[last]["vehicles"]))
}

func TestAcceptedReportAndVehicleShareTheHourBoundary(t *testing.T) {
	before := time.Date(2026, 11, 14, 9, 59, 59, 0, time.UTC)
	after := before.Add(time.Second)
	now := before
	h := NewFeedHealth(func() time.Time {
		at := now
		now = after
		return at
	})
	now = before
	sendReport(t, h, liveReportPath, "boundary-bus", http.StatusCreated)
	minutes := h.Snapshot().Minutes
	accepted := minutes[len(minutes)-2]
	next := minutes[len(minutes)-1]
	require.Equal(t, uint64(1), accepted.Reports.Accepted)
	assert.Equal(t, 1, accepted.Vehicles)
	assert.Zero(t, next.Vehicles)
}
