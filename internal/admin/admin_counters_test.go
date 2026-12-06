package admin

import (
	"encoding/xml"
	"io"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A tile's number counts up from the value the page showed the last time. The
// page keeps those values for the tab under each tile's key (app.js), so a
// number has to sit in a tile that has a key, and no two numbers may share
// one. These tests render the real pages and read their tiles.

// countersByKey returns how many numbers the page has under each tile key,
// and how many under none. A number's key is the nearest data-count-key at or
// above it, which is how the page's script finds it.
func countersByKey(t *testing.T, page string) (keyed map[string]int, unkeyed int) {
	t.Helper()
	d := xml.NewDecoder(strings.NewReader(page))
	d.Strict = false
	d.AutoClose = xml.HTMLAutoClose
	d.Entity = xml.HTMLEntity
	keyed = map[string]int{}
	var open []string // the key in force inside each open element
	for {
		token, err := d.Token()
		if err == io.EOF {
			return keyed, unkeyed
		}
		require.NoError(t, err)
		switch el := token.(type) {
		case xml.StartElement:
			key, class := "", ""
			if len(open) > 0 {
				key = open[len(open)-1]
			}
			for _, a := range el.Attr {
				switch a.Name.Local {
				case "data-count-key":
					key = a.Value
				case "class":
					class = a.Value
				}
			}
			if slices.Contains(strings.Fields(class), "count-up") {
				if key == "" {
					unkeyed++
				} else {
					keyed[key]++
				}
			}
			open = append(open, key)
		case xml.EndElement:
			require.NotEmpty(t, open, "an end tag with nothing open")
			open = open[:len(open)-1]
		}
	}
}

// tileLabel is the label of the tile with the given key.
func tileLabel(t *testing.T, page, key string) string {
	t.Helper()
	m := regexp.MustCompile(`data-count-key="` + regexp.QuoteMeta(key) + `"[^>]*><span class="tile-label">([^<]*)`).FindStringSubmatch(page)
	require.NotNil(t, m, "no tile with the key %q", key)
	return m[1]
}

// TestCounters_EveryNumberIsUnderItsOwnTilesKey: on each page that counts
// its numbers up, every number is in a tile with a key, and each key holds one
// number.
func TestCounters_EveryNumberIsUnderItsOwnTilesKey(t *testing.T) {
	reporter, _, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportDayStart.Add(12*time.Hour))
	overview, overviewMux := newOverviewMux(t, 14, 5)
	overview.reports = reporter

	riderMux, _ := newRiderPageMux(t, fakeRiderPageSource{status: enabledRiderStatus()}, &recordingRideLister{}, nil)

	gaps, _, _ := reportertest.NewGapReporter(t)
	analytics, status := reportsView(t, gaps, "date=2026-09-02&range=day")
	require.Equal(t, 200, status)

	one := func(keys ...string) map[string]int {
		want := map[string]int{}
		for _, key := range keys {
			want[key] = 1
		}
		return want
	}
	for _, tc := range []struct {
		name, page string
		want       map[string]int
	}{
		{"Overview", getAdminPage(t, overviewMux, "/admin/dashboard"), one("on-trip", "on-time", "trips", "alerts")},
		{"Feed health", renderHealthContent(t, feedhealth.FeedHealthResponse{}), one("vehicles", "accepted", "rejected", "served", "refused")},
		{"Rider mode", getAdminPage(t, riderMux, "/admin/rider"), one("riders", "active", "publishable")},
		{"Analytics", renderReportsContent(t, analytics), one("on-time", "ran", "early", "late", "bunched", "long")},
	} {
		keyed, unkeyed := countersByKey(t, tc.page)
		assert.Zero(t, unkeyed, "%s has a number in no tile with a key", tc.name)
		assert.Equal(t, tc.want, keyed, "%s: one number under each key", tc.name)
	}
}

// TestCounters_ANumberKeepsItsKeyWhenOthersAreNotThere: Analytics leaves the
// On time, Early and Late numbers out when no stop was judged. The numbers
// that remain are then under the keys they are under on a full page, so each
// counts from its own old value and not from a neighbour's.
func TestCounters_ANumberKeepsItsKeyWhenOthersAreNotThere(t *testing.T) {
	gaps, _, _ := reportertest.NewGapReporter(t)
	data, _ := reportsView(t, gaps, "date=2026-09-02&range=day")
	full := renderReportsContent(t, data)

	data, _ = reportsView(t, newHeadwayOnlyReporter(t), "date=2026-09-02&range=day")
	require.False(t, data["Tiles"].(analyticsTiles).Split.Known, "no stop was judged")
	bare := renderReportsContent(t, data)

	keyed, unkeyed := countersByKey(t, bare)
	assert.Zero(t, unkeyed)
	assert.Equal(t, map[string]int{"ran": 1, "bunched": 1, "long": 1}, keyed)
	for key := range keyed {
		assert.Equal(t, tileLabel(t, full, key), tileLabel(t, bare, key), "the tile under %q", key)
	}
	assert.Equal(t, "Trips run", tileLabel(t, bare, "ran"))
}
