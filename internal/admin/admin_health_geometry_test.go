package admin

import (
	"net/http"
	"strings"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHealthPage_ShowsRoutesWithStopDerivedShapes(t *testing.T) {
	ix := ridertest.PlainFixtureIndex(t)
	require.Equal(t, 1, ix.Stats().StopShapes, "T4 uses a stop-derived shape")
	ui := newTestAdminUI(t)
	ui.reports = reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return ix }, reportertest.Settings)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	body := getAdminPage(t, mux, "/admin/health")
	_, after, found := strings.Cut(body, `id="schedule-geometry"`)
	require.True(t, found, "the health page names routes that use fallback geometry")
	section, _, _ := strings.Cut(after, "</section>")
	assert.Contains(t, section, "Stop-derived shapes on 1 of 4 indexed trips")
	assert.Contains(t, section, `data-route-id="R1"`)
	assert.Contains(t, section, `<td class="num">3</td>`)
	assert.Contains(t, section, `<td class="num">1</td>`)
	assert.NotContains(t, section, `data-route-id="R2"`)
}
