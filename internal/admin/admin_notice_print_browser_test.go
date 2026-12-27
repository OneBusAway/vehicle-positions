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
// box's size in millimetres, and any sheet whose words do not fit it. The
// page's print is held to note the font's state when it was called, and any
// layout shift not just after the admin's own input is kept.
const noticePrintProbe = `
	window.np = {
		shown: () => Array.from(document.querySelectorAll(".ss")).filter((e) => e.getClientRects().length > 0),
		stops: () => np.shown().map((e) => e.dataset.stop),
		mm: (e) => { const r = e.getBoundingClientRect(); return [Math.round(r.width * 25.4 / 96), Math.round(r.height * 25.4 / 96)]; },
		overflow: () => np.shown().flatMap((e) => [e, e.querySelector(".ss-text")])
			.filter((e) => e.scrollHeight > e.clientHeight + 1 || e.scrollWidth > e.clientWidth + 1)
			.map((e) => e.closest(".ss").dataset.stop + " " + e.className),
		printed: [],
		shifts: [],
		// holdFont makes the page wait for its font until np.fontIn() is called.
		holdFont: () => { let done; const held = new Promise((r) => { done = r; }); Object.defineProperty(document.fonts, "ready", { configurable: true, get: () => held }); np.fontIn = done; },
		moving: (stop) => document.querySelector('.ss[data-stop="' + stop + '"]').getAnimations().map((a) => a.transitionProperty).sort(),
	};
	window.print = () => np.printed.push(true);
	addEventListener("DOMContentLoaded", () => requestAnimationFrame(() => { np.openedMoving = document.querySelectorAll(".ss:not([hidden])").length > 0 &&
		Array.from(document.querySelectorAll(".ss")).some((e) => e.getAnimations().length > 0); }));
	new PerformanceObserver((list) => list.getEntries().forEach((e) => { if (!e.hadRecentInput) np.shifts.push(e.value); }))
		.observe({ type: "layout-shift", buffered: true });`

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

// clickOn clicks the middle of what selector finds with the mouse, as a person
// would, so the page sees real input.
func clickOn(b *admintest.Browser, selector string) {
	b.T.Helper()
	var at struct{ X, Y float64 }
	b.Eval(`(() => { const e = document.querySelector(`+admintest.JSString(selector)+`); e.scrollIntoView({ block: "center", behavior: "instant" });
		const r = e.getBoundingClientRect(); return { X: r.x + r.width / 2, Y: r.y + r.height / 2 }; })()`, &at)
	b.Call("Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": at.X, "y": at.Y}, nil)
	for _, kind := range []string{"mousePressed", "mouseReleased"} {
		b.Call("Input.dispatchMouseEvent", map[string]any{"type": kind, "x": at.X, "y": at.Y, "button": "left", "clickCount": 1}, nil)
	}
}

// pickerState is what the page says is chosen: the sheets to print, the
// Print button, whether the paper says how to choose, the address, and the
// stops ticked.
type pickerState struct {
	Sheets   []string
	Print    string
	Disabled bool
	Hint     bool
	Search   string
	Ticked   []string
}

func readPicker(b *admintest.Browser) pickerState {
	b.T.Helper()
	var st pickerState
	b.Eval(`({
		Sheets: Array.from(document.querySelectorAll(".ss:not([hidden])"), (e) => e.dataset.stop),
		Print: document.querySelector("[data-print]").textContent.trim(),
		Disabled: document.querySelector("[data-print]").disabled,
		Hint: !document.querySelector(".np-none").hidden,
		Search: location.search,
		Ticked: Array.from(document.querySelectorAll('input[name="stop"]:checked'), (e) => e.value),
	})`, &st)
	return st
}

// TestNoticePrint_InABrowser_ATickShowsItsSheetAtOnce: ticking a stop shows its
// sheet without a trip to the server, Choose all and None do a whole way of a
// route, the Print button counts what it will print, and the address keeps
// the choice, so a reload shows the same sheets.
func TestNoticePrint_InABrowser_ATickShowsItsSheetAtOnce(t *testing.T) {
	b := admintest.OpenBrowser(t)
	n := aNotice(4, "DETOUR", "Diverted", time.Now().Add(-time.Hour), nil, notices.Target{StopID: "ST2"}, notices.Target{RouteID: "R2"})
	openNoticePrint(b, ridertest.PlainFixtureIndex(t), n, "")
	assert.Equal(t, pickerState{Sheets: []string{"ST2"}, Print: "Print 1 sheet", Ticked: []string{"ST2"}}, readPicker(b), "as the page opens")

	clickOn(b, `input[value="LP2"]`)
	var drawn bool
	b.Eval(`document.querySelector('.ss[data-stop="LP2"]').getClientRects().length > 0`, &drawn)
	assert.True(t, drawn, "the sheet is there as soon as the box is ticked")
	assert.Equal(t, pickerState{Sheets: []string{"ST2", "LP2"}, Print: "Print 2 sheets", Search: "?pick=1&stop=ST2&stop=LP2", Ticked: []string{"ST2", "LP2"}}, readPicker(b))

	clickOn(b, `[data-choose="all"]`)
	assert.Equal(t, []string{"ST2", "LP1", "LP2", "LP3"}, readPicker(b).Sheets, "Choose all ticks the way's every stop")
	clickOn(b, `[data-choose="none"]`)
	assert.Equal(t, []string{"ST2"}, readPicker(b).Sheets, "None unticks the way's stops and no other")

	clickOn(b, `label:has(input[value="ST2"])`)
	assert.Equal(t, pickerState{Sheets: []string{}, Print: "Print sheets", Disabled: true, Hint: true, Search: "?pick=1", Ticked: []string{}}, readPicker(b), "nothing chosen")

	clickOn(b, `label:has(input[value="LP3"])`)
	b.Call("Page.reload", nil, nil)
	b.Until("the page is back", `document.readyState === "complete" && window.np && location.search === "?pick=1&stop=LP3"`)
	assert.Equal(t, pickerState{Sheets: []string{"LP3"}, Print: "Print 1 sheet", Search: "?pick=1&stop=LP3", Ticked: []string{"LP3"}}, readPicker(b), "after a reload")
}

func TestNoticePrint_InABrowser_StopSelectionPreservesLanguage(t *testing.T) {
	b := admintest.OpenBrowser(t)
	n := aNotice(4, "DETOUR", "Detour", time.Now().Add(-time.Hour), nil, notices.Target{RouteID: "R2"})
	n.Language = "en"
	n.Translations = []notices.Translation{
		{Language: "es-MX", Header: "Desvío", Description: "Usa otra parada."},
	}
	openNoticePrint(b, ridertest.PlainFixtureIndex(t), n, "?language=es-MX")
	clickOn(b, `input[value="LP2"]`)
	assert.Equal(t, "?language=es-MX&pick=1&stop=LP2", readPicker(b).Search)
	b.Call("Page.reload", nil, nil)
	b.Until("the translated sheet has loaded", `document.readyState === "complete" && window.np && np.stops().join("") === "LP2"`)
	var header string
	b.Eval(`np.shown()[0].querySelector(".ss-head").textContent`, &header)
	assert.Equal(t, "Desvío", header)
}

// TestNoticePrint_InABrowser_PrintWaitsForTheFont: the sheets print only once
// their font is in, or the first copies would come out in a fallback that
// fits differently.
func TestNoticePrint_InABrowser_PrintWaitsForTheFont(t *testing.T) {
	b := admintest.OpenBrowser(t)
	n := aNotice(4, "DETOUR", "Diverted", time.Now().Add(-time.Hour), nil, notices.Target{StopID: "ST2"})
	openNoticePrint(b, ridertest.PlainFixtureIndex(t), n, "")
	b.Eval(`np.holdFont()`, nil)
	clickOn(b, "[data-print]")
	var printed int
	b.Eval(`new Promise((done) => setTimeout(() => done(np.printed.length), 300))`, &printed)
	assert.Zero(t, printed, "not while the font is still coming")
	b.Eval(`np.fontIn()`, nil)
	b.Until("the page prints once the font is in", `np.printed.length === 1`)
}

// TestNoticePrint_InABrowser_NothingMovesUnasked: the page settles where it is
// first drawn, and a tick moves only what comes after the sheet it shows or
// hides, which the admin's own input moves. A sheet comes in and goes with
// the site's motion, and those the page opens with are simply there.
func TestNoticePrint_InABrowser_NothingMovesUnasked(t *testing.T) {
	b := admintest.OpenBrowser(t)
	n := aNotice(4, "DETOUR", "Diverted", time.Now().Add(-time.Hour), nil, notices.Target{StopID: "ST2"}, notices.Target{RouteID: "R2"})
	openNoticePrint(b, ridertest.PlainFixtureIndex(t), n, "")
	moving := func(stop string) []string {
		var props []string
		b.Eval(`np.moving(`+admintest.JSString(stop)+`)`, &props)
		return props
	}
	var openedMoving bool
	b.Eval(`np.openedMoving`, &openedMoving)
	assert.False(t, openedMoving, "the sheets the page opens with are simply there")

	clickOn(b, `input[value="LP1"]`)
	assert.Equal(t, []string{"opacity", "transform"}, moving("LP1"), "a sheet fades and rises in")
	clickOn(b, `input[value="ST2"]`)
	assert.Subset(t, moving("ST2"), []string{"opacity", "transform"}, "and fades out")
	b.Eval(`new Promise((done) => setTimeout(done, 800))`, nil)
	var shifts []float64
	b.Eval(`np.shifts`, &shifts)
	assert.Empty(t, shifts)

	b.Call("Emulation.setEmulatedMedia", map[string]any{"features": []map[string]string{{"name": "prefers-reduced-motion", "value": "reduce"}}}, nil)
	clickOn(b, `input[value="LP2"]`)
	assert.Empty(t, moving("LP2"), "with reduced motion a sheet is just there")
}

// TestNoticePrint_InABrowser_TheSheetsFitTheScreen: at any width from a desktop
// down to a phone 320 px wide, a sheet is drawn as large as fits its column,
// with nothing to scroll sideways; on a narrow screen the stops come first.
func TestNoticePrint_InABrowser_TheSheetsFitTheScreen(t *testing.T) {
	b := admintest.OpenBrowser(t)
	n := aNotice(4, "DETOUR", "Diverted", time.Now().Add(-time.Hour), nil, notices.Target{StopID: "ST2"}, notices.Target{RouteID: "R2"})
	n.URL = "https://metro.example.org/alerts/4"
	for _, width := range []int{1440, 1280, 1100, 900, 700, 600, 480, 390, 360, 320} {
		b.Call("Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": 900, "deviceScaleFactor": 2, "mobile": width < 768}, nil)
		openNoticePrint(b, ridertest.PlainFixtureIndex(t), n, "")
		var got struct {
			Sideways   bool
			StopsAbove bool
			Fill       float64
		}
		b.Eval(`(() => { const side = document.querySelector(".np-side").getBoundingClientRect(), sheet = np.shown()[0].getBoundingClientRect(),
			column = document.querySelector(".np-paper").getBoundingClientRect();
			return { Sideways: document.documentElement.scrollWidth > innerWidth || sheet.left < column.left - 0.5 || sheet.right > column.right + 0.5,
				StopsAbove: side.bottom <= sheet.top, Fill: Math.min(sheet.width / column.width, 1) }; })()`, &got)
		assert.False(t, got.Sideways, "%d px wide: the sheet is wider than its column", width)
		assert.Equal(t, width <= 980, got.StopsAbove, "%d px wide", width)
		assert.GreaterOrEqual(t, got.Fill, 0.8, "%d px wide: a sheet this small could be larger", width)
	}
}

// TestNoticePrint_InABrowser_PaperStaysWhiteInTheDark: in dark mode the page
// is dark and the sheets are still the white paper they print on.
func TestNoticePrint_InABrowser_PaperStaysWhiteInTheDark(t *testing.T) {
	b := admintest.OpenBrowser(t)
	b.Call("Emulation.setEmulatedMedia", map[string]any{"features": []map[string]string{{"name": "prefers-color-scheme", "value": "dark"}}}, nil)
	n := aNotice(4, "DETOUR", "Diverted", time.Now().Add(-time.Hour), nil, notices.Target{StopID: "ST2"})
	openNoticePrint(b, ridertest.PlainFixtureIndex(t), n, "")
	var colours []string
	b.Eval(`[getComputedStyle(document.body).backgroundColor, getComputedStyle(np.shown()[0]).backgroundColor,
		getComputedStyle(np.shown()[0].querySelector(".ss-head")).color]`, &colours)
	require.Len(t, colours, 3)
	assert.Less(t, luminance(t, colours[0]), 0.1, "the page is dark")
	assert.Equal(t, "rgb(255, 255, 255)", colours[1], "the paper is white")
	assert.Less(t, luminance(t, colours[2]), 0.1, "its words are dark")
}

// luminance is a CSS rgb() colour's relative luminance, 0 for black to 1 for
// white.
func luminance(t *testing.T, colour string) float64 {
	t.Helper()
	var r, g, bl float64
	_, err := fmt.Sscanf(colour, "rgb(%g, %g, %g)", &r, &g, &bl)
	require.NoError(t, err, colour)
	lin := func(c float64) float64 {
		c /= 255
		if c <= 0.03928 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(r) + 0.7152*lin(g) + 0.0722*lin(bl)
}

// TestNoticePrint_InABrowser_SaysWhenASheetIsTooFull: words that run past a
// sheet are cut off on paper, so its preview says so over the sheet, moving
// nothing, once the font they are measured in is there; paper does not say
// it.
func TestNoticePrint_InABrowser_SaysWhenASheetIsTooFull(t *testing.T) {
	b := admintest.OpenBrowser(t)
	n := aNotice(4, "DETOUR", "Diverted", time.Now().Add(-time.Hour), nil, notices.Target{StopID: "ST2"}, notices.Target{RouteID: "R2"})
	n.Description = prose(notices.MaxDescriptionLength)
	openNoticePrint(b, ridertest.PlainFixtureIndex(t), n, "")
	var notes int
	b.Eval(`document.querySelectorAll(".ss-full").length`, &notes)
	assert.Zero(t, notes, "the longest description in letters fits")

	// Wide letters with a break after every few: far more lines than the
	// letters count for.
	n.Description = strings.Repeat("車両の運行\n", notices.MaxDescriptionLength/6)
	openNoticePrint(b, ridertest.PlainFixtureIndex(t), n, "")
	b.Until("the shown sheet says it is too full", `document.querySelector('.ss[data-stop="ST2"] .ss-full')`)
	var inside bool
	b.Eval(`(() => { const s = document.querySelector('.ss[data-stop="ST2"]').getBoundingClientRect(), f = document.querySelector('.ss[data-stop="ST2"] .ss-full').getBoundingClientRect();
		return f.top >= s.top && f.bottom <= s.bottom && f.left >= s.left && f.right <= s.right; })()`, &inside)
	assert.True(t, inside, "the note is over the sheet it is about")
	var shifts []float64
	b.Eval(`np.shifts`, &shifts)
	assert.Empty(t, shifts, "the note moves nothing")

	b.Eval(`np.holdFont()`, nil)
	clickOn(b, `input[value="LP1"]`)
	b.Eval(`new Promise((done) => setTimeout(() => done(document.querySelectorAll('.ss[data-stop="LP1"] .ss-full').length), 300))`, &notes)
	assert.Zero(t, notes, "a sheet is not measured before its font is in")
	var footBefore, footAfter float64
	b.Eval(`document.querySelector('.ss[data-stop="LP1"] .ss-foot').getBoundingClientRect().top`, &footBefore)
	b.Eval(`np.fontIn()`, nil)
	b.Until("a sheet ticked later says it too", `document.querySelector('.ss[data-stop="LP1"] .ss-full')`)
	b.Eval(`document.querySelector('.ss[data-stop="LP1"] .ss-foot').getBoundingClientRect().top`, &footAfter)
	assert.InDelta(t, footBefore, footAfter, 0.5, "the note lies over the sheet: its foot stays where it was")

	clickOn(b, `input[value="LP1"]`)
	clickOn(b, `input[value="LP1"]`)
	b.Eval(`new Promise((done) => setTimeout(() => done(document.querySelectorAll('.ss[data-stop="LP1"] .ss-full').length), 300))`, &notes)
	assert.Equal(t, 1, notes, "shown again, a sheet still says it once")

	b.Call("Emulation.setEmulatedMedia", map[string]any{"media": "print"}, nil)
	var onPaper bool
	b.Eval(`Array.from(document.querySelectorAll(".ss-full")).some((e) => e.getClientRects().length > 0)`, &onPaper)
	assert.False(t, onPaper, "paper does not say it")
}
