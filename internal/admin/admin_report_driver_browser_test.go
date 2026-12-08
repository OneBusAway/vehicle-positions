package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
)

// readDriverPage is one driver's page as a reader has it on the screen.
const readDriverPage = `(() => {
  const dot = document.createElement("canvas").getContext("2d", { willReadFrequently: true });
  const rgba = (color) => { dot.clearRect(0, 0, 1, 1); dot.fillStyle = color; dot.fillRect(0, 0, 1, 1); return [...dot.getImageData(0, 0, 1, 1).data]; };
  const light = ([r, g, b]) => { const c = [r, g, b].map((v) => { v /= 255; return v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4; }); return 0.2126 * c[0] + 0.7152 * c[1] + 0.0722 * c[2]; };
  const behind = (el) => { for (; el; el = el.parentElement) { const c = rgba(getComputedStyle(el).backgroundColor); if (c[3] > 0) return c; } return [255, 255, 255, 255]; };
  const contrast = (el) => { const a = light(rgba(getComputedStyle(el).color)), b = light(behind(el)); return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05); };
  const colour = (el) => rgba(getComputedStyle(el).color).join(",");
  const text = (el) => el ? el.textContent.replace(/\s+/g, " ").trim() : "";
  const tile = (key) => document.querySelector('[data-count-key="' + key + '"] .tile-value');
  const table = (id) => { const s = document.getElementById(id); return s ? [...s.closest("section").querySelectorAll("tbody tr")] : []; };
  const chart = document.querySelector("svg.chart");
  const against = tile("against"), first = tile("first-stop"), trips = tile("trips"), headline = document.querySelector("h2.h1");
  return {
    Path: location.pathname,
    Search: location.search,
    Headline: text(headline),
    HeadlineContrast: headline ? contrast(headline) : 0,
    Back: (document.querySelector("a.back") || {}).href || "",
    Against: text(against),
    AgainstColour: against ? colour(against) : "",
    AgainstContrast: against ? contrast(against) : 0,
    FirstColour: first ? colour(first) : "",
    PlainColour: trips ? colour(trips) : "",
    Chart: chart ? chart.getAttribute("aria-label") : "",
    // A line that is level has no height, so it is there when it has a length.
    ChartLines: chart ? [chart.querySelector(".line"), chart.querySelector(".line-prev")].filter((p) => p && p.getTotalLength() > 0).length : 0,
    // The chart scrolls inside its frame on a narrow screen, so the frame is what must fit.
    ChartRight: chart ? chart.closest(".chart-wrap").getBoundingClientRect().right : 0,
    Days: table("dr-days").map((tr) => text(tr.children[0])),
    DayLabel: table("dr-days").length ? getComputedStyle(table("dr-days")[0].children[1], "::before").content : "",
    Trips: table("dr-trips").map((tr) => ({ Trip: text(tr.querySelector("a.row-link")), Href: tr.querySelector("a.row-link").getAttribute("href"), First: text(tr.children[3]), Right: tr.getBoundingClientRect().right })),
    Routes: table("dr-routes").map((tr) => text(tr.children[0])),
    Wide: document.documentElement.scrollWidth,
    Window: window.innerWidth,
    PageLight: light(behind(document.body)),
  };
})()`

type driverPageRead struct {
	Path, Search     string
	Headline         string
	HeadlineContrast float64
	Back             string
	Against          string
	AgainstColour    string
	AgainstContrast  float64
	FirstColour      string
	PlainColour      string
	Chart            string
	ChartLines       int
	ChartRight       float64
	Days             []string
	DayLabel         string
	Trips            []struct {
		Trip, Href, First string
		Right             float64
	}
	Routes    []string
	Wide      float64
	Window    float64
	PageLight float64
}

// TestDriverPage_InABrowser: a supervisor goes from the list to the driver
// furthest below the others, to one of their days and its trips, and back
// to the list as they left it; and the driver's page holds on a phone and in
// the dark.
//
// It runs only with VP_BROWSER_TESTS=1 (see admintest.OpenBrowser).
func TestDriverPage_InABrowser(t *testing.T) {
	b := admintest.OpenBrowser(t)
	r, _, _ := reportertest.NewDriverReporter(t)
	ui := newTestAdminUI(t)
	ui.reports = r
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	RegisterAdminUI(mux, ui)
	site := httptest.NewServer(mux)
	defer site.Close()

	// press does what a press on the page does and waits for the page it
	// leads to.
	press := func(what, script, path, search string) driverPageRead {
		b.Eval(`window.before = true; `+script, nil)
		b.Until(what, `!window.before && document.readyState === "complete" && location.pathname === `+admintest.JSString(path)+` && location.search === `+admintest.JSString(search))
		var got driverPageRead
		b.Eval(readDriverPage, &got)
		return got
	}
	rowLink := func(label string) string {
		return `[...document.querySelectorAll("tbody a.row-link")].find((a) => a.textContent.trim() === ` + admintest.JSString(label) + `).click()`
	}

	b.Open(site, "/admin/reports/drivers", "")
	press("the four weeks are in the order of the difference", `location.assign("/admin/reports/drivers?days=28&sort=difference")`, "/admin/reports/drivers", "?days=28&sort=difference")

	page := press("Brian's page is open", rowLink("Brian"), "/admin/reports/drivers/2", "?days=28&sort=difference")
	assert.Equal(t, "Brian over the last 28 days", page.Headline)
	assert.Equal(t, "\u221222.2points", page.Against)
	assert.NotEqual(t, page.PlainColour, page.AgainstColour, "well below the others stands apart")
	assert.NotEqual(t, page.FirstColour, page.AgainstColour, "and not in the red of leaving early")
	assert.Equal(t, "On time by day, Brian, 7 Aug to 3 Sep", page.Chart)
	assert.Equal(t, 2, page.ChartLines, "his line and the other drivers'")
	require.Len(t, page.Days, 20)
	assert.Equal(t, []string{"6Peak by timetable"}, page.Routes)
	assert.Empty(t, page.Trips, "a period lists no trip")

	day := press("one of his days is open", rowLink("Wed 2 Sep"), "/admin/reports/drivers/2", "?date=2026-09-02&range=day&sort=difference")
	assert.Equal(t, "Brian on Wednesday 2 September", day.Headline)
	assert.Empty(t, day.Chart, "a day has no chart of days")
	require.Len(t, day.Trips, 2)
	assert.Equal(t, [3]string{"6C", "/admin/trips/93", "2:54 early"}, [3]string{day.Trips[0].Trip, day.Trips[0].Href, day.Trips[0].First})

	press("the list is back as it was left", `document.querySelector("a.back").click()`, "/admin/reports/drivers", "?date=2026-09-02&range=day&sort=difference")

	for _, theme := range []string{"light", "dark"} {
		b.Call("Emulation.setEmulatedMedia", map[string]any{"features": []map[string]string{{"name": "prefers-color-scheme", "value": theme}}}, nil)
		for _, width := range []int{1280, 390} {
			b.Call("Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": 844, "deviceScaleFactor": 1, "mobile": width < 768}, nil)
			for _, search := range []string{"?days=28", "?date=2026-09-02&range=day"} {
				page = press("the page is drawn again", `location.assign("/admin/reports/drivers/2`+search+`")`, "/admin/reports/drivers/2", search)
				at := theme + " at " + search
				assert.LessOrEqual(t, page.Wide, page.Window, "%s, %d px: nothing runs off the side", at, width)
				assert.GreaterOrEqual(t, page.HeadlineContrast, 4.5, "%s, %d px: the headline can be read", at, width)
				if theme == "dark" {
					assert.Less(t, page.PageLight, 0.1, "%s, %d px: the page is dark", at, width)
				} else {
					assert.Greater(t, page.PageLight, 0.7, "%s, %d px: the page is light", at, width)
				}
				if search == "?days=28" {
					assert.GreaterOrEqual(t, page.AgainstContrast, 4.5, "%s, %d px: the difference can be read", at, width)
					assert.NotEqual(t, page.PlainColour, page.AgainstColour, "%s, %d px: it still stands apart", at, width)
					assert.LessOrEqual(t, page.ChartRight, page.Window, "%s, %d px: the chart fits", at, width)
					require.Len(t, page.Days, 20, "%s, %d px", at, width)
					if width < 768 {
						assert.Contains(t, page.DayLabel, "Trips run", "%s: on a phone a day is a card that names its figures", at)
					}
					continue
				}
				require.Len(t, page.Trips, 2, "%s, %d px", at, width)
				for _, trip := range page.Trips {
					assert.LessOrEqual(t, trip.Right, page.Window, "%s, %d px: trip %s fits", at, width, trip.Trip)
				}
			}
		}
	}
}
