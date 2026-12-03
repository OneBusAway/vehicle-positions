package app

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mapProbe runs in the page before its own scripts. It keeps the Leaflet map
// the page makes where a test can reach it, and gives the tests the hands of
// a dispatcher: a click, a drag and a turn of the wheel, as events the page's
// scripts cannot tell from real ones.
const mapProbe = `(() => {
  let lib;
  Object.defineProperty(window, "L", { configurable: true, get() { return lib; }, set(v) {
    lib = v;
    try { v.Map.addInitHook(function () { (window.maps = window.maps || []).push(this); }); } catch (e) {}
  } });
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const frame = () => new Promise((r) => requestAnimationFrame(r));
  const box = () => window.maps[0].getContainer();
  const middle = () => { const r = box().getBoundingClientRect(); return [r.left + r.width / 2, r.top + r.height / 2]; };
  const marked = () => box().classList.contains("is-zooming");
  const mouse = (type, x, y) => box().dispatchEvent(new MouseEvent(type, { bubbles: true, cancelable: true, view: window, button: 0, buttons: type === "mouseup" ? 0 : 1, clientX: x, clientY: y }));
  let held;
  window.probe = {
    marked,
    zoom: () => window.maps[0].getZoom(),
    // Gives a count of how many times the map has said something since this was asked for.
    heard(type) { let n = 0; window.maps[0].on(type, () => n++); return () => n; },
    press: (selector) => document.querySelector(selector).click(),
    async frames(n) { while (n-- > 0) await frame(); },
    // What a case looks at on the way has to hold, or the case ends there and says why.
    expect(holds, what) { if (!holds) throw new Error(what); },
    // Where the map has come to rest: its level, and whether the page still takes it to be zooming. It is at
    // rest when its level has not changed and it has not been marked as zooming for half a second. A map that
    // does not get there in six seconds is reported as it is.
    async rest() {
      const map = window.maps[0], began = performance.now();
      let zoom = map.getZoom(), since = began;
      for (;;) {
        await frame();
        const now = performance.now();
        if (map.getZoom() !== zoom || marked()) { zoom = map.getZoom(); since = now; }
        if (now - since >= 500 || now - began >= 6000) return { zoom, marked: marked(), rested: now - since >= 500 };
      }
    },
    // Resolves on the first frame that finds the map between two levels: a flight or a wheel zoom is then
    // under way, however fast the machine.
    async between() {
      const map = window.maps[0], began = performance.now();
      while (map.getZoom() % 1 === 0) {
        if (performance.now() - began > 3000) throw new Error("the map never left its level");
        await frame();
      }
    },
    // The mouse takes the map by its middle, carries it and holds it still for a moment, so that it is put
    // down and not thrown when drop() lets go. Every event is the map's, as under a real pointer: Leaflet
    // marks what the pointer is over, and cannot mark the document.
    async grab(dx, dy) {
      const [x, y] = middle();
      mouse("mousedown", x, y);
      for (let i = 1; i <= 6; i++) { mouse("mousemove", x + dx * i / 6, y + dy * i / 6); await frame(); }
      await sleep(150);
      held = [x + dx, y + dy];
    },
    drop: () => mouse("mouseup", held[0], held[1]),
    async drag(dx, dy) { await this.grab(dx, dy); this.drop(); },
    // One turn of the wheel over the middle of the map; a negative one zooms in.
    wheel(deltaY) {
      const [x, y] = middle();
      box().dispatchEvent(new WheelEvent("wheel", { bubbles: true, cancelable: true, view: window, deltaY, deltaMode: 0, clientX: x, clientY: y }));
    },
  };
})();`

// wideView stands, in a case's want, for the level of the view that shows
// every vehicle, which is worked out in the browser, and closerView for any
// level in from it.
const (
	wideView   = -1
	closerView = -2
)

// atRest is what probe.rest() reports.
type atRest struct {
	Zoom   float64 `json:"zoom"`
	Marked bool    `json:"marked"`
	Rested bool    `json:"rested"`
}

// liveMapSite is the site with three vehicles reporting, far enough apart
// that the view which shows them all is several levels out from one of them.
func liveMapSite(t *testing.T) *httptest.Server {
	t.Helper()
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	now := time.Now().Unix()
	tracker.Update(&model.LocationReport{VehicleID: "north", Latitude: -1.2400, Longitude: 36.8900, Timestamp: now})
	tracker.Update(&model.LocationReport{VehicleID: "centre", Latitude: -1.2921, Longitude: 36.8219, Timestamp: now})
	tracker.Update(&model.LocationReport{VehicleID: "south", Latitude: -1.3300, Longitude: 36.7600, Timestamp: now})
	limiter := auth.NewLoginRateLimiter()
	t.Cleanup(limiter.Stop)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return nil }, reportertest.Settings)
	site, err := newHandler(&noopStore{}, tracker, nil, limiter, limiter, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(),
		adminUIConfig{enabled: true, stalenessThreshold: 5 * time.Minute}, false, "", nil, nil, &api.DriverAppConfig{},
		alerting.NewAlertWatcher(&noopStore{}, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now))
	require.NoError(t, err)
	server := httptest.NewServer(site)
	t.Cleanup(server.Close)
	return server
}

// TestLiveMap_InABrowser drives the live map in a real browser through the
// moments where one movement of the map takes it from another. However it is
// taken, the map has to come to rest on a whole level, where its tiles are
// sharp, and the page must not go on taking it to be zooming: while it does,
// the vehicles jump from report to report where they should glide.
//
// It runs only with VP_BROWSER_TESTS=1 (see openBrowser).
func TestLiveMap_InABrowser(t *testing.T) {
	b := openBrowser(t)
	b.open(liveMapSite(t), "/admin/map", mapProbe)
	b.until("the three vehicles are listed and the map shows them all",
		`window.maps && maps[0] && document.querySelectorAll("#map-list [data-key]").length >= 3 && maps[0].getZoom() > 2`)

	const row, fit, follow, shut, zoomIn = `"#map-list [data-key=north]"`, `"#map-fit"`, `"#map-detail [data-key=follow]"`, `"#map-detail [data-key=close]"`, `"#map-in"`
	// wide is the view of all three vehicles, where every case starts.
	var wide atRest
	b.eval(`probe.rest()`, &wide)
	require.True(t, wide.Rested, "the map never came to rest after the page loaded: %+v", wide)
	require.Equal(t, float64(int(wide.Zoom)), wide.Zoom, "the first view is on a whole level")
	require.Less(t, wide.Zoom, 15.0, "the first view is too close for picking a vehicle to fly to it")

	cases := []struct {
		name string
		// does is what the dispatcher does, from the wide view with nothing
		// picked. It ends with probe.rest().
		does string
		// want, when it is not zero, is the level the map must rest on,
		// wideView for the level every case starts on, or closerView for any
		// level in from that one. Without one the map may rest on any level
		// from there inward: what takes it from a flight that has only just
		// left the ground leaves it where it began.
		want float64
	}{
		{
			name: "picking a vehicle flies to it",
			does: `probe.press(` + row + `); return probe.rest();`,
			want: 15,
		},
		{
			name: "a drag takes the map from a flight",
			does: `probe.press(` + row + `); await probe.between(); await probe.drag(140, 60); return probe.rest();`,
		},
		{
			// The wheel's zoom is not Leaflet's to stop, so the drag has to:
			// left alone it goes on zooming the map in the hand.
			name: "a drag takes the map from a wheel zoom",
			does: `probe.wheel(-300); await probe.between(); const taken = probe.zoom(); await probe.grab(140, 60);
				probe.expect(probe.zoom() === taken, "the wheel went on zooming the map while it was dragged");
				probe.drop(); return probe.rest();`,
		},
		{
			// The button's zoom ends on a timer a quarter of a second after
			// the press. The flight ends it as it takes off, or the timer
			// would in the middle of the flight, and say zoomend there.
			name: "a flight follows a zoom button at once",
			does: `probe.press(` + zoomIn + `); await probe.frames(2); probe.press(` + row + `); await probe.between();
				const ends = probe.heard("zoomend"), rest = await probe.rest();
				probe.expect(ends() === 1, "from take-off to landing the map said zoomend " + ends() + " times, not once");
				return rest;`,
			want: 15,
		},
		{
			name: "Follow takes the map from a flight",
			does: `probe.press(` + row + `); await probe.between(); probe.press(` + follow + `); return probe.rest();`,
		},
		{
			// On its first frame a flight has not left its level yet, and a
			// pan that takes it then is only a pan: nothing says zoomend
			// unless maps.js does. It says so as the map is taken, not when
			// the pan is over, which for a followed vehicle is a report away.
			name: "Follow takes the map from a flight on its first frame",
			does: `probe.press(` + row + `); await probe.rest(); probe.press(` + fit + `);
				const ends = probe.heard("zoomend"); probe.press(` + follow + `);
				probe.expect(ends() === 1, "the map did not say zoomend as Follow took it");
				return probe.rest();`,
			want: 15,
		},
		{
			// The second flight takes the map itself, so nothing ended the
			// first for it: saying zoomend then would have the page take the
			// map to be at rest while it flies. The vehicle's card is shut
			// first, since the view of every vehicle is wider beside a card.
			name: "a flight takes the map from a flight on its first frame",
			does: `probe.press(` + row + `); await probe.rest(); probe.press(` + shut + `); probe.press(` + fit + `); probe.press(` + fit + `);
				await probe.between(); await probe.frames(4); probe.expect(probe.marked(), "the map is in the air and not marked as zooming");
				return probe.rest();`,
			want: wideView,
		},
		{
			name: "a zoom button takes the map from a flight",
			does: `probe.press(` + row + `); await probe.between(); probe.press(` + zoomIn + `); return probe.rest();`,
		},
		{
			name: "a turn of the wheel zooms in and ends on a level",
			does: `probe.wheel(-100); return probe.rest();`,
			want: closerView,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := b.in(t)
			var start atRest
			b.eval(`(async () => { if (document.querySelector(`+shut+`)) probe.press(`+shut+`); probe.press(`+fit+`); return probe.rest(); })()`, &start)
			require.True(t, start.Rested && !start.Marked, "the map did not come back to the wide view: %+v", start)
			require.Equal(t, wide.Zoom, start.Zoom, "the wide view is the same each time")

			var got atRest
			b.eval(`(async () => { `+tc.does+` })()`, &got)
			assert.False(t, got.Marked, "the page still takes the map to be zooming")
			assert.True(t, got.Rested, "the map never came to rest: %+v", got)
			assert.Equal(t, float64(int(got.Zoom)), got.Zoom, "the map rests on a whole level")
			switch {
			case tc.want == wideView:
				assert.Equal(t, wide.Zoom, got.Zoom)
			case tc.want == closerView:
				assert.Greater(t, got.Zoom, wide.Zoom, "the map does not end closer in than it began")
			case tc.want != 0:
				assert.Equal(t, tc.want, got.Zoom)
			default:
				assert.GreaterOrEqual(t, got.Zoom, wide.Zoom, "the map does not end further out than it began")
			}
		})
	}
}
