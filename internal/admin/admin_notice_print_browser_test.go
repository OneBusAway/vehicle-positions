package admin

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/notices"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

// What the print tests ask the page: the stops whose sheets are drawn, a
// box's size in millimetres, and any sheet whose words do not fit it.
const noticePrintProbe = `
	window.np = {
		shown: () => Array.from(document.querySelectorAll(".ss")).filter((e) => e.getClientRects().length > 0),
		stops: () => np.shown().map((e) => e.dataset.stop),
		mm: (e) => { const r = e.getBoundingClientRect(); return [Math.round(r.width * 25.4 / 96), Math.round(r.height * 25.4 / 96)]; },
		overflow: () => np.shown().flatMap((e) => [e, e.querySelector(".ss-text")])
			.filter((e) => e.scrollHeight > e.clientHeight + 1 || e.scrollWidth > e.clientWidth + 1)
			.map((e) => e.closest(".ss").dataset.stop + " " + e.className),
	};`

// The paper sizes a sheet must fit, in inches as Chrome asks for them and in
// whole millimetres.
var sheetPapers = []struct {
	name          string
	width, height float64
	mm            string
}{
	{"A4", 210 / 25.4, 297 / 25.4, "210x297"},
	{"US Letter", 8.5, 11, "216x279"},
}

// openNoticePrint opens the print page of notice 4 with the fonts it prints
// in loaded.
func openNoticePrint(b *admintest.Browser, ix *rider.Index, n notices.Notice, query string) {
	b.T.Helper()
	site, _ := noticesBrowserSiteOver(b.T, ix, &fakeNoticeStore{}, n)
	b.Open(site, fmt.Sprintf("/admin/notices/%d/print%s", n.ID, query), noticePrintProbe)
	b.Eval(`document.fonts.ready.then(() => true)`, nil)
}

// TestNoticePrint_InABrowser_OneChosenSheetAPage: printing gives a page for
// each chosen sheet and none for the rest, on A4 or US Letter as the printer
// has it.
func TestNoticePrint_InABrowser_OneChosenSheetAPage(t *testing.T) {
	b := admintest.OpenBrowser(t)
	n := aNotice(4, "DETOUR", "Diverted", time.Now().Add(-time.Hour), nil,
		notices.Target{StopID: "ST2"}, notices.Target{StopID: "LP2"}, notices.Target{RouteID: "R1"})
	openNoticePrint(b, ridertest.PlainFixtureIndex(t), n, "")
	for _, paper := range sheetPapers {
		assert.Equal(t, []string{paper.mm, paper.mm}, b.PrintedPages(paper.width, paper.height), paper.name)
	}
}

// TestNoticePrint_InABrowser_OnPaperOnlyTheSheets: on paper the page is the
// chosen sheets alone, each at the size it is drawn whatever the screen.
func TestNoticePrint_InABrowser_OnPaperOnlyTheSheets(t *testing.T) {
	b := admintest.OpenBrowser(t)
	n := aNotice(4, "DETOUR", "Diverted", time.Now().Add(-time.Hour), nil, notices.Target{StopID: "ST2"}, notices.Target{RouteID: "R2"})
	n.URL = "https://metro.example.org/alerts/4"
	b.Call("Emulation.setEmulatedMedia", map[string]any{"media": "print"}, nil)
	for _, width := range []int{1440, 390} {
		b.Call("Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": 900, "deviceScaleFactor": 1, "mobile": width < 768}, nil)
		openNoticePrint(b, ridertest.PlainFixtureIndex(t), n, "?pick=1&stop=ST2&stop=LP3")

		var stops []string
		b.Eval(`np.stops()`, &stops)
		assert.Equal(t, []string{"ST2", "LP3"}, stops, "at %d px", width)
		var shown []string
		b.Eval(`[".page-head", ".np-side", ".np-none", ".rail", ".topbar", ".tabbar"].filter((s) => Array.from(document.querySelectorAll(s)).some((e) => e.getClientRects().length > 0))`, &shown)
		assert.Empty(t, shown, "at %d px", width)
		var sheet, qr []int
		b.Eval(`np.mm(np.shown()[0])`, &sheet)
		b.Eval(`np.mm(np.shown()[0].querySelector(".ss-qr svg"))`, &qr)
		assert.Equal(t, []int{184, 250}, sheet, "at %d px", width)
		assert.Equal(t, []int{64, 64}, qr, "at %d px", width)
		var drawn float64
		b.Eval(`np.shown()[1].querySelector(".ss-qr use").getBBox().width`, &drawn)
		assert.Positive(t, drawn, "at %d px, the code drawn once shows on each sheet", width)
	}

	openNoticePrint(b, ridertest.PlainFixtureIndex(t), n, "?pick=1")
	var shown []string
	b.Eval(`[".ss", ".np-none"].filter((s) => Array.from(document.querySelectorAll(s)).some((e) => e.getClientRects().length > 0))`, &shown)
	assert.Empty(t, shown, "with no sheet chosen, nothing to print: not how to choose one")
}

// TestNoticePrint_InABrowser_EachSheetInTheMiddleOfItsPaper: laid out as on A4
// or US Letter, the paper less the print's usual margins of 0.4 inches a
// side, the first sheet starts at the top, where each later one starts after
// its page break, in the middle of the paper and with no shadow round it.
func TestNoticePrint_InABrowser_EachSheetInTheMiddleOfItsPaper(t *testing.T) {
	b := admintest.OpenBrowser(t)
	n := aNotice(4, "DETOUR", "Diverted", time.Now().Add(-time.Hour), nil, notices.Target{StopID: "ST2"})
	b.Call("Emulation.setEmulatedMedia", map[string]any{"media": "print"}, nil)
	for _, paper := range sheetPapers {
		width := int(math.Round((paper.width - 0.8) * 96))
		b.Call("Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": 900, "deviceScaleFactor": 1, "mobile": false}, nil)
		openNoticePrint(b, ridertest.PlainFixtureIndex(t), n, "")
		var got struct {
			Top, Off float64
			Shadow   string
		}
		b.Eval(`(() => { const e = np.shown()[0], r = e.getBoundingClientRect();
			return { Top: r.top + scrollY, Off: (r.left + r.right) / 2 - innerWidth / 2, Shadow: getComputedStyle(e).boxShadow }; })()`, &got)
		assert.InDelta(t, 0, got.Top, 0.5, "%s: px above the first sheet", paper.name)
		assert.InDelta(t, 0, got.Off, 0.5, "%s: px from the middle", paper.name)
		assert.Equal(t, "none", got.Shadow, paper.name)
	}
}

// prose is n letters of notice-like words.
func prose(n int) string {
	const words = "Board route 1 at the temporary stop outside the library on Fifth Avenue, about 150 metres north of here. " +
		"Trips run every 15 minutes as usual, with a few minutes' delay at the bridge. Step-free access is kept. "
	text := strings.Repeat(words, n/len(words)+1)[:n-1]
	return strings.TrimRight(text, " ") + strings.Repeat(".", n-len(strings.TrimRight(text, " ")))
}

// TestNoticePrint_InABrowser_TheLongestWordsFit: the longest header, the
// longest stop name of each step and the longest description of each step
// still fit their sheet, set in the step their length chooses.
func TestNoticePrint_InABrowser_TheLongestWordsFit(t *testing.T) {
	b := admintest.OpenBrowser(t)
	ix := ridertest.FixtureIndexEdited(t, func(name string, body []byte) []byte {
		if name == "stops.txt" {
			body = []byte(strings.Replace(string(body), "ST2,Stop ST2,", "ST2,Northgate Transit Center Bay 4 Eastbound,", 1))
			body = []byte(strings.Replace(string(body), "ST1,Stop ST1,", "ST1,Fifth Avenue and Pine St,", 1))
		}
		return body
	})
	b.Call("Emulation.setEmulatedMedia", map[string]any{"media": "print"}, nil)
	for _, length := range []int{300, 600, 900, notices.MaxDescriptionLength} {
		n := aNotice(4, "ACCESSIBILITY_ISSUE", prose(notices.MaxHeaderLength), time.Now().Add(-time.Hour), nil,
			notices.Target{StopID: "ST2"}, notices.Target{RouteID: "R2", StopID: "ST1"}, notices.Target{RouteID: "R1", StopID: "ST1"})
		n.Description = prose(length)
		n.URL = "https://metro.example.org/alerts/4"
		openNoticePrint(b, ix, n, "")

		var stops, overflow []string
		b.Eval(`np.stops()`, &stops)
		require.Equal(t, []string{"ST2", "ST1"}, stops)
		b.Eval(`np.overflow()`, &overflow)
		assert.Empty(t, overflow, "a description of %d letters", length)
	}
}

// TestNoticePrint_InABrowser_EachEffectInOneLine: every effect's word stands
// on one line beside its icon at the size a rider reads from a distance.
func TestNoticePrint_InABrowser_EachEffectInOneLine(t *testing.T) {
	b := admintest.OpenBrowser(t)
	b.Call("Emulation.setEmulatedMedia", map[string]any{"media": "print"}, nil)
	n := aNotice(4, "DETOUR", "Diverted", time.Now().Add(-time.Hour), nil, notices.Target{StopID: "ST2"})
	openNoticePrint(b, ridertest.PlainFixtureIndex(t), n, "")
	for _, c := range notices.Effects {
		word := sheetEffects[c.Value].Word
		var lines float64
		b.Eval(`(() => { const e = document.querySelector(".ss-effect span"); e.textContent = `+admintest.JSString(word)+`;
			return e.getBoundingClientRect().height / parseFloat(getComputedStyle(e).lineHeight); })()`, &lines)
		assert.InDelta(t, 1, lines, 0.1, "%s: %q", c.Value, word)
	}
}
