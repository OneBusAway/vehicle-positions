package app

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"strings"
	"testing"

	"github.com/OneBusAway/vehicle-positions/web"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// prefetchRule is the speculation rule the shell's script puts in the page.
type prefetchRule struct {
	Prefetch []struct {
		Where struct {
			And []struct {
				HrefMatches string `json:"href_matches"`
				Not         struct {
					HrefMatches string `json:"href_matches"`
				} `json:"not"`
			} `json:"and"`
		} `json:"where"`
		Eagerness string `json:"eagerness"`
	} `json:"prefetch"`
}

// The rule fetches admin pages ahead and nothing else: a download under
// /admin/ is not a page, and fetching one ahead only wastes it. Every GET
// route there that names a file must be one the rule leaves out, so a new
// kind of download fails here until the rule knows it.
func TestShell_FetchesPagesAheadButNotDownloads(t *testing.T) {
	script, err := fs.ReadFile(web.Files, "static/js/app.js")
	require.NoError(t, err)
	found := regexp.MustCompile(`ahead\.textContent = '(\{[^']+\})';`).FindSubmatch(script)
	require.NotNil(t, found, "app.js sets the prefetch rule")
	var rule prefetchRule
	require.NoError(t, json.Unmarshal(found[1], &rule), "the rule is JSON")

	require.Len(t, rule.Prefetch, 1)
	// moderate: when the pointer has rested on a link, or at the press.
	assert.Equal(t, "moderate", rule.Prefetch[0].Eagerness)
	require.Len(t, rule.Prefetch[0].Where.And, 2)
	assert.Equal(t, "/admin/*", rule.Prefetch[0].Where.And[0].HrefMatches)
	leftOut := rule.Prefetch[0].Where.And[1].Not.HrefMatches
	require.Equal(t, "/admin/*.csv", leftOut)

	var downloads []string
	for _, route := range extractRegisteredRoutes(t) {
		if route.method != http.MethodGet || !strings.HasPrefix(route.path, "/admin/") || path.Ext(route.path) == "" {
			continue
		}
		downloads = append(downloads, route.path)
		assert.Equal(t, path.Ext(leftOut), path.Ext(route.path), "%s serves a file, which the prefetch rule in app.js must leave out", route)
	}
	assert.Contains(t, downloads, "/admin/import/{kind}/template.csv")

	// A copy fetched ahead is dropped after ten seconds: the rule comes out,
	// and goes back in only later, or Chrome never sees it gone.
	assert.Regexp(t, `setInterval\(function \(\) \{ ahead\.remove\(\); setTimeout\(fetchAhead, 100\); \}, 10000\);`, string(script))
}
