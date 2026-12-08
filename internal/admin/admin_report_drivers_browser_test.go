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

// readDriversView is the Drivers view as a reader has it on the screen: the
// drivers in their order, what fits, and the colours the page is drawn in.
const readDriversView = `(() => {
  // A colour as the browser paints it, whatever notation the style sheet has it in.
  const dot = document.createElement("canvas").getContext("2d", { willReadFrequently: true });
  const rgba = (color) => { dot.clearRect(0, 0, 1, 1); dot.fillStyle = color; dot.fillRect(0, 0, 1, 1); return [...dot.getImageData(0, 0, 1, 1).data]; };
  const light = ([r, g, b]) => { const c = [r, g, b].map((v) => { v /= 255; return v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4; }); return 0.2126 * c[0] + 0.7152 * c[1] + 0.0722 * c[2]; };
  const behind = (el) => { for (; el; el = el.parentElement) { const c = rgba(getComputedStyle(el).backgroundColor); if (c[3] > 0) return c; } return [255, 255, 255, 255]; };
  // The contrast of an element's text with what is behind it, as WCAG works it out.
  const contrast = (el) => { const a = light(rgba(getComputedStyle(el).color)), b = light(behind(el)); return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05); };
  const shown = (el) => { const r = el.getBoundingClientRect(); return r.width > 0 && r.height > 0; };
  const colour = (el) => rgba(getComputedStyle(el).color).join(",");
  const rows = [...document.querySelectorAll("table tbody tr")].map((tr) => {
    const cells = [...tr.children], against = cells[7], points = against.querySelector("b"), bar = tr.querySelector(".stack"), early = tr.querySelector(".stack .seg-early");
    return {
      Name: cells[0].textContent.trim(),
      Points: points ? points.textContent.trim() : "",
      PointsColour: points ? colour(points) : "",
      PointsContrast: points ? contrast(points) : 0,
      NameContrast: contrast(cells[0].firstElementChild),
      LateColour: colour(cells[4]),
      // The width laid out, which the bar grows to as the page comes in.
      EarlyOfBar: early && bar ? early.offsetWidth / bar.offsetWidth : 0,
      EarlyColumnShown: shown(cells[3]),
      SummaryShown: shown(tr.querySelector(".only-phone")),
      AgainstLabel: getComputedStyle(against, "::before").content,
      Right: Math.max(...cells.filter(shown).map((td) => td.getBoundingClientRect().right)),
    };
  });
  return {
    Search: location.search,
    Rows: rows,
    Sort: [...document.querySelectorAll('[aria-label="Sort by"] a[aria-current="true"]')].map((a) => a.textContent.trim()).join("|"),
    ChipsRight: Math.max(...[...document.querySelectorAll('[aria-label="Sort by"] a')].map((a) => a.getBoundingClientRect().right)),
    Wide: document.documentElement.scrollWidth,
    Window: window.innerWidth,
    PageLight: light(behind(document.body)),
  };
})()`

type driversViewRead struct {
	Search string
	Rows   []struct {
		Name             string
		Points           string
		PointsColour     string
		PointsContrast   float64
		NameContrast     float64
		LateColour       string
		EarlyOfBar       float64
		EarlyColumnShown bool
		SummaryShown     bool
		AgainstLabel     string
		Right            float64
	}
	Sort       string
	ChipsRight float64
	Wide       float64
	Window     float64
	PageLight  float64
}

func (v driversViewRead) names() []string {
	names := make([]string, 0, len(v.Rows))
	for _, row := range v.Rows {
		names = append(names, row.Name)
	}
	return names
}

// TestDriversView_InABrowser: the Drivers view of Analytics as a supervisor
// uses it. The period, the order and the date are each one press and keep
// one another; the driver well below the others stands apart from the rest
// without the red of a late stop; and the page holds on a phone and in the
// dark.
//
// It runs only with VP_BROWSER_TESTS=1 (see admintest.OpenBrowser).
func TestDriversView_InABrowser(t *testing.T) {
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
	press := func(what, script, search string) driversViewRead {
		b.Eval(`window.before = true; `+script, nil)
		b.Until(what, `!window.before && document.readyState === "complete" && location.pathname === "/admin/reports/drivers" && location.search === `+admintest.JSString(search))
		var got driversViewRead
		b.Eval(readDriversView, &got)
		return got
	}
	link := func(group, label string) string {
		return `[...document.querySelectorAll('[aria-label="` + group + `"] a')].find((a) => a.textContent.trim() === ` + admintest.JSString(label) + `).click()`
	}

	b.Open(site, "/admin/reports/drivers", "")
	view := press("the four weeks are shown", link("Period", "28 days"), "?days=28")
	assert.Equal(t, []string{"Asha", "Brian", "Chege", "Dalia"}, view.names(), "by name until another order is asked for")
	assert.Equal(t, "Name", view.Sort)

	view = press("the drivers are in the order of the difference", link("Sort by", "Against their routes"), "?days=28&sort=difference")
	require.Equal(t, []string{"Brian", "Chege", "Asha", "Dalia"}, view.names())
	assert.Equal(t, "Against their routes", view.Sort)
	brian, chege, asha, dalia := view.Rows[0], view.Rows[1], view.Rows[2], view.Rows[3]
	assert.NotEqual(t, chege.PointsColour, brian.PointsColour, "the driver well below the others stands apart")
	assert.NotEqual(t, brian.LateColour, brian.PointsColour, "and not in the red of a late stop")
	assert.Equal(t, chege.PointsColour, asha.PointsColour, "a driver above the others is not coloured")
	assert.Empty(t, dalia.Points, "nobody to be set beside, so no difference")
	assert.InDelta(t, 1.0/3, brian.EarlyOfBar, 0.03, "a third of Brian's bar is early")
	assert.Zero(t, asha.EarlyOfBar)
	assert.LessOrEqual(t, view.Wide, view.Window, "nothing runs off the side")

	view = press("the day typed is shown", `document.querySelector('input[name="date"]').value = "2026-09-02"; document.querySelector(".range-bar [type=submit]").click()`,
		"?days=28&sort=difference&date=2026-09-02")
	assert.Equal(t, []string{"Brian", "Chege", "Asha", "Dalia"}, view.names(), "the period and the order are kept")

	for _, theme := range []string{"light", "dark"} {
		b.Call("Emulation.setEmulatedMedia", map[string]any{"features": []map[string]string{{"name": "prefers-color-scheme", "value": theme}}}, nil)
		for _, width := range []int{1280, 390} {
			b.Call("Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": 844, "deviceScaleFactor": 1, "mobile": width < 768}, nil)
			view = press("the page is drawn again", `location.reload()`, "?days=28&sort=difference&date=2026-09-02")
			require.Len(t, view.Rows, 4, "%s at %d px", theme, width)
			assert.LessOrEqual(t, view.Wide, view.Window, "%s at %d px: nothing runs off the side", theme, width)
			assert.LessOrEqual(t, view.ChipsRight, view.Window, "%s at %d px: every order can be reached", theme, width)
			if theme == "dark" {
				assert.Less(t, view.PageLight, 0.1, "at %d px the page is dark", width)
			} else {
				assert.Greater(t, view.PageLight, 0.7, "at %d px the page is light", width)
			}
			for _, row := range view.Rows {
				assert.LessOrEqual(t, row.Right, view.Window, "%s at %d px: %s's row fits", theme, width, row.Name)
				assert.GreaterOrEqual(t, row.NameContrast, 4.5, "%s at %d px: %s can be read", theme, width, row.Name)
				if row.Points != "" {
					assert.GreaterOrEqual(t, row.PointsContrast, 4.5, "%s at %d px: %s's difference can be read", theme, width, row.Name)
				}
				// On a phone a row is a card: the Early and Late columns give
				// way to one line that says them, and the difference is named.
				assert.Equal(t, width >= 768, row.EarlyColumnShown, "%s at %d px", theme, width)
				assert.Equal(t, width < 768, row.SummaryShown, "%s at %d px", theme, width)
				if width < 768 {
					assert.Contains(t, row.AgainstLabel, "Against their routes", "%s at %d px", theme, width)
				}
			}
			assert.NotEqual(t, view.Rows[1].PointsColour, view.Rows[0].PointsColour, "%s at %d px: Brian still stands apart", theme, width)
		}
	}
}
