package admin

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/notices"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

// doubleSubmitSite is the admin site with a page for API keys and one for
// notices. Each post is counted and then handed to answer, which gets the
// site's own handler.
func doubleSubmitSite(t *testing.T, posts *atomic.Int32, answer func(site http.Handler, w http.ResponseWriter, r *http.Request)) *httptest.Server {
	t.Helper()
	ix := ridertest.PlainFixtureIndex(t)
	ui := newTestAdminUI(t)
	ui.apiKeys = &copyKeys{}
	ui.noticeStore = &fakeNoticeStore{}
	ui.SetNotices(notices.NewBoard(nil, func() *rider.Index { return ix }))
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	RegisterAdminUI(mux, ui)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The notice form's script posts here for the reach as it is filled in.
		if r.Method != http.MethodPost || r.URL.Path == "/admin/notices/reach" {
			mux.ServeHTTP(w, r)
			return
		}
		posts.Add(1)
		answer(mux, w, r)
	}))
	t.Cleanup(site.Close)
	return site
}

// TestShell_ADoubleClickSendsAFormOnce: the page stays up until the server
// answers, and a second click in that time must not make a second key or
// publish a notice twice.
func TestShell_ADoubleClickSendsAFormOnce(t *testing.T) {
	const publish = `document.querySelector("[data-notice-form] [type=submit]")`
	const fillNotice = `
		document.querySelector('input[name="covers"][value="network"]').click();
		document.querySelector('input[name="open"]').click();
		document.querySelector("#header").value = "Buses are diverted";
		document.querySelector("#description").value = "Use the next stop.";`
	cases := []struct {
		name string
		page string
		fill string
		// send sends the form, and again is the second click.
		send, again string
		done        string
	}{
		{
			name:  "Create key",
			page:  "/admin/api-keys",
			fill:  `document.querySelector("#name").value = "Trip planner"`,
			send:  `document.querySelector('form[action="/admin/api-keys"] button').click()`,
			again: `document.querySelector('form[action="/admin/api-keys"] button').click()`,
			done:  `document.querySelector("#new-key")`,
		},
		{
			name:  "Publish notice",
			page:  "/admin/notices/new",
			fill:  `document.querySelector('input[name="effect"][value="DETOUR"]').click();` + fillNotice,
			send:  publish + `.click()`,
			again: publish + `.click()`,
			done:  `location.pathname === "/admin/notices"`,
		},
		{
			// A confirm dialog's OK sends the form itself, with no submit event.
			name:  "Publish notice, after its dialog",
			page:  "/admin/notices/new",
			fill:  `document.querySelector('input[name="effect"][value="NO_SERVICE"]').click();` + fillNotice,
			send:  publish + `.click(); document.querySelector("dialog.dialog [data-yes]").click()`,
			again: publish + `.click(); document.querySelector("dialog.dialog[open] [data-yes]")?.click()`,
			done:  `location.pathname === "/admin/notices"`,
		},
	}
	b := admintest.OpenBrowser(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := b.In(t)
			var posts atomic.Int32
			site := doubleSubmitSite(t, &posts, func(site http.Handler, w http.ResponseWriter, r *http.Request) {
				// Long enough for the second click to come first.
				time.Sleep(time.Second)
				site.ServeHTTP(w, r)
			})

			b.Open(site, tc.page, "")
			b.Eval(tc.fill, nil)
			b.Eval(`(async () => { `+tc.send+`; await new Promise((done) => setTimeout(done, 200)); `+tc.again+`; })()`, nil)
			b.Until("the next page has come", `document.readyState === "complete" && (`+tc.done+`)`)

			assert.EqualValues(t, 1, posts.Load(), "the form is sent once")
		})
	}
}

// TestShell_AFormIsSentAgainAfterBack: a page brought back by Back is as it
// was left, and its form works again.
func TestShell_AFormIsSentAgainAfterBack(t *testing.T) {
	b := admintest.OpenBrowser(t)
	var posts atomic.Int32
	// With no content to show, the browser stays on the page.
	site := doubleSubmitSite(t, &posts, func(_ http.Handler, w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	const click = `document.querySelector('form[action="/admin/api-keys"] button').click()`

	b.Open(site, "/admin/api-keys", "")
	b.Eval(`document.querySelector("#name").value = "Trip planner"; `+click, nil)
	assert.Eventually(t, func() bool { return posts.Load() == 1 }, 5*time.Second, 20*time.Millisecond)

	b.Eval(`window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true })); `+click, nil)
	assert.Eventually(t, func() bool { return posts.Load() == 2 }, 5*time.Second, 20*time.Millisecond, "the form is sent again")
}
