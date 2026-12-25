package admin

import (
	"errors"
	"html/template"
	"io"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/web"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// embeddedAssets is the static file set the server builds from web/static.
func embeddedAssets(t *testing.T) *staticAssets {
	t.Helper()
	assets, err := embeddedStatic()
	require.NoError(t, err)
	return assets
}

// assetURL is the address a page asks for the static file name at.
func assetURL(t *testing.T, name string) string {
	t.Helper()
	u, err := embeddedAssets(t).url(name)
	require.NoError(t, err)
	return u
}

func TestNewStaticAssets_VersionFollowsTheFiles(t *testing.T) {
	text := strings.Repeat("body { color: red } ", 200)
	build := func(t *testing.T, fsys fstest.MapFS) *staticAssets {
		t.Helper()
		assets, err := newStaticAssets(fsys, "web/static")
		require.NoError(t, err)
		return assets
	}
	base := func() fstest.MapFS {
		return fstest.MapFS{
			"web/static/css/admin.css": {Data: []byte(text)},
			"web/static/js/app.js":     {Data: []byte("var a = 1;")},
			"web/templates/base.html":  {Data: []byte("not a static file")},
		}
	}

	first := build(t, base())
	require.Regexp(t, `^[0-9a-f]{12}$`, first.version)
	assert.Equal(t, first.version, build(t, base()).version, "the same files are the same version")
	assert.Len(t, first.files, 2, "only what is under the root")

	edited := base()
	edited["web/static/js/app.js"] = &fstest.MapFile{Data: []byte("var a = 2;")}
	second := build(t, edited)
	assert.NotEqual(t, first.version, second.version, "an edited file is a new version")
	assert.NotEqual(t, first.files["js/app.js"].etag, second.files["js/app.js"].etag)
	assert.Equal(t, first.files["css/admin.css"].etag, second.files["css/admin.css"].etag, "a file that did not change keeps its ETag")

	renamed := base()
	renamed["web/static/js/main.js"] = renamed["web/static/js/app.js"]
	delete(renamed, "web/static/js/app.js")
	assert.NotEqual(t, first.version, build(t, renamed).version, "a renamed file is a new version")

	added := base()
	added["web/static/js/line.js"] = &fstest.MapFile{Data: []byte("var b;")}
	assert.NotEqual(t, first.version, build(t, added).version, "an added file is a new version")
}

// The server image has no list of types by extension beyond Go's own few,
// which leaves out .woff2: the type is then read from the file itself.
func TestNewStaticAssets_ReadsATypeTheExtensionDoesNotGive(t *testing.T) {
	assets, err := newStaticAssets(fstest.MapFS{
		"static/admin.css":      {Data: []byte("body { color: red }")},
		"static/font.webfont-2": {Data: []byte("wOF2 and the rest of a font")},
	}, "static")
	require.NoError(t, err)

	require.NotNil(t, assets.files["admin.css"])
	require.NotNil(t, assets.files["font.webfont-2"])
	assert.Equal(t, "text/css; charset=utf-8", assets.files["admin.css"].contentType)
	assert.Equal(t, "font/woff2", assets.files["font.webfont-2"].contentType)
}

func TestNewStaticAssets_ForcesFontWoff2RegardlessOfHostMimeTypes(t *testing.T) {
	assets, err := newStaticAssets(fstest.MapFS{
		"static/fonts/font.woff2": {Data: []byte("non-woff2-magic-bytes")},
	}, "static")
	require.NoError(t, err)

	require.NotNil(t, assets.files["fonts/font.woff2"])
	assert.Equal(t, "font/woff2", assets.files["fonts/font.woff2"].contentType)
}

func TestNewStaticAssets_CompressesOnlyWhatShrinks(t *testing.T) {
	text := strings.Repeat("body { color: red } ", 200)
	// Bytes with no pattern to them, as a compressed font's are.
	noise := make([]byte, 4000)
	seed := uint32(1)
	for i := range noise {
		seed = seed*1664525 + 1013904223
		noise[i] = byte(seed >> 24)
	}
	assets, err := newStaticAssets(fstest.MapFS{
		"static/admin.css":  {Data: []byte(text)},
		"static/font.woff2": {Data: noise},
	}, "static")
	require.NoError(t, err)

	css, font := assets.files["admin.css"], assets.files["font.woff2"]
	require.NotNil(t, css)
	require.NotNil(t, font)
	assert.Equal(t, text, admintest.Gunzip(t, css.gzipped))
	assert.Nil(t, font.gzipped, "gzip barely shrinks it")
}

// unreadableFS lists its files and fails to read them.
type unreadableFS struct{ fstest.MapFS }

func (unreadableFS) ReadFile(string) ([]byte, error) { return nil, errors.New("disk gone") }

func TestNewStaticAssets_ReportsAFileItCannotRead(t *testing.T) {
	_, err := newStaticAssets(os.DirFS(t.TempDir()), "missing")
	require.ErrorContains(t, err, "read static files")
	require.ErrorIs(t, err, fs.ErrNotExist)

	_, err = newStaticAssets(unreadableFS{fstest.MapFS{"static/app.js": {Data: []byte("var a;")}}}, "static")
	require.ErrorContains(t, err, "read static files: disk gone")
}

// A template that names a file the server does not have fails to render,
// rather than sending the browser to a 404.
func TestStaticAssets_ATemplateCannotNameAMissingFile(t *testing.T) {
	assets := embeddedAssets(t)
	_, err := assets.url("js/nope.js")
	require.ErrorContains(t, err, `no static file "js/nope.js"`)

	tmpl := template.Must(template.New("page").Funcs(template.FuncMap{"asset": assets.url}).Parse(`<script src="{{asset "js/nope.js"}}"></script>`))
	err = tmpl.Execute(io.Discard, nil)
	require.ErrorContains(t, err, `no static file "js/nope.js"`)
}

// Every template names its static files through asset, and each name is a
// file the server has. The site's own scripts and stylesheet name others by
// a relative address or one read from the page. A bare /static/ address
// would work, and be downloaded again on every page.
func TestStaticAssets_NothingNamesAFileByABareAddress(t *testing.T) {
	assets := embeddedAssets(t)
	named := regexp.MustCompile(`\{\{asset "([^"]+)"\}\}`)
	names := 0
	require.NoError(t, fs.WalkDir(web.Files, "templates", func(p string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		body, err := fs.ReadFile(web.Files, p)
		require.NoError(t, err)
		assert.NotContains(t, string(body), "/static/", "%s names a static file without asset", p)
		for _, m := range named.FindAllStringSubmatch(string(body), -1) {
			names++
			_, err := assets.url(m[1])
			assert.NoError(t, err, "%s names %s", p, m[1])
		}
		return nil
	}))
	assert.Greater(t, names, 10, "the templates name their static files")

	for name, body := range admintest.EmbeddedStaticFiles(t) {
		if strings.HasPrefix(name, "vendor/") || strings.HasSuffix(name, ".txt") {
			continue
		}
		assert.False(t, strings.Contains(string(body), "/static/"), "%s names a static file by a bare address", name)
	}
}
