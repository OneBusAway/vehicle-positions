package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// TestAlertsPage_AFailedPostKeepsToItsColumns: in the table of failed webhook
// posts, every value is under its own heading and Retry is under Actions.
func TestAlertsPage_AFailedPostKeepsToItsColumns(t *testing.T) {
	b := admintest.OpenBrowser(t)
	ui := newTestAdminUI(t)
	cfg := alertingtest.ConfigFor(t, alertingtest.NewWebhookReceiver(t, http.StatusOK))
	ui.alerts = alertingtest.QuietWatcher()
	stop := alerting.StartAlertJobs(&admintest.NoopStore{}, ui.alerts, func() *rider.Index { return nil }, &cfg, alertingtest.WebhookTiming())
	t.Cleanup(stop)
	_, err := ui.alertWebhooks.(*admintest.NoopStore).EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
		EventType: "raised",
		Payload:   []byte(`{"event":"raised","kind":"quiet","vehicle_id":"v-7","vehicle_label":"Vehicle 7"}`),
		Status:    "failed",
		Attempts:  4,
		LastError: "answered 500",
		CreatedAt: alertingtest.AlertT0,
	})
	require.NoError(t, err)
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	RegisterAdminUI(mux, ui)
	site := httptest.NewServer(mux)
	defer site.Close()
	b.Open(site, "/admin/alerts", "")

	// The heading above the left edge of each of the row's cells.
	var headings []string
	b.Eval(`(() => { const row = document.querySelector('form[action$="/retry"]').closest("tr");
		const heads = [...row.closest("table").tHead.rows[0].cells];
		return [...row.cells].map((cell) => { const x = cell.getBoundingClientRect().left + 1;
			const head = heads.find((h) => { const r = h.getBoundingClientRect(); return r.left <= x && x < r.right; });
			return head ? head.textContent.trim() : ""; }); })()`, &headings)
	assert.Equal(t, []string{"Alert", "Status", "Attempts", "Error", "When", "Actions"}, headings)
}
