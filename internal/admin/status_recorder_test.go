package admin

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An import confirm that takes longer than WRITE_TIMEOUT, served as the
// server serves it, behind httpx.RequestLogger, still answers with its result: the
// drivers' passwords are on that page and nowhere else.
func TestImportConfirm_OutlastsTheWriteTimeout(t *testing.T) {
	ui := newImportTestUI(t, &fakeImporter{delay: 300 * time.Millisecond})
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	srv := httptest.NewUnstartedServer(httpx.RequestLogger(mux))
	srv.Config.WriteTimeout = 100 * time.Millisecond
	srv.Start()
	t.Cleanup(srv.Close)

	form := signedForm("vehicles", vehicleRowsFile(2), time.Now())
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/admin/import/vehicles/confirm", strings.NewReader(form.Encode()))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(admintest.CookieFor(t, "admin"))
	resp, err := srv.Client().Do(req)
	require.NoError(t, err, "the confirm's page reached the admin")
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, string(body), "<html")
}
