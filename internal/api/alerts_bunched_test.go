package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestHandleListAlerts_Bunched: the API names the vehicle ahead under
// "ahead", which the live map's card reads.
func TestHandleListAlerts_Bunched(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	b := alertingtest.NewBunchTest(t, now.Add(-4*time.Minute))
	b.Look(b.Report(0, alertingtest.BunchedPair()...), 0)
	b.List(b.Report(4*time.Minute, alertingtest.BunchedPair()...))

	rec := httptest.NewRecorder()
	HandleListAlerts(b.W)(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/alerts", nil))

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
