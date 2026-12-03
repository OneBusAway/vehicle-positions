package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every response goes through httpx.RequestLogger, and through feedhealth.FeedHealth.Count on
// the report and feed routes; a handler behind them can still move its write
// deadline.
func TestStatusRecorder_KeepsTheWriteDeadline(t *testing.T) {
	want := time.Now().Add(time.Minute)
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		require.NoError(t, http.NewResponseController(w).SetWriteDeadline(want))
	})
	for name, h := range map[string]http.Handler{
		"requestLogger": httpx.RequestLogger(handler),
		"feed health":   feedhealth.NewFeedHealth(time.Now).Count(feedhealth.HealthReports)(handler),
	} {
		w := &admintest.DeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/", nil))
		assert.Equal(t, want, w.Deadline, "%s: the deadline reached the writer underneath", name)
	}
}
