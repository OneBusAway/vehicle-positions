package app

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
