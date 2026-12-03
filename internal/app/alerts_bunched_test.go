package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
)

// TestHandleListAlerts_Bunched: the API names the vehicle ahead under
// "ahead", which the live map's card reads.
func TestHandleListAlerts_Bunched(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	b := alertingtest.NewBunchTest(t, now.Add(-4*time.Minute))
	b.Look(b.Report(0, alertingtest.BunchedPair()...), 0)
	b.List(b.Report(4*time.Minute, alertingtest.BunchedPair()...))

	rec := httptest.NewRecorder()
	handleListAlerts(b.W)(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/alerts", nil))

	require.Equal(t, http.StatusOK, rec.Code)
	var resp struct {
		Alerts []map[string]json.RawMessage `json:"alerts"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
	require.Len(t, resp.Alerts, 1)
	assert.JSONEq(t, `"bunched"`, string(resp.Alerts[0]["kind"]))
	assert.JSONEq(t, `{"vehicle_id":"bus-L","vehicle_label":"Bus L","spacing_s":75,"scheduled_gap_s":600}`, string(resp.Alerts[0]["ahead"]))
	_, hasNext := resp.Alerts[0]["next_trip"]
	assert.False(t, hasNext)
}

// TestAdminMapCardReadsTheVehicleAhead pins the live map to the names the
// alerts API writes: the bunched kind, and the vehicle ahead with the
// spacing and the scheduled gap the card's Gap row says. Each expected
// expression is built from the structs' JSON tags, as
// TestAdminMapCardReadsTheStopItIsGiven does for the stop.
func TestAdminMapCardReadsTheVehicleAhead(t *testing.T) {
	h := newTestHandler(t, true)
	req := httptest.NewRequest(http.MethodGet, "/static/js/map.js", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	script := w.Body.String()

	tag := func(of any, field string) string {
		t.Helper()
		f, ok := reflect.TypeOf(of).FieldByName(field)
		require.True(t, ok, "%T has no field %s", of, field)
		return strings.Split(f.Tag.Get("json"), ",")[0]
	}
	entry, ahead := alerting.AlertEntry{}, alerting.AlertAhead{}
	for _, want := range []string{
		alerting.AlertBunched + `: "Bunched"`,
		"al && al." + tag(entry, "Ahead"),
		"formatGap(a." + tag(ahead, "SpacingS") + `) + " behind "`,
		"(a." + tag(ahead, "VehicleLabel") + " || a." + tag(ahead, "VehicleID") + `) + ", every "`,
		"formatGap(a." + tag(ahead, "ScheduledGapS") + ")",
	} {
		assert.True(t, strings.Contains(script, want), "map.js is missing %s", want)
	}
}

func TestAlertsPage_Bunched(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	b := alertingtest.ListedBunch(t, now.Add(-4*time.Minute))
	b.List(b.Report(4*time.Minute, alertingtest.BunchedPair()...))
	mux := newAlertsMux(t, b.W)

	body := getAdminPage(t, mux, "/admin/alerts")

	assert.Contains(t, body, `<article class="card alert-row" data-kind="bunched">`)
	assert.Contains(t, body, assetURL(t, "icons.svg")+"#layers")
	assert.Contains(t, body, `<span class="pill pill-warn">Bunched</span>`)
	assert.Contains(t, body, "1 min 15 s behind Bus L, every 10 min, open since "+now.Add(-4*time.Minute).UTC().Format("15:04")+"</span>")
	assert.Contains(t, body, `data-filter="bunched" aria-pressed="false">Bunched <span class="n">1</span>`)
	assert.Contains(t, body, `<a class="chip" href="/admin/alerts?kind=bunched#cleared">Bunched</a>`)
	assert.Contains(t, body, "or have run under 25% of the scheduled gap behind the vehicle ahead for 3 min on frequent service")
	assert.Contains(t, body, `<a class="btn btn-sm btn-tonal" href="/admin/trips/1">`, "the vehicle behind's trip")
}

func TestAlertsPage_ClearedBunched(t *testing.T) {
	cleared := &fakeClearedAlerts{alerts: []alerting.ClearedAlert{
		clearedAt(alerting.AlertBunched, "bus-12", time.Now().UTC().Add(-time.Hour), 6*time.Minute),
	}}
	mux := newClearedAlertsMux(t, cleared)

	body := getAdminPage(t, mux, "/admin/alerts?kind=bunched")

	assert.Equal(t, alerting.AlertBunched, cleared.kind)
	assert.Equal(t, [][2]string{{"bus-12", "Bunched"}}, clearedRows(body))
	assert.Contains(t, body, `<a class="chip" href="/admin/alerts?kind=bunched#cleared" aria-current="true">Bunched</a>`)
}

// TestOverview_NamesTheVehicleAhead: the Overview's list of the alerts open
// longest says it as the Alerts page does.
func TestOverview_NamesTheVehicleAhead(t *testing.T) {
	a := alertingtest.WebhookAlert(alerting.AlertBunched)
	a.Ahead = &alerting.AlertAhead{VehicleID: "bus-12", VehicleLabel: "Bus 12", SpacingS: 75, ScheduledGapS: 600}

	got := overviewAttentionList([]alerting.AlertEntry{a}, alertingtest.BunchedSettings, nil, time.UTC)

	require.Len(t, got, 1)
	assert.Equal(t, overviewAttention{
		Icon:   "layers",
		Title:  "Bus 7: bunched",
		Detail: "Route R1, 1 min 15 s behind Bus 12, every 10 min",
		URL:    "/admin/trips/7",
	}, got[0])
}
