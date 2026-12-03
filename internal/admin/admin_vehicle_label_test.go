package admin

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A vehicle's label is optional: the vehicle form, the API and the import all
// take a vehicle without one. The Vehicles list, the Overview, Analytics and
// cleared alerts then call it by its id, and so must every other page, or it
// has no name there at all.

func TestTripDetailPage_NoLabelGoesByItsID(t *testing.T) {
	r, _, ix := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	trip, points := fixtureTrip(t, ix, 1)
	trip.VehicleLabel = ""
	mux := newTripDetailMux(t, &apitest.FakeTripTrailStore{Trip: &trip, Points: points}, r)

	body := getAdminPage(t, mux, "/admin/trips/1")
	heading := regexp.MustCompile(`(?s)<h2 class="h1 trip-title">(.*?)<span class="pill`).FindStringSubmatch(body)
	require.NotNil(t, heading, "the page has its heading")
	assert.Equal(t, trip.VehicleID, strings.TrimSpace(heading[1]), "the heading names the vehicle")
}

func TestTripsPage_NoLabelGoesByItsID(t *testing.T) {
	ui := newTestAdminUI(t)
	ui.trips = &apitest.FakeTripLister{Trips: []model.TripSummary{
		{ID: 7, VehicleID: "bus-9", UserID: 2, DriverName: "Asha Patel", RouteID: "12", GtfsTripID: "t-1", StartTime: time.Now().Add(-20 * time.Minute), Status: "active"},
	}}
	wireFakeVehicleStore(ui, newFakeVehicleStore(store.VehicleResponse{ID: "bus-9", Active: true}))
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	body := getAdminPage(t, mux, "/admin/trips")

	cell := regexp.MustCompile(`<td class="hide-phone nowrap">([^<]*)</td>`).FindStringSubmatch(body)
	require.NotNil(t, cell, "the row's Vehicle cell")
	assert.Equal(t, "bus-9", cell[1], "the Vehicle column names the vehicle")
	// On a phone the row's link shows the vehicle and nothing else.
	link := regexp.MustCompile(`<span class="only-phone">([^<]*)</span></a>`).FindStringSubmatch(body)
	require.NotNil(t, link, "the row's link as a phone shows it")
	assert.Equal(t, "bus-9", link[1], "the row's link has a name on a phone")
}

func TestNewAlertRow_NoLabelGoesByItsID(t *testing.T) {
	a := alerting.AlertEntry{
		Kind:  alerting.AlertQuiet,
		Since: time.Now().Add(-6 * time.Minute),
		Trip:  model.TripSummary{ID: 4, VehicleID: "bus-9", DriverName: "Asha Patel", RouteID: "12", Status: "active"},
	}
	row := newAlertRow(a, alertingtest.Settings, nil, time.UTC)
	assert.Equal(t, "bus-9", row.VehicleLabel, "an open alert's card is headed by the vehicle")

	a.Trip.VehicleLabel = "Bus Nine"
	assert.Equal(t, "Bus Nine", newAlertRow(a, alertingtest.Settings, nil, time.UTC).VehicleLabel)
}
