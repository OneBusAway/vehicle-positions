package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// newRiderPageMux serves the admin UI with source as the rider service,
// rides as the rides store, and ix as the schedule.
func newRiderPageMux(t *testing.T, source riderPageSource, rides store.RideLister, ix *rider.Index) (*http.ServeMux, *adminUI) {
	t.Helper()
	ui := newTestAdminUI(t)
	ui.rider = source
	ui.rides = rides
	ui.reports = reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return ix }, reportertest.Settings)
	mux := http.NewServeMux()
	registerAdminUI(mux, ui)
	return mux, ui
}

// serverRiderEnv is a rider service for the server's own tests, built as main
// builds one, over an apitest.RiderEnv: its schedule, fake store and trusted
// feed, its clock, and the rider routes on its mux. Unlike riderTestEnv it
// keeps the service's own rate limits, which none of these tests comes near.
type serverRiderEnv struct {
	*apitest.RiderEnv
	svc *api.RiderService
}

func newServerRiderEnv(t *testing.T, ix *rider.Index) *serverRiderEnv {
	t.Helper()
	env := &serverRiderEnv{RiderEnv: apitest.NewRiderEnv(ix)}
	agg := rider.NewAggregator(rider.DefaultThresholds(), ix.Timezone())
	env.svc = api.NewRiderService(env.Store, agg, func() *rider.Index { return ix }, env.Trusted, authtest.TestSecret, time.Hour, false)
	env.svc.SetClock(func() time.Time { return env.Now })
	t.Cleanup(env.svc.Stop)
	api.RegisterRiderRoutes(env.Mux, env.svc, authtest.NewFakeRevocations())
	return env
}

// startedRide is the part of POST /api/v1/rider/rides's answer the server's
// tests read.
type startedRide struct {
	RideID string `json:"ride_id"`
}

func (e *serverRiderEnv) startRide(t *testing.T, token string, body map[string]any) startedRide {
	t.Helper()
	w := e.Do(t, "POST", "/api/v1/rider/rides", token, body)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var resp startedRide
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	return resp
}

// upload sends pts for rideID, and is the answer's state and status code.
func (e *serverRiderEnv) upload(t *testing.T, token, rideID string, pts []map[string]any) (state string, code int) {
	t.Helper()
	w := e.Do(t, "POST", "/api/v1/rider/rides/"+rideID+"/positions", token, map[string]any{"positions": pts})
	var resp struct {
		State string `json:"state"`
	}
	if w.Code == http.StatusOK {
		require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	}
	return resp.State, w.Code
}

// fakeRiderPageSource answers the page with a fixed status.
type fakeRiderPageSource struct {
	status api.RiderStatusResponse
	err    error
}

func (f fakeRiderPageSource) RiderStatus(context.Context) (api.RiderStatusResponse, error) {
	return f.status, f.err
}

func (f fakeRiderPageSource) TripNow(rider.TripKey) (bool, int) { return false, 0 }

// enabledRiderStatus is a status with rider mode on and the schedule loaded.
func enabledRiderStatus() api.RiderStatusResponse {
	return api.RiderStatusResponse{
		Enabled: true,
		GTFS:    &api.RiderGTFSStatus{Source: "gtfs.zip", LoadedAt: "2026-09-02T07:00:00Z", Trips: 4, Shapes: 2, Timezone: "America/Los_Angeles"},
		Riders:  &api.RiderTierCounts{},
		Rides:   &api.RiderRideCounts{},
	}
}

// recordingRideLister is a RideLister that serves rides as the store does
// and remembers what it was asked for.
type recordingRideLister struct {
	rides []store.Ride
	err   error
	calls []string
}

func (f *recordingRideLister) ListRides(_ context.Context, status string, limit, offset int) ([]store.Ride, error) {
	f.calls = append(f.calls, fmt.Sprintf("%s limit=%d offset=%d", status, limit, offset))
	if f.err != nil {
		return nil, f.err
	}
	var out []store.Ride
	for _, r := range f.rides {
		if status == "" || r.Status == status {
			out = append(out, r)
		}
	}
	if offset >= len(out) {
		return nil, nil
	}
	out = out[offset:]
	return out[:min(limit, len(out))], nil
}

// riderRideRows is the page's ride rows, each up to its closing tag.
func riderRideRows(t *testing.T, body string) []string {
	t.Helper()
	var rows []string
	for _, part := range strings.Split(body, `<tr class="ride-row`)[1:] {
		end := strings.Index(part, "</tr>")
		require.GreaterOrEqual(t, end, 0)
		rows = append(rows, part[:end])
	}
	return rows
}

// findRideRow is the one ride row that contains needle.
func findRideRow(t *testing.T, rows []string, needle string) string {
	t.Helper()
	var found []string
	for _, row := range rows {
		if strings.Contains(row, needle) {
			found = append(found, row)
		}
	}
	require.Len(t, found, 1, "one row with %q", needle)
	return found[0]
}

// riderPageSection is the page from the element with id up to the next
// element whose id starts "rider-".
func riderPageSection(t *testing.T, body, id string) string {
	t.Helper()
	marker := `id="` + id + `"`
	start := strings.Index(body, marker)
	require.GreaterOrEqual(t, start, 0, "the page has #%s", id)
	section := body[start:]
	if end := strings.Index(section[len(marker):], `id="rider-`); end >= 0 {
		section = section[:len(marker)+end]
	}
	return section
}

func TestRiderPage_RequiresAdminSession(t *testing.T) {
	mux, _ := newRiderPageMux(t, api.RiderOff{}, &recordingRideLister{}, nil)

	for _, role := range []string{"", "driver"} {
		req := httptest.NewRequest(http.MethodGet, "/admin/rider", nil)
		if role != "" {
			req.AddCookie(cookieFor(t, role))
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		assert.Equal(t, http.StatusSeeOther, w.Code, "role %q", role)
		// Only the path: the login page may carry where to return to.
		to, err := url.Parse(w.Header().Get("Location"))
		require.NoError(t, err)
		assert.Equal(t, "/admin/login", to.Path, "role %q", role)
	}

	assert.Contains(t, getAdminPage(t, mux, "/admin/rider"), "Rider mode is off", "an admin gets the page")
}

func TestRiderPage_Off(t *testing.T) {
	rides := &recordingRideLister{rides: []store.Ride{{ID: "r1", TripID: "T1", Status: "active"}}}
	mux, _ := newRiderPageMux(t, api.RiderOff{}, rides, nil)

	body := getAdminPage(t, mux, "/admin/rider")
	assert.Contains(t, body, `<h2 class="h1">Rider mode is off</h2>`)
	off := riderPageSection(t, body, "rider-off")
	assert.Contains(t, off, "RIDER_MODE_ENABLED=true")
	assert.Contains(t, off, "TRUSTED_GTFS_RT_URLS")
	assert.Contains(t, off, `href="https://github.com/OneBusAway/vehicle-positions/blob/main/docs/configuration.md#rider-mode"`)
	assert.NotContains(t, body, `id="rider-rides"`)
	assert.NotContains(t, body, `id="rider-schedule"`)
	assert.Empty(t, rides.calls, "rides are not listed while rider mode is off")
}

func TestRiderPage_OnWithNoRides(t *testing.T) {
	env := newServerRiderEnv(t, ridertest.LoadFixtureIndex(t))
	mux, _ := newRiderPageMux(t, env.svc, env.Store, env.Index)

	body := getAdminPage(t, mux, "/admin/rider")
	assert.NotContains(t, body, `id="rider-off"`)
	assert.Contains(t, body, "Rider mode is on")

	schedule := riderPageSection(t, body, "rider-schedule")
	assert.Contains(t, schedule, "../rider/testdata/fixture.zip")
	zone := time.Now().In(env.Index.Timezone()).Format("MST")
	assert.Contains(t, schedule, zone+", just now", "loaded, on the agency's clock")
	assert.Contains(t, schedule, `<dt>Trips</dt><dd>4</dd>`, "the schedule's trips")
	assert.Contains(t, schedule, "America/Los_Angeles")

	assert.Contains(t, riderPageSection(t, body, "rider-trusted-feeds"), "No trusted feed is set")
	assert.Contains(t, body, `id="rider-total"><span class="count-up" data-count="0">0</span>`)
	assert.Contains(t, body, `id="rider-active"><span class="count-up" data-count="0">0</span>`)
	assert.Contains(t, body, "No rides yet")
	assert.Empty(t, riderRideRows(t, body))
	assert.Contains(t, body, "Times are America/Los_Angeles time.")
	require.Contains(t, riderPageSection(t, body, "rider-use"), `data-tip="`)
	assert.Contains(t, body, `<div class="tip" id="tip" aria-hidden="true"></div>`, "the chart's bars have the element that shows their tips")

	assert.Contains(t, getAdminPage(t, mux, "/admin/rider?status=active"), "No rides in progress.")
	assert.Contains(t, getAdminPage(t, mux, "/admin/rider?status=ended"), "No ended rides.")
}

func TestRiderPage_ScheduleNotLoaded(t *testing.T) {
	status := enabledRiderStatus()
	status.GTFS = nil
	mux, _ := newRiderPageMux(t, fakeRiderPageSource{status: status}, &recordingRideLister{}, nil)

	body := getAdminPage(t, mux, "/admin/rider")
	assert.Contains(t, riderPageSection(t, body, "rider-schedule"), "The schedule has not loaded yet")
	assert.Contains(t, body, "Times are UTC time.", "no schedule, no agency clock")
}

func TestRiderPage_OnWithRides(t *testing.T) {
	env := newServerRiderEnv(t, ridertest.LoadFixtureIndex(t))
	trustedID, trustedTok := env.Register(t)
	env.Store.Riders[trustedID].Tier = "trusted"
	_, pendingTok := env.Register(t)
	_, endedTok := env.Register(t)

	verified := env.startRide(t, trustedTok, map[string]any{"trip_id": "T1"})
	_, code := env.upload(t, trustedTok, verified.RideID, env.WalkPoints(0, 5))
	require.Equal(t, http.StatusOK, code)
	env.startRide(t, pendingTok, map[string]any{"trip_id": "T1"})
	arrived := env.startRide(t, endedTok, map[string]any{"trip_id": "T3"})
	require.Equal(t, http.StatusOK, env.Do(t, "POST", "/api/v1/rider/rides/"+arrived.RideID+"/end", endedTok, map[string]any{"reason": "arrived"}).Code)

	ended := time.Date(2026, 9, 2, 16, 30, 0, 0, time.UTC)
	env.Store.Riders["r-rejected"] = &store.Rider{ID: "r-rejected", Tier: "blocked"}
	env.Store.Rides["rejected"] = &store.Ride{ID: "rejected", RiderID: "r-rejected", TripID: "T4", StartDate: "20260902", RouteID: "R1",
		Status: "ended", State: "rejected", EndReason: "off_route", PointsTotal: 9, PointsMatched: 2,
		StartedAt: ended.Add(-20 * time.Minute), EndedAt: &ended}

	body := getAdminPage(t, riderEnvMux(t, env), "/admin/rider?status=active")
	assert.Contains(t, body, `id="rider-total"><span class="count-up" data-count="4">4</span>`)
	assert.Contains(t, body, "1 trusted, 1 blocked")
	assert.Contains(t, body, `id="rider-active"><span class="count-up" data-count="2">2</span>`)
	assert.Contains(t, body, `id="rider-publishable"><span class="count-up" data-count="1">1</span>`)
	assert.Contains(t, body, `<a href="/admin/rider?status=active" aria-current="true">In progress</a>`)

	rows := riderRideRows(t, body)
	require.Len(t, rows, 2, "the two rides in progress")
	for _, row := range rows {
		assert.Contains(t, row, `<span class="strong">T1</span><span class="sub">2 Sep 2026</span>`)
		assert.Contains(t, row, `<span class="route" style="background-color: #0077C0; color: #FFFFFF" title="Straight">1</span><span>Straight</span>`, "route R1's badge and name")
		assert.Contains(t, row, `data-label="Riders on trip">1 <span class="pill pill-ok">In the feed</span></td>`, "one rider counts towards T1: the verified one")
		assert.NotContains(t, row, "/admin/trips/", "no driver is on T1")
		assert.NotContains(t, row, "ended ")
	}
	verifiedRow := findRideRow(t, rows, "Verified")
	assert.Contains(t, verifiedRow, `<span class="pill pill-ok">Verified</span>`)
	assert.Contains(t, verifiedRow, "5 of 5")
	assert.Contains(t, verifiedRow, `<span class="muted">No</span>`, "no trusted feed confirmed it")
	pendingRow := findRideRow(t, rows, "Pending")
	assert.Contains(t, pendingRow, `<span class="pill plain">Pending</span>`)
	assert.Contains(t, pendingRow, "0 of 0")

	body = getAdminPage(t, riderEnvMux(t, env), "/admin/rider?status=ended")
	rows = riderRideRows(t, body)
	require.Len(t, rows, 2, "the two ended rides")
	arrivedRow := findRideRow(t, rows, ">T3</span>")
	assert.Contains(t, arrivedRow, "Pending")
	assert.Regexp(t, `<span class="sub">ended \d\d:\d\d, arrived</span>`, arrivedRow)
	assert.Contains(t, arrivedRow, `<span class="route" title="Loop">2</span>`, "route R2 has no colour, so the page's own")
	rejectedRow := findRideRow(t, rows, ">T4</span>")
	assert.Contains(t, rejectedRow, `<span class="pill pill-warn">Rejected</span>`, "amber: a rejected ride is the rider's, not a fault")
	assert.Contains(t, rejectedRow, "2 of 9")
	assert.Contains(t, rejectedRow, `data-label="Started">09:10<span class="sub">ended 09:30, off route</span>`, "on the agency's clock")
	for _, row := range rows {
		assert.NotContains(t, row, "In the feed")
		assert.Contains(t, row, `<td class="num nowrap"></td>`, "no riders on a trip that is over")
	}

	rows = riderRideRows(t, getAdminPage(t, riderEnvMux(t, env), "/admin/rider"))
	assert.Len(t, rows, 4, "with no filter, every ride")
}

// riderEnvMux serves env's rider service and store on the admin UI.
func riderEnvMux(t *testing.T, env *serverRiderEnv) *http.ServeMux {
	t.Helper()
	m, _ := newRiderPageMux(t, env.svc, env.Store, env.Index)
	return m
}

func TestRiderPage_ConfirmedByTrustedFeed(t *testing.T) {
	env := newServerRiderEnv(t, ridertest.LoadFixtureIndex(t))
	_, tok := env.Register(t)
	ride := env.startRide(t, tok, map[string]any{"trip_id": "T1"})
	trip, _ := env.Index.Trip("T1")
	pts := env.WalkPoints(0, 12)
	key := rider.TripKey{TripID: "T1", StartDate: "20260902"}
	env.Trusted.Set(key, rider.TrustedVehicle{VehicleID: "agency-7", Pos: trip.Shape.PointAt(60), Timestamp: env.Now})
	_, code := env.upload(t, tok, ride.RideID, pts)
	require.Equal(t, http.StatusOK, code)

	row := findRideRow(t, riderRideRows(t, getAdminPage(t, riderEnvMux(t, env), "/admin/rider")), ">T1</span>")
	assert.Contains(t, row, "Confirmed")
	assert.NotContains(t, row, "In the feed", "the trusted feed speaks for T1, so the riders' position is left out")
	assert.Contains(t, row, `data-label="Riders on trip">1</td>`, "the rider still counts")
}

func TestRiderPage_TrustedFeeds(t *testing.T) {
	env := newServerRiderEnv(t, ridertest.LoadFixtureIndex(t))
	env.Trusted.FeedHealth = []rider.FeedHealth{
		{URL: "https://agency.example/working", LastSuccess: time.Now().Add(-90 * time.Second), Entities: 12},
		{URL: "https://agency.example/failing", LastSuccess: time.Now().Add(-time.Hour), LastError: "status 503", Entities: 4},
		{URL: "https://agency.example/new"},
	}

	feeds := riderPageSection(t, getAdminPage(t, riderEnvMux(t, env), "/admin/rider"), "rider-trusted-feeds")
	assert.Contains(t, feeds, "Your own drivers' positions always count as trusted.")
	rows := strings.Split(feeds[strings.Index(feeds, "<tbody>"):], "<tr>")[1:]
	require.Len(t, rows, 3)
	row := func(url string) string {
		t.Helper()
		for _, r := range rows {
			if strings.Contains(r, url) {
				return r
			}
		}
		t.Fatalf("no row for %s", url)
		return ""
	}
	working := row("https://agency.example/working")
	assert.Contains(t, working, `<span class="pill pill-ok">Working</span>`)
	assert.Contains(t, working, "1 min ago")
	assert.Contains(t, working, ">12</td>")
	failing := row("https://agency.example/failing")
	assert.Contains(t, failing, `<span class="pill pill-warn">Failing</span>`)
	assert.Contains(t, failing, "status 503")
	assert.Contains(t, failing, "1 h ago", "when it last worked")
	waiting := row("https://agency.example/new")
	assert.Contains(t, waiting, "Not polled yet")
	assert.Contains(t, waiting, "Never")
}

func TestRiderPage_Paging(t *testing.T) {
	var rides []store.Ride
	start := time.Date(2026, 9, 2, 15, 0, 0, 0, time.UTC)
	for i := 0; i < adminPageSize+1; i++ {
		end := start.Add(time.Duration(i) * time.Minute)
		rides = append(rides, store.Ride{ID: fmt.Sprintf("r%d", i), TripID: fmt.Sprintf("trip-%03d", i), Status: "ended", State: "verified", StartedAt: end.Add(-time.Minute), EndedAt: &end})
	}
	store := &recordingRideLister{rides: rides}
	mux, _ := newRiderPageMux(t, fakeRiderPageSource{status: enabledRiderStatus()}, store, nil)

	body := getAdminPage(t, mux, "/admin/rider?status=ended")
	assert.Len(t, riderRideRows(t, body), adminPageSize)
	assert.Contains(t, body, `href="/admin/rider?page=2&amp;status=ended"`, "next keeps the filter")
	assert.NotContains(t, body, "Previous")
	assert.NotContains(t, body, "trip-050")

	body = getAdminPage(t, mux, "/admin/rider?status=ended&page=2")
	page2 := riderRideRows(t, body)
	require.Len(t, page2, 1)
	assert.Contains(t, page2[0], "trip-050")
	assert.Contains(t, body, `href="/admin/rider?page=1&amp;status=ended"`)
	assert.NotContains(t, body, ">Next<")

	assert.Equal(t, []string{
		fmt.Sprintf("ended limit=%d offset=0", adminPageSize+1),
		fmt.Sprintf("ended limit=%d offset=%d", adminPageSize+1, adminPageSize),
	}, store.calls)
}

func TestRiderPage_DefaultsToEveryRide(t *testing.T) {
	store := &recordingRideLister{}
	mux, _ := newRiderPageMux(t, fakeRiderPageSource{status: enabledRiderStatus()}, store, nil)

	body := getAdminPage(t, mux, "/admin/rider")
	assert.Contains(t, body, `<a href="/admin/rider" aria-current="true">All</a><a href="/admin/rider?status=active">In progress</a><a href="/admin/rider?status=ended">Ended</a>`)
	assert.Equal(t, []string{fmt.Sprintf(" limit=%d offset=0", adminPageSize+1)}, store.calls, "the store lists every ride for no status")
}

// TestRiderPage_DriverTripLink: a ride in progress links to the one driver
// trip on its run, which is its scheduled trip on its service date. The
// fixture's T1 leaves at 08:00 and T4 at 10:00, Pacific time; T3 is its
// overnight loop, at 25:00, which is 01:00 the next morning.
func TestRiderPage_DriverTripLink(t *testing.T) {
	ix := ridertest.LoadFixtureIndex(t)
	pacific := ix.Timezone()
	now := time.Now()
	st := &recordingRideLister{rides: []store.Ride{
		{ID: "a", TripID: "T1", StartDate: "20260902", Status: "active", State: "verified", StartedAt: now},
		{ID: "b", TripID: "T4", StartDate: "20260902", Status: "active", State: "verified", StartedAt: now},
		{ID: "c", TripID: "T2", StartDate: "20260905", Status: "active", State: "pending", StartedAt: now},
		{ID: "d", TripID: "T1", StartDate: "20260901", Status: "ended", State: "verified", StartedAt: now, EndedAt: &now},
		// Last night's run of the overnight loop, not yet ended, and tonight's.
		{ID: "e", TripID: "T3", StartDate: "20260901", Status: "active", State: "verified", StartedAt: now},
		{ID: "f", TripID: "T3", StartDate: "20260902", Status: "active", State: "verified", StartedAt: now},
	}}
	mux, ui := newRiderPageMux(t, fakeRiderPageSource{status: enabledRiderStatus()}, st, ix)
	ui.activeTrips = &apitest.FakeActiveTrips{M: map[string]store.ActiveTripInfo{
		"veh-1": {TripID: 42, GtfsTripID: "T1", StartTime: time.Date(2026, 9, 2, 7, 58, 0, 0, pacific)},
		"veh-2": {TripID: 43, GtfsTripID: "T4", StartTime: time.Date(2026, 9, 2, 9, 57, 0, 0, pacific)},
		"veh-3": {TripID: 44, GtfsTripID: "T4", StartTime: time.Date(2026, 9, 2, 9, 59, 0, 0, pacific)},
		// Tonight's run of T3, the service day of 2 September: it leaves at 01:00 on the 3rd.
		"veh-4": {TripID: 45, GtfsTripID: "T3", StartTime: time.Date(2026, 9, 3, 0, 57, 0, 0, pacific)},
		"veh-5": {TripID: 46, RouteID: "R1", StartTime: time.Date(2026, 9, 2, 7, 58, 0, 0, pacific)},
		"veh-6": {TripID: 47, GtfsTripID: "gone-from-the-schedule", StartTime: time.Date(2026, 9, 2, 7, 58, 0, 0, pacific)},
	}}
	row := func(rows []string, trip, day string) string {
		return findRideRow(t, rows, ">"+trip+`</span><span class="sub">`+day+"<")
	}

	rows := riderRideRows(t, getAdminPage(t, mux, "/admin/rider?status=active"))
	require.Len(t, rows, 5)
	assert.Contains(t, row(rows, "T1", "2 Sep 2026"), `href="/admin/trips/42">Driver trip 42</a>`, "one driver runs T1 that day")
	assert.NotContains(t, row(rows, "T4", "2 Sep 2026"), "/admin/trips/", "two drivers run T4, so the rider could be on either")
	assert.NotContains(t, row(rows, "T2", "5 Sep 2026"), "/admin/trips/", "no driver runs T2")
	assert.NotContains(t, row(rows, "T3", "1 Sep 2026"), "/admin/trips/", "the driver on T3 is on tonight's run, not last night's")
	assert.Contains(t, row(rows, "T3", "2 Sep 2026"), `href="/admin/trips/45">Driver trip 45</a>`, "tonight's run of T3")

	ended := riderRideRows(t, getAdminPage(t, mux, "/admin/rider?status=ended"))
	require.Len(t, ended, 1)
	assert.NotContains(t, ended[0], "/admin/trips/", "an ended ride's run is not the one on the road now")

	// With every ride listed, the ended ride on T1 still has no link.
	all := riderRideRows(t, getAdminPage(t, mux, "/admin/rider"))
	require.Len(t, all, 6)
	assert.Contains(t, row(all, "T1", "2 Sep 2026"), `href="/admin/trips/42"`)
	assert.NotContains(t, row(all, "T1", "1 Sep 2026"), "/admin/trips/")
}

// TestRiderPage_DriverTripLinkWithoutASchedule: with no schedule loaded a
// driver trip's run cannot be dated, so no ride is linked to one.
func TestRiderPage_DriverTripLinkWithoutASchedule(t *testing.T) {
	now := time.Now()
	st := &recordingRideLister{rides: []store.Ride{
		{ID: "a", TripID: "T1", StartDate: "20260902", Status: "active", State: "verified", StartedAt: now},
	}}
	mux, ui := newRiderPageMux(t, fakeRiderPageSource{status: enabledRiderStatus()}, st, nil)
	ui.activeTrips = &apitest.FakeActiveTrips{M: map[string]store.ActiveTripInfo{
		"veh-1": {TripID: 42, GtfsTripID: "T1", StartTime: time.Date(2026, 9, 2, 14, 58, 0, 0, time.UTC)},
	}}

	rows := riderRideRows(t, getAdminPage(t, mux, "/admin/rider?status=active"))
	require.Len(t, rows, 1)
	assert.NotContains(t, rows[0], "/admin/trips/")
}

func TestRiderPage_EscapesRiderText(t *testing.T) {
	now := time.Now()
	status := enabledRiderStatus()
	status.GTFS.Source = `<script>alert("source")</script>`
	status.TrustedFeeds = []api.RiderFeedStatus{{URL: `https://feed.example/?q=<script>alert("url")</script>`, LastError: `<img src=x onerror=alert("error")>`}}
	store := &recordingRideLister{rides: []store.Ride{
		{ID: "a", TripID: `<script>alert("trip")</script>`, StartDate: `<b>date</b>`, RouteID: `"><img src=x onerror=alert("route")>`, Status: "ended", State: `<i>state</i>`, EndReason: `<b>reason</b>`, StartedAt: now, EndedAt: &now},
	}}
	mux, _ := newRiderPageMux(t, fakeRiderPageSource{status: status}, store, nil)

	body := getAdminPage(t, mux, "/admin/rider?status=ended")
	for _, raw := range []string{`<script>alert(`, `<img src=x`, `<b>date</b>`, `<b>reason</b>`, `<i>state</i>`} {
		assert.NotContains(t, body, raw)
	}
	for _, escaped := range []string{
		`&lt;script&gt;alert(&#34;trip&#34;)&lt;/script&gt;`,
		`&lt;script&gt;alert(&#34;source&#34;)&lt;/script&gt;`,
		`&lt;script&gt;alert(&#34;url&#34;)&lt;/script&gt;`,
		`&lt;img src=x onerror=alert(&#34;error&#34;)&gt;`,
		`&#34;&gt;&lt;img src=x onerror=alert(&#34;route&#34;)&gt;`,
		`&lt;b&gt;date&lt;/b&gt;`,
		`&lt;b&gt;reason&lt;/b&gt;`,
		`&lt;i&gt;state&lt;/i&gt;`,
	} {
		assert.Contains(t, body, escaped)
	}
}

func TestRiderPage_Errors(t *testing.T) {
	now := time.Now()
	active := []store.Ride{{ID: "a", TripID: "T1", Status: "active", State: "pending", StartedAt: now}}
	tests := []struct {
		name       string
		source     riderPageSource
		rides      store.RideLister
		trips      api.ActiveTripLister
		path       string
		wantStatus int
		wantBody   string
	}{
		{"status fails", fakeRiderPageSource{err: assert.AnError}, &recordingRideLister{}, &apitest.FakeActiveTrips{}, "/admin/rider", http.StatusInternalServerError, serverErrorTitle},
		{"unknown filter", fakeRiderPageSource{status: enabledRiderStatus()}, &recordingRideLister{}, &apitest.FakeActiveTrips{}, "/admin/rider?status=pending", http.StatusBadRequest, "status must be active or ended"},
		{"rides fail", fakeRiderPageSource{status: enabledRiderStatus()}, &recordingRideLister{err: assert.AnError}, &apitest.FakeActiveTrips{}, "/admin/rider", http.StatusInternalServerError, serverErrorTitle},
		{"driver trips fail", fakeRiderPageSource{status: enabledRiderStatus()}, &recordingRideLister{rides: active}, &apitest.ErrActiveTrips{}, "/admin/rider", http.StatusInternalServerError, serverErrorTitle},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mux, ui := newRiderPageMux(t, tc.source, tc.rides, nil)
			ui.activeTrips = tc.trips
			w := requestAdminPage(t, mux, tc.path)
			assert.Equal(t, tc.wantStatus, w.Code)
			assert.Contains(t, w.Body.String(), tc.wantBody)
		})
	}
}

func TestRiderPage_SidebarEntry(t *testing.T) {
	mux, _ := newRiderPageMux(t, api.RiderOff{}, &recordingRideLister{}, nil)

	assert.Equal(t, railLinked, railLink(getAdminPage(t, mux, "/admin/health"), "/admin/rider"), "every admin page links to Rider mode, on or off")
	assert.Equal(t, railOpen, railLink(getAdminPage(t, mux, "/admin/rider"), "/admin/rider"), "the entry is marked on its own page")
}

// TestRiderPage_ServedFromTheRiderService drives the page through newHandler,
// so it reads the rider service main hands the router, and api.RiderOff without
// one.
func TestRiderPage_ServedFromTheRiderService(t *testing.T) {
	env := newServerRiderEnv(t, ridertest.LoadFixtureIndex(t))
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	ll := auth.NewLoginRateLimiter()
	t.Cleanup(ll.Stop)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return env.Index }, reportertest.Settings)
	build := func(svc *api.RiderService) http.Handler {
		h, err := newHandler(&noopStore{}, tracker, nil, ll, ll, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(), adminUIConfig{enabled: true, stalenessThreshold: 5 * time.Minute}, false, "", svc, nil, nil, alerting.NewAlertWatcher(&noopStore{}, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now))
		require.NoError(t, err)
		return h
	}
	get := func(h http.Handler) string {
		req := httptest.NewRequest(http.MethodGet, "/admin/rider", nil)
		req.AddCookie(cookieFor(t, "admin"))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		return w.Body.String()
	}

	assert.Contains(t, get(build(env.svc)), "Rider mode is on")
	assert.Contains(t, get(build(nil)), "Rider mode is off")
}
