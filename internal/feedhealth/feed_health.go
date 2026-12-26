package feedhealth

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
)

// healthWindowMinutes is how many one-minute buckets the feed health ring
// keeps: the last hour, counting the minute in progress. The ring is a fixed
// array, so memory stays the same however busy the server is.
const healthWindowMinutes = 60

// liveReportPath is the route of a live position report, the one whose
// vehicles the Health page counts. A history upload is the phone's offline
// backlog, positions from earlier that never reach the feed, so it does not
// make its vehicle one reporting now.
const liveReportPath = "/api/v1/locations"

// HealthEndpoint names a group of routes whose responses are counted together.
type HealthEndpoint int

const (
	// HealthReports is a driver phone sending positions: POST
	// /api/v1/locations and POST /api/v1/locations/history.
	HealthReports HealthEndpoint = iota
	// HealthFeed is a consumer fetching GET /gtfs-rt/vehicle-positions, GET
	// /gtfs-rt/trip-updates or GET /gtfs-rt/service-alerts, in either format.
	HealthFeed
	numHealthEndpoints
)

// healthOutcome is what became of one request, read from its status code.
type healthOutcome int

const (
	outcomeOK healthOutcome = iota
	outcomeInvalid
	outcomeDenied
	outcomeRateLimited
	outcomeServerError
	// outcomeIgnored is a live report the server answered and dropped, its
	// fix too coarse to use (api.HandlePostLocation). Only a report has it.
	outcomeIgnored
	numHealthOutcomes
)

// classifyStatus sorts a response status into an outcome. Every 4xx that is
// not an auth refusal or a rate limit counts as invalid: on the report routes
// that is a malformed body (400), the wrong Content-Type (415) and a report
// that does not match the driver's running trip (409).
func classifyStatus(status int) healthOutcome {
	switch {
	case status >= 500:
		return outcomeServerError
	case status == http.StatusTooManyRequests:
		return outcomeRateLimited
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return outcomeDenied
	case status >= 400:
		return outcomeInvalid
	default:
		return outcomeOK
	}
}

// reportOutcome is classifyStatus for a report, with the one answer a status
// class does not tell apart: the live route answers 201 for a report it took
// and 200 for one it ignored, and only the first is an accepted report.
func reportOutcome(live bool, status int) healthOutcome {
	if live && status == http.StatusOK {
		return outcomeIgnored
	}
	return classifyStatus(status)
}

// HealthCounts is how many responses each endpoint gave, by outcome.
type HealthCounts [numHealthEndpoints][numHealthOutcomes]uint64

// Add adds o's counts to c.
func (c *HealthCounts) Add(o HealthCounts) {
	for e := range c {
		for k := range c[e] {
			c[e][k] += o[e][k]
		}
	}
}

// healthBucket holds one minute's counts. minute is the Unix minute they
// belong to; a bucket whose minute is not the one being read holds counts
// from an hour or more ago and reads as empty.
type healthBucket struct {
	minute int64
	counts HealthCounts
	// vehicles is how many vehicles had a live report accepted in the minute,
	// each counted once.
	vehicles int
}

// FeedHealth counts report and feed responses in memory, per minute for the
// last hour, per hour, and in total since the server started. The minutes and
// the total start again at a restart; each hour is saved when it closes (see
// feed_health_hours.go).
type FeedHealth struct {
	now   func() time.Time
	since time.Time

	// saving is held while closed hours are saved, so each is saved once. It
	// is taken before mu, which is not held during a save.
	saving sync.Mutex

	mu     sync.Mutex
	ring   [healthWindowMinutes]healthBucket
	totals HealthCounts
	// feedTypeTotals are process-lifetime counts for the individual feeds.
	feedTypeTotals [len(feedTypes)][numHealthOutcomes]uint64
	// lastMinute is the minute each vehicle last had a live report accepted,
	// so a minute counts a vehicle once however often it reports. It holds one
	// entry per vehicle that has reported since the server started, which only
	// the fleet's own vehicles can, so it is bounded by the fleet.
	lastMinute map[string]int64
	// hour is the hour in progress, and closed the hours since that are not
	// saved yet, oldest first.
	hour   hourTally
	closed []hourTally
	// store keeps the closed hours; nil keeps them in memory only.
	store HealthHourStore
}

// NewFeedHealth counts from now on, reading the time from now.
func NewFeedHealth(now func() time.Time) *FeedHealth {
	start := now()
	return &FeedHealth{
		now:        now,
		since:      start,
		lastMinute: make(map[string]int64),
		hour:       hourTally{hour: unixHour(start)},
	}
}

func unixMinute(t time.Time) int64 { return t.Unix() / 60 }

// record counts a response to endpoint with status, in its minute and hour.
func (h *FeedHealth) record(endpoint HealthEndpoint, status int) {
	h.recordOutcome(endpoint, classifyStatus(status))
}

// recordOutcome counts one response to endpoint, in its minute and hour.
func (h *FeedHealth) recordOutcome(endpoint HealthEndpoint, outcome healthOutcome) {
	h.mu.Lock()
	defer h.mu.Unlock()
	// The minute is read under the lock, as in recordVehicle, so two answers
	// cannot reach the buckets out of order.
	minute := unixMinute(h.now())
	h.bucket(minute).counts[endpoint][outcome]++
	h.tally(minute / 60).counts[endpoint][outcome]++
	h.totals[endpoint][outcome]++
}

// recordVehicle counts vehicleID in the minute its live report was accepted
// in, unless it already counts there.
func (h *FeedHealth) recordVehicle(vehicleID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	// The minute is read under the lock, so two reports cannot reach the map
	// out of order and count a vehicle twice in a minute.
	minute := unixMinute(h.now())
	last, seen := h.lastMinute[vehicleID]
	if seen && last >= minute {
		return
	}
	h.lastMinute[vehicleID] = minute
	h.bucket(minute).vehicles++
	if !seen || last/60 < minute/60 {
		h.tally(minute/60).vehicles++
	}
}

// bucket is minute's bucket, emptied first when it still holds an older
// minute. The caller holds h.mu.
func (h *FeedHealth) bucket(minute int64) *healthBucket {
	b := &h.ring[minute%healthWindowMinutes]
	if b.minute != minute {
		*b = healthBucket{minute: minute}
	}
	return b
}

// count wraps a route so every response it writes is counted under endpoint.
// It goes outside the auth middleware, so a refused token or key is counted
// too. A handler that never calls WriteHeader has answered 200.
//
// A live report names its vehicle in the body, so count keeps a copy of what
// the handler reads and, when the handler accepts the report, counts the
// vehicle_id in it. A report the handler ignored is not an accepted one and
// does not count its vehicle: the feed has no position from it. The auth
// middleware refuses a request before anything reads its body, so a refused
// one costs no copy.
func (h *FeedHealth) Count(endpoint HealthEndpoint) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rec := &httpx.StatusRecorder{ResponseWriter: w, Status: http.StatusOK}
			var body bytes.Buffer
			live := endpoint == HealthReports && r.URL.Path == liveReportPath
			if live {
				r.Body = struct {
					io.Reader
					io.Closer
				}{io.TeeReader(r.Body, &body), r.Body}
			}
			next.ServeHTTP(rec, r)
			outcome := classifyStatus(rec.Status)
			if endpoint == HealthFeed {
				h.countFeedType(r.URL.Path, outcome)
			}
			if endpoint == HealthReports {
				outcome = reportOutcome(live, rec.Status)
			}
			h.recordOutcome(endpoint, outcome)
			if live && outcome == outcomeOK {
				var report struct {
					VehicleID string `json:"vehicle_id"`
				}
				if json.Unmarshal(body.Bytes(), &report) == nil && report.VehicleID != "" {
					h.recordVehicle(report.VehicleID)
				}
			}
		})
	}
}

// ReportOutcomes is what became of the position reports driver phones sent.
type ReportOutcomes struct {
	Accepted uint64 `json:"accepted"`
	// Ignored is the live reports the server answered and dropped, their fix
	// too coarse to use. The phone was not refused, and the server took no
	// position: they are neither accepted nor rejected.
	Ignored      uint64 `json:"ignored"`
	Invalid      uint64 `json:"invalid"`
	Unauthorized uint64 `json:"unauthorized"`
	RateLimited  uint64 `json:"rate_limited"`
	ServerError  uint64 `json:"server_error"`
}

// Total is every report sent, accepted or not.
func (r ReportOutcomes) Total() uint64 { return r.Accepted + r.Ignored + r.Rejected() }

// Rejected is every report the server did not accept, for whatever reason.
func (r ReportOutcomes) Rejected() uint64 {
	return r.Invalid + r.Unauthorized + r.RateLimited + r.ServerError
}

// FeedOutcomes is what became of consumers' fetches of the GTFS-RT feed.
type FeedOutcomes struct {
	Served      uint64 `json:"served"`
	Refused     uint64 `json:"refused"`
	Invalid     uint64 `json:"invalid"`
	ServerError uint64 `json:"server_error"`
}

// Total is every fetch, served or not.
func (f FeedOutcomes) Total() uint64 { return f.Served + f.Refused + f.Invalid + f.ServerError }

// HealthPeriod is the counts for one stretch of time.
type HealthPeriod struct {
	Reports ReportOutcomes `json:"reports"`
	Feed    FeedOutcomes   `json:"feed"`
}

// NewHealthPeriod is c as what became of the reports and of the feed fetches.
func NewHealthPeriod(c HealthCounts) HealthPeriod {
	r := c[HealthReports]
	return HealthPeriod{
		Reports: ReportOutcomes{
			Accepted:     r[outcomeOK],
			Ignored:      r[outcomeIgnored],
			Invalid:      r[outcomeInvalid],
			Unauthorized: r[outcomeDenied],
			RateLimited:  r[outcomeRateLimited],
			ServerError:  r[outcomeServerError],
		},
		Feed: newFeedOutcomes(c[HealthFeed]),
	}
}

func newFeedOutcomes(counts [numHealthOutcomes]uint64) FeedOutcomes {
	return FeedOutcomes{
		Served:      counts[outcomeOK],
		Refused:     counts[outcomeDenied],
		Invalid:     counts[outcomeInvalid] + counts[outcomeRateLimited],
		ServerError: counts[outcomeServerError],
	}
}

// HealthMinute is one minute's counts, keyed by the minute's start.
type HealthMinute struct {
	Minute  time.Time      `json:"minute"`
	Reports ReportOutcomes `json:"reports"`
	Feed    FeedOutcomes   `json:"feed"`
	// Vehicles is how many vehicles had a live report accepted in the
	// minute, each counted once.
	Vehicles int `json:"vehicles"`
}

// FeedHealthResponse is the body of GET /api/v1/admin/health, and what the
// admin pages render.
type FeedHealthResponse struct {
	// Since is when counting started: the server's start.
	Since time.Time `json:"since"`
	// LastHour sums Minutes.
	LastHour HealthPeriod `json:"last_hour"`
	Total    HealthPeriod `json:"total"`
	// Minutes is the last hour, oldest first, ending with the minute in
	// progress. Every minute is listed, with zeros where nothing came in.
	Minutes []HealthMinute `json:"minutes"`
	// Hours is the last 24 hours, or 7 days, oldest first, ending with the
	// hour in progress. Every hour is listed, with zeros where nothing came in
	// or nothing was saved. It is empty when the saved hours could not be
	// read, and HoursError says so.
	Hours      []HealthHour `json:"hours"`
	HoursError string       `json:"hours_error,omitempty"`
}

// Snapshot is the counts since start-up and for each minute of the last hour.
func (h *FeedHealth) Snapshot() FeedHealthResponse {
	// Read under the lock with the ring, so a report landing in the next
	// minute cannot overwrite the oldest bucket between the two.
	h.mu.Lock()
	current := unixMinute(h.now())
	ring, totals := h.ring, h.totals
	h.mu.Unlock()

	resp := FeedHealthResponse{
		Since:   h.since.UTC(),
		Total:   NewHealthPeriod(totals),
		Minutes: make([]HealthMinute, 0, healthWindowMinutes),
		Hours:   make([]HealthHour, 0),
	}
	var hour HealthCounts
	for minute := current - healthWindowMinutes + 1; minute <= current; minute++ {
		var bucket healthBucket
		if b := ring[minute%healthWindowMinutes]; b.minute == minute {
			bucket = b
		}
		hour.Add(bucket.counts)
		period := NewHealthPeriod(bucket.counts)
		resp.Minutes = append(resp.Minutes, HealthMinute{
			Minute:   time.Unix(minute*60, 0).UTC(),
			Reports:  period.Reports,
			Feed:     period.Feed,
			Vehicles: bucket.vehicles,
		})
	}
	resp.LastHour = NewHealthPeriod(hour)
	return resp
}

// HandleFeedHealth serves the report and feed counts as JSON, with the hours
// of the day, or of the week when ?days=7.
func HandleFeedHealth(health *FeedHealth) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		days, ok := ParseHealthDays(r)
		if !ok {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "days must be 1 or 7"})
			return
		}
		httpx.WriteJSON(w, http.StatusOK, health.Report(r.Context(), days))
	}
}
