package admin

import (
	"fmt"
	"strings"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/stretchr/testify/assert"
)

func appendGTFSLines(body []byte, lines ...string) []byte {
	return []byte(string(body) + strings.Join(lines, "\n") + "\n")
}

// TestNoticeForm_PrototypeSafeIdentifiers verifies that inherited Object.prototype
// property names used as stop IDs, stop names, route IDs, or typed into the
// stop picker do not break notice-form initialization or interactions.
func TestNoticeForm_PrototypeSafeIdentifiers(t *testing.T) {
	t.Run("stop_id", func(t *testing.T) {
		ix := ridertest.FixtureIndexEdited(t, func(name string, body []byte) []byte {
			switch name {
			case "stops.txt":
				return appendGTFSLines(body,
					"constructor,Stop Constructor,47.601000,-122.330000",
					"__proto__,Stop Proto,47.602000,-122.330000",
					"toString,Stop ToString,47.603000,-122.330000",
					"hasOwnProperty,Stop HasOwn,47.605000,-122.330000",
				)
			case "stop_times.txt":
				return appendGTFSLines(body,
					"T1,08:01:00,08:01:00,constructor,10,100.000000",
					"T1,08:02:00,08:02:00,__proto__,11,200.000000",
					"T1,08:03:00,08:03:00,toString,12,300.000000",
					"T1,08:06:00,08:06:00,hasOwnProperty,13,600.000000",
				)
			}
			return body
		})

		b := admintest.OpenBrowser(t)
		site, _ := noticesBrowserSiteOver(t, ix, &fakeNoticeStore{})
		b.Open(site, "/admin/notices/new", admintest.MapProbe+jsErrorProbe)
		b.Eval(noticeFormProbe, nil)

		b.Until("notice form initializes", `nf.by("stop-find") && nf.by("stops").hidden && window.maps && maps[0]`)

		cases := []struct {
			id, name string
		}{
			{"ST1", "Stop ST1"},
			{"constructor", "Stop Constructor"},
			{"__proto__", "Stop Proto"},
			{"toString", "Stop ToString"},
			{"hasOwnProperty", "Stop HasOwn"},
		}
		for _, c := range cases {
			b.Eval(fmt.Sprintf(`nf.edit("stop-find", %s, "insertReplacementText")`, admintest.JSString(c.name)), nil)
			b.Until("stop "+c.id+" is selected", fmt.Sprintf(`nf.chosen().includes(%s)`, admintest.JSString(c.name)))
			assert.Contains(t, evalStrings(b, `nf.picked()`), fmt.Sprintf(`{"stop_id":%q}`, c.id))

			b.Eval(fmt.Sprintf(`document.querySelector('.nt-chosen button[aria-label=%s]').click()`, admintest.JSString("Remove "+c.name)), nil)
			b.Until("stop "+c.id+" is removed", fmt.Sprintf(`!nf.chosen().includes(%s)`, admintest.JSString(c.name)))
		}

		assertNoJSErrors(t, b)
	})

	t.Run("stop_name_and_ordinary_picker", func(t *testing.T) {
		ix := ridertest.FixtureIndexEdited(t, func(name string, body []byte) []byte {
			switch name {
			case "stops.txt":
				return appendGTFSLines(body,
					"N1,constructor,47.601000,-122.330000",
					"N2,__proto__,47.602000,-122.330000",
					"N3,toString,47.603000,-122.330000",
					"N4,hasOwnProperty,47.605000,-122.330000",
				)
			case "stop_times.txt":
				return appendGTFSLines(body,
					"T1,08:01:00,08:01:00,N1,10,100.000000",
					"T1,08:02:00,08:02:00,N2,11,200.000000",
					"T1,08:03:00,08:03:00,N3,12,300.000000",
					"T1,08:06:00,08:06:00,N4,13,600.000000",
				)
			}
			return body
		})

		b := admintest.OpenBrowser(t)
		site, _ := noticesBrowserSiteOver(t, ix, &fakeNoticeStore{})
		b.Open(site, "/admin/notices/new", admintest.MapProbe+jsErrorProbe)
		b.Eval(noticeFormProbe, nil)

		b.Until("notice form initializes", `nf.by("stop-find") && nf.by("stops").hidden && window.maps && maps[0]`)

		// Ordinary picker behavior: typing waits for Enter, Enter adds it.
		b.Eval(`nf.type("stop-find", "Stop ST1")`, nil)
		assert.Empty(t, evalStrings(b, `nf.chosen()`), "a typed name waits for Enter")
		b.Eval(`nf.by("stop-find").dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }))`, nil)
		b.Until("ordinary stop is chosen", `nf.chosen().join() === "Stop ST1"`)
		b.Eval(`document.querySelector('.nt-chosen button[aria-label="Remove Stop ST1"]').click()`, nil)
		b.Until("ordinary stop is removed", `nf.chosen().length === 0`)

		for _, c := range []struct{ id, name string }{
			{"N1", "constructor"},
			{"N2", "__proto__"},
			{"N3", "toString"},
			{"N4", "hasOwnProperty"},
		} {
			b.Eval(fmt.Sprintf(`nf.edit("stop-find", %s, "insertReplacementText")`, admintest.JSString(c.name)), nil)
			b.Until("stop named "+c.name+" is selected", fmt.Sprintf(`nf.chosen().includes(%s)`, admintest.JSString(c.name)))
			assert.Contains(t, evalStrings(b, `nf.picked()`), fmt.Sprintf(`{"stop_id":%q}`, c.id))

			b.Eval(fmt.Sprintf(`document.querySelector('.nt-chosen button[aria-label=%s]').click()`, admintest.JSString("Remove "+c.name)), nil)
			b.Until("stop named "+c.name+" is removed", fmt.Sprintf(`!nf.chosen().includes(%s)`, admintest.JSString(c.name)))
		}

		assertNoJSErrors(t, b)
	})

	t.Run("unknown_typed_stop_name", func(t *testing.T) {
		b := admintest.OpenBrowser(t)
		site, _ := noticesBrowserSite(t, &fakeNoticeStore{})
		b.Open(site, "/admin/notices/new", admintest.MapProbe+jsErrorProbe)
		b.Eval(noticeFormProbe, nil)

		b.Until("notice form initializes", `nf.by("stop-find") && nf.by("stops").hidden && window.maps && maps[0]`)

		for _, typed := range []string{"No Such Stop", "constructor", "__proto__", "toString", "hasOwnProperty"} {
			b.Eval(fmt.Sprintf(`nf.type("stop-find", %s)`, admintest.JSString(typed)), nil)
			b.Eval(`nf.by("stop-find").dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }))`, nil)
			assert.Empty(t, evalStrings(b, `nf.chosen()`), "unknown stop name %q must not select anything", typed)
		}

		assertNoJSErrors(t, b)
	})

	t.Run("route_id", func(t *testing.T) {
		ix := ridertest.FixtureIndexEdited(t, func(name string, body []byte) []byte {
			switch name {
			case "routes.txt":
				return appendGTFSLines(body,
					"constructor,A,3,Constructor,3,3,0077C0,FFFFFF",
					"__proto__,A,4,Proto,3,4,0077C0,FFFFFF",
					"toString,A,5,ToString,3,5,0077C0,FFFFFF",
					"hasOwnProperty,A,6,HasOwn,3,6,0077C0,FFFFFF",
				)
			case "trips.txt":
				return appendGTFSLines(body,
					"constructor,WEEKDAY,TC,S1,North,0",
					"__proto__,WEEKDAY,TP,S1,North,0",
					"toString,WEEKDAY,TS,S1,North,0",
					"hasOwnProperty,WEEKDAY,TH,S1,North,0",
				)
			case "stop_times.txt":
				return appendGTFSLines(body,
					"TC,08:00:00,08:00:00,ST1,1,0.000000",
					"TC,08:10:00,08:10:00,ST3,2,1001.000000",
					"TP,08:00:00,08:00:00,ST1,1,0.000000",
					"TP,08:10:00,08:10:00,ST3,2,1001.000000",
					"TS,08:00:00,08:00:00,ST1,1,0.000000",
					"TS,08:10:00,08:10:00,ST3,2,1001.000000",
					"TH,08:00:00,08:00:00,ST1,1,0.000000",
					"TH,08:10:00,08:10:00,ST3,2,1001.000000",
				)
			}
			return body
		})

		b := admintest.OpenBrowser(t)
		site, _ := noticesBrowserSiteOver(t, ix, &fakeNoticeStore{})
		b.Open(site, "/admin/notices/new", admintest.MapProbe+jsErrorProbe)
		b.Eval(noticeFormProbe, nil)

		b.Until("notice form initializes", `nf.by("stop-find") && nf.by("stops").hidden && window.maps && maps[0]`)

		for i, id := range []string{"R1", "constructor", "__proto__", "toString", "hasOwnProperty"} {
			b.Eval(fmt.Sprintf(`document.querySelector('input[data-route=%s]').click()`, admintest.JSString(id)), nil)
			b.Until("route line drawn for "+id, fmt.Sprintf(`nf.lines() === %d`, i+1))
		}

		assertNoJSErrors(t, b)
	})
}
