package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin"
	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const keptForAYear = "public, max-age=31536000, immutable"

// siteAssetVersion is the version in the addresses the site's pages give
// their static files, as the login page names its stylesheet.
func siteAssetVersion(t *testing.T, h http.Handler) string {
	t.Helper()
	page := admintest.Request(h, http.MethodGet, "/admin/login")
	require.Equal(t, http.StatusOK, page.Code)
	m := regexp.MustCompile(`"/static/([0-9a-f]{12})/css/admin\.css"`).FindStringSubmatch(page.Body.String())
	require.NotNil(t, m, "the login page names the stylesheet at its versioned address")
	return m[1]
}

// siteAssetURL is the address the site's pages ask h for the static file
// name at.
func siteAssetURL(t *testing.T, h http.Handler, name string) string {
	t.Helper()
	return "/static/" + siteAssetVersion(t, h) + "/" + name
}

// getPage sends h a GET signed in as an admin, or signed out for the sign-in
// page, which is for a visitor with no session.
func getPage(t *testing.T, h http.Handler, path string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if path != "/admin/login" {
		req.AddCookie(admintest.CookieFor(t, "admin"))
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

// serverCatalog is the driver catalog over the fixture schedule, asked on the
// day the catalog's own tests ask on, and the schedule, which main shares with
// the rest of the server.
func serverCatalog(t *testing.T) (*api.GTFSCatalog, func() *rider.Index) {
	t.Helper()
	ix, err := rider.LoadIndex(context.Background(), "../rider/testdata/fixture.zip", nil, ridertest.CatalogNow)
	require.NoError(t, err)
	index := func() *rider.Index { return ix }
	c := api.NewGTFSCatalog(index, rider.DefaultThresholds())
	c.SetClock(func() time.Time { return ridertest.CatalogNow })
	return c, index
}

// newSiteHandler is the server's whole handler with the fixture schedule
// loaded, as main builds it.
func newSiteHandler(t *testing.T) http.Handler {
	t.Helper()
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	ll := auth.NewLoginRateLimiter()
	t.Cleanup(ll.Stop)
	catalog, index := serverCatalog(t)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, index, reportertest.Settings)
	h, err := newHandler(&admintest.NoopStore{}, tracker, nil, ll, ll, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(), admin.AdminUIConfig{Enabled: true, StalenessThreshold: 5 * time.Minute}, false, "", nil, catalog, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now), nil)
	require.NoError(t, err)
	return h
}

func TestStaticAssets_AVersionedAddressIsKeptForAYear(t *testing.T) {
	h := newTestHandler(t, true)
	types := map[string]string{
		".css": "text/css", ".js": "text/javascript", ".svg": "image/svg+xml",
		".woff2": "font/woff2", ".png": "image/png", ".txt": "text/plain",
	}

	for name, body := range admintest.EmbeddedStaticFiles(t) {
		address := siteAssetURL(t, h, name)
		require.Regexp(t, `^/static/[0-9a-f]{12}/`+regexp.QuoteMeta(name)+`$`, address)

		w := admintest.Request(h, http.MethodGet, address)

		require.Equal(t, http.StatusOK, w.Code, name)
		assert.Equal(t, keptForAYear, w.Header().Get("Cache-Control"), name)
		assert.Regexp(t, `^"[0-9a-f]{16}"$`, w.Header().Get("ETag"), name)
		wantType, known := types[filepath.Ext(name)]
		require.True(t, known, "%s: a new kind of static file needs its Content-Type checked here", name)
		assert.True(t, strings.HasPrefix(w.Header().Get("Content-Type"), wantType), "%s is sent as %s", name, w.Header().Get("Content-Type"))
		assert.Equal(t, strconv.Itoa(len(body)), w.Header().Get("Content-Length"), name)
		assert.True(t, string(body) == w.Body.String(), "%s is not the embedded file", name)
	}
}

// Without the version, or with another release's, the file is the current
// one and the browser is told to ask each time: only the address of this
// server's own version may be kept without asking.
func TestStaticAssets_AnyOtherAddressAsksEachTime(t *testing.T) {
	h := newTestHandler(t, true)
	script := admintest.EmbeddedStaticFiles(t)["js/app.js"]

	for _, address := range []string{"/static/js/app.js", "/static/0123456789ab/js/app.js"} {
		w := admintest.Request(h, http.MethodGet, address)
		require.Equal(t, http.StatusOK, w.Code, address)
		assert.Equal(t, "no-cache", w.Header().Get("Cache-Control"), address)
		// Not assert.Equal: on failure it prints the whole script.
		assert.True(t, string(script) == w.Body.String(), "%s is not the embedded script", address)
		etag := w.Header().Get("ETag")
		require.NotEmpty(t, etag, address)

		same := admintest.Request(h, http.MethodGet, address, "If-None-Match", etag)
		assert.Equal(t, http.StatusNotModified, same.Code, address)
		assert.Empty(t, same.Body.String(), address)
		assert.Equal(t, etag, same.Header().Get("ETag"), address)
		assert.Equal(t, "no-cache", same.Header().Get("Cache-Control"), address)

		changed := admintest.Request(h, http.MethodGet, address, "If-None-Match", `"0000000000000000"`)
		assert.Equal(t, http.StatusOK, changed.Code, address)
		assert.True(t, string(script) == changed.Body.String(), "%s is not the embedded script", address)
	}
}

func TestStaticAssets_SendsTextCompressed(t *testing.T) {
	h := newTestHandler(t, true)
	embedded := admintest.EmbeddedStaticFiles(t)

	for _, name := range []string{"css/admin.css", "js/app.js", "js/map.js", "icons.svg", "vendor/leaflet/leaflet.js", "vendor/leaflet/leaflet.css"} {
		body := embedded[name]
		require.NotEmpty(t, body, name)

		w := admintest.Request(h, http.MethodGet, siteAssetURL(t, h, name), "Accept-Encoding", "gzip, deflate, br")

		require.Equal(t, http.StatusOK, w.Code, name)
		require.Equal(t, "gzip", w.Header().Get("Content-Encoding"), name)
		assert.Equal(t, "Accept-Encoding", w.Header().Get("Vary"), name)
		assert.Equal(t, keptForAYear, w.Header().Get("Cache-Control"), name)
		assert.Equal(t, strconv.Itoa(w.Body.Len()), w.Header().Get("Content-Length"), name)
		assert.Less(t, w.Body.Len(), len(body)/2, name)
		assert.True(t, string(body) == admintest.Gunzip(t, w.Body.Bytes()), "%s does not unpack to the embedded file", name)

		// A weak ETag: the same file in other bytes. It answers a 304 too.
		etag := w.Header().Get("ETag")
		require.Regexp(t, `^W/"[0-9a-f]{16}"$`, etag, name)
		same := admintest.Request(h, http.MethodGet, siteAssetURL(t, h, name), "Accept-Encoding", "gzip", "If-None-Match", etag)
		assert.Equal(t, http.StatusNotModified, same.Code, name)
		assert.Empty(t, same.Body.String(), name)

		// A client that does not ask gets the file as it is, and a cache
		// between is still told the answer depends on what was asked.
		plain := admintest.Request(h, http.MethodGet, siteAssetURL(t, h, name))
		assert.Empty(t, plain.Header().Get("Content-Encoding"), name)
		assert.Equal(t, "Accept-Encoding", plain.Header().Get("Vary"), name)
		assert.Equal(t, strings.TrimPrefix(etag, "W/"), plain.Header().Get("ETag"), name)
		assert.True(t, string(body) == plain.Body.String(), "%s is not the embedded file", name)
	}

	head := admintest.Request(h, http.MethodHead, siteAssetURL(t, h, "css/admin.css"), "Accept-Encoding", "gzip")
	assert.Equal(t, http.StatusOK, head.Code)
	assert.Equal(t, "gzip", head.Header().Get("Content-Encoding"))
	assert.Empty(t, head.Body.String())
}

// The font and the images are compressed already, and gzip would only add to
// them.
func TestStaticAssets_SendsCompressedFilesAsTheyAre(t *testing.T) {
	h := newTestHandler(t, true)
	embedded := admintest.EmbeddedStaticFiles(t)

	for _, name := range []string{"fonts/google-sans-flex.woff2", "vendor/leaflet/images/marker-icon.png"} {
		w := admintest.Request(h, http.MethodGet, siteAssetURL(t, h, name), "Accept-Encoding", "gzip")

		require.Equal(t, http.StatusOK, w.Code, name)
		assert.Empty(t, w.Header().Get("Content-Encoding"), name)
		assert.Empty(t, w.Header().Get("Vary"), name)
		assert.True(t, string(embedded[name]) == w.Body.String(), "%s is not the embedded file", name)
	}
}

// A folder is no file: the listing the standard file server gave is gone.
func TestStaticAssets_NotFound(t *testing.T) {
	h := newTestHandler(t, true)
	version := siteAssetVersion(t, h)

	for _, address := range []string{
		"/static/",
		"/static/js/",
		"/static/js",
		"/static/js/nope.js",
		"/static/" + version + "/",
		"/static/" + version + "/js/nope.js",
		"/static/" + version + "/" + version + "/js/app.js",
	} {
		w := admintest.Request(h, http.MethodGet, address)
		assert.Equal(t, http.StatusNotFound, w.Code, address)
		assert.Empty(t, w.Header().Get("Cache-Control"), address)
		assert.Empty(t, w.Header().Get("ETag"), address)
	}
}

// The three page skeletons (the shell, sign-in and the error page) each
// preload the font. The preload only helps if it names the very address the
// stylesheet's own reference to the font resolves to: at any other, the
// browser downloads the font twice.
func TestStaticAssets_ThePreloadIsTheFontTheStylesheetAsksFor(t *testing.T) {
	h := newSiteHandler(t)
	preload := regexp.MustCompile(`<link rel="preload" href="([^"]+)" as="font" type="font/woff2" crossorigin>`)
	stylesheet := regexp.MustCompile(`<link rel="stylesheet" href="([^"]+/css/admin\.css)">`)
	fontInCSS := regexp.MustCompile(`url\(([^)]+\.woff2)\)`)

	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/admin/more", http.StatusOK},
		{"/admin/login", http.StatusOK},
		{"/admin/no-such-page", http.StatusNotFound},
	} {
		page := getPage(t, h, tc.path)
		require.Equal(t, tc.status, page.Code, tc.path)
		html := page.Body.String()
		preloaded := preload.FindStringSubmatch(html)
		require.NotNil(t, preloaded, "%s preloads the font", tc.path)
		sheet := stylesheet.FindStringSubmatch(html)
		require.NotNil(t, sheet, "%s links the stylesheet", tc.path)

		css := admintest.Request(h, http.MethodGet, sheet[1])
		require.Equal(t, http.StatusOK, css.Code)
		inCSS := fontInCSS.FindStringSubmatch(css.Body.String())
		require.NotNil(t, inCSS, "the stylesheet names its font")
		base, err := url.Parse(sheet[1])
		require.NoError(t, err)
		font, err := base.Parse(strings.Trim(inCSS[1], `"'`))
		require.NoError(t, err)
		assert.Equal(t, font.String(), preloaded[1], "%s preloads the address the stylesheet's font resolves to", tc.path)

		got := admintest.Request(h, http.MethodGet, preloaded[1])
		assert.Equal(t, http.StatusOK, got.Code)
		assert.Equal(t, "font/woff2", got.Header().Get("Content-Type"))
		assert.Equal(t, keptForAYear, got.Header().Get("Cache-Control"), "the font is fetched once and kept")
	}
}

// Every page names its tab's icon. Without one a browser asks for
// /favicon.ico, which is not there: a 404 in the console and in the server's
// log on each first visit.
func TestStaticAssets_EveryPageNamesItsIcon(t *testing.T) {
	h := newSiteHandler(t)
	icon := regexp.MustCompile(`<link rel="icon" href="(/static/[^"]+)" type="image/svg\+xml">`)

	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/admin/login", http.StatusOK},
		{"/admin/more", http.StatusOK},
		{"/admin/trips/no-such-trip", http.StatusNotFound},
	} {
		page := getPage(t, h, tc.path)
		require.Equal(t, tc.status, page.Code, tc.path)
		m := icon.FindStringSubmatch(page.Body.String())
		require.NotNil(t, m, "%s names an icon", tc.path)
		got := admintest.Request(h, http.MethodGet, m[1])
		require.Equal(t, http.StatusOK, got.Code, tc.path)
		assert.Equal(t, "image/svg+xml", got.Header().Get("Content-Type"), tc.path)
	}
}

// What a first visit downloads: the page and every static file it names, as
// sent to a browser that accepts gzip. A later visit downloads the page
// alone. The budgets are 70 KB for a page and 140 KB for the live map, whose
// timetable and tiles come on top.
func TestStaticAssets_FirstVisitBudgets(t *testing.T) {
	h := newSiteHandler(t)
	staticAddresses := regexp.MustCompile(`(?:href|src)="(/static/[^"#]+)`)

	for _, tc := range []struct {
		path string
		// files is how many static files the page names: the stylesheet, the
		// font, the icons and the tab's icon, the shell's two scripts, and the
		// map's Leaflet with the script the two maps share.
		files  int
		budget int
	}{
		{"/admin/login", 4, 70_000},
		{"/admin/more", 6, 70_000},
		{"/admin/trips", 6, 70_000},
		{"/admin/map", 10, 140_000},
	} {
		page := getPage(t, h, tc.path, "Accept-Encoding", "gzip")
		require.Equal(t, http.StatusOK, page.Code, tc.path)
		require.Equal(t, "gzip", page.Header().Get("Content-Encoding"), tc.path)
		total := page.Body.Len()
		seen := map[string]struct{}{}
		for _, m := range staticAddresses.FindAllStringSubmatch(admintest.Gunzip(t, page.Body.Bytes()), -1) {
			if _, again := seen[m[1]]; again {
				continue
			}
			seen[m[1]] = struct{}{}
			file := admintest.Request(h, http.MethodGet, m[1], "Accept-Encoding", "gzip")
			require.Equal(t, http.StatusOK, file.Code, m[1])
			assert.Equal(t, keptForAYear, file.Header().Get("Cache-Control"), "%s names %s, which is kept", tc.path, m[1])
			total += file.Body.Len()
		}
		require.Len(t, seen, tc.files, "the static files %s names", tc.path)
		assert.LessOrEqual(t, total, tc.budget, "a first visit to %s", tc.path)
	}
}

// Each of the site's own files, as sent to a browser that accepts gzip, with
// a tenth of room over its size when the budget was set. Past that, the file
// has grown enough to be looked at before its budget is raised.
func TestStaticAssets_FileBudgets(t *testing.T) {
	h := newTestHandler(t, true)
	budgets := map[string]int{
		"css/admin.css":                18_000,
		"favicon.svg":                  700,
		"fonts/google-sans-flex.woff2": 35_800,
		"icons.svg":                    7_000,
		"js/app.js":                    8_650,
		"js/early.js":                  1_200,
		"js/line.js":                   1_400,
		"js/map.js":                    12_500,
		"js/maps.js":                   4_600,
		"js/notice_print.js":           1_250,
		"js/notices.js":                5_200,
		"js/trip_detail.js":            6_800,
		"vendor/leaflet/leaflet.css":   3_900,
		"vendor/leaflet/leaflet.js":    47_000,

		// On the two map pages, and only when there is a map file.
		"js/map-file.js":                                4_700,
		"vendor/pmtiles/pmtiles.js":                     8_900,
		"vendor/protomaps-leaflet/protomaps-leaflet.js": 41_800,
	}
	for name := range admintest.EmbeddedStaticFiles(t) {
		// The licence texts and Leaflet's stock images are on no page.
		if strings.HasSuffix(name, ".txt") || strings.HasPrefix(name, "vendor/leaflet/images/") {
			continue
		}
		budget, ok := budgets[name]
		require.True(t, ok, "%s is a new static file: give it a budget here", name)

		w := admintest.Request(h, http.MethodGet, siteAssetURL(t, h, name), "Accept-Encoding", "gzip")

		require.Equal(t, http.StatusOK, w.Code, name)
		assert.LessOrEqual(t, w.Body.Len(), budget, "%s as sent", name)
	}
}
