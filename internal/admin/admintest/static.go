package admintest

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/OneBusAway/vehicle-positions/web"
	"github.com/stretchr/testify/require"
)

// EmbeddedStaticFiles is every file under web/static, by its path below it.
func EmbeddedStaticFiles(t *testing.T) map[string][]byte {
	t.Helper()
	found := make(map[string][]byte)
	require.NoError(t, fs.WalkDir(web.Files, "static", func(p string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		body, err := fs.ReadFile(web.Files, p)
		found[strings.TrimPrefix(p, "static/")] = body
		return err
	}))
	require.NotEmpty(t, found)
	return found
}

// request sends h one request with the given headers.
func Request(h http.Handler, method, path string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}
