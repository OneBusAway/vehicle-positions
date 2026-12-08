package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/admin"
	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/notices"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// TestNotices_ThroughTheServer is a rider notice against the database, from
// the admin API to the feed: published, it is the feed's one alert; changed,
// the alert changes under the same id; ended, the feed is empty again. Each
// write is in the audit log as the admin who made it, a viewer reads and
// cannot write, and a server started afterwards has the same board.
func TestNotices_ThroughTheServer(t *testing.T) {
	st := storetest.NewAuditTestStore(t)
	storetest.ClearNotices(t, st)
	ctx := context.Background()
	adminUser, err := st.CreateUser(ctx, "Ops", "aud-notice-ops@example.org", "a-password", model.RoleAdmin)
	require.NoError(t, err)
	viewer, err := st.CreateUser(ctx, "Watcher", "aud-notice-viewer@example.org", "a-password", model.RoleViewer)
	require.NoError(t, err)
	token := func(id int64, email, role string) string {
		t.Helper()
		tok, err := authtest.GenerateJWT(&model.User{ID: id, Email: email, Role: role}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
		require.NoError(t, err)
		return tok
	}
	asAdmin, asViewer := token(adminUser.ID, adminUser.Email, adminUser.Role), token(viewer.ID, viewer.Email, viewer.Role)

	ix := ridertest.PlainFixtureIndex(t)
	schedule := func() *rider.Index { return ix }
	serve := func() (http.Handler, *notices.Board) {
		t.Helper()
		open, err := st.ListOpenNotices(ctx, time.Now())
		require.NoError(t, err)
		board := notices.NewBoard(open, schedule)
		tracker := tracking.NewTracker(5 * time.Minute)
		t.Cleanup(tracker.Stop)
		ll := auth.NewLoginRateLimiter()
		t.Cleanup(ll.Stop)
		reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return nil }, reportertest.Settings)
		h, err := newHandler(serverStore{st, &admintest.NoopStore{}}, tracker, nil, ll, ll, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(),
			admin.AdminUIConfig{Enabled: true, TrustProxy: true, StalenessThreshold: 5 * time.Minute}, false, "", nil, nil, nil,
			alerting.NewAlertWatcher(st, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now), board)
		require.NoError(t, err)
		return h, board
	}
	h, _ := serve()
	send := func(h http.Handler, method, path, body, tok string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("X-Forwarded-For", "198.51.100.44")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	type notice struct {
		ID      int64  `json:"id"`
		State   string `json:"state"`
		InFeed  bool   `json:"in_feed"`
		Header  string `json:"header"`
		Targets []struct {
			RouteID string `json:"route_id"`
			StopID  string `json:"stop_id"`
		} `json:"targets"`
	}
	decode := func(w *httptest.ResponseRecorder, want int) notice {
		t.Helper()
		require.Equal(t, want, w.Code, w.Body.String())
		var n notice
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &n))
		return n
	}

	require.Empty(t, apitest.FetchFeed(t, h, "/gtfs-rt/service-alerts").GetEntity())
	mark := storetest.LastAuditID(t, st)

	published := decode(send(h, http.MethodPost, "/api/v1/admin/notices",
		`{"effect":"DETOUR","cause":"CONSTRUCTION","header":"Route 1: diverted","description":"Board at Stop ST1.",
		  "targets":[{"route_id":"R1"},{"route_id":"R1","stop_id":"ST2"}]}`, asAdmin), http.StatusCreated)
	assert.Equal(t, "live", published.State)
	assert.True(t, published.InFeed)
	entityID := fmt.Sprintf("notice-%d", published.ID)

	feed := apitest.FetchFeed(t, h, "/gtfs-rt/service-alerts")
	require.Len(t, feed.GetEntity(), 1)
	assert.Equal(t, entityID, feed.GetEntity()[0].GetId())
	alert := feed.GetEntity()[0].GetAlert()
	assert.Equal(t, "Route 1: diverted", alert.GetHeaderText().GetTranslation()[0].GetText())
	require.Len(t, alert.GetInformedEntity(), 2)
	assert.Equal(t, "ST2", alert.GetInformedEntity()[1].GetStopId())

	// A viewer reads it and cannot change it.
	read := decode(send(h, http.MethodGet, fmt.Sprintf("/api/v1/admin/notices/%d", published.ID), "", asViewer), http.StatusOK)
	assert.Equal(t, "Route 1: diverted", read.Header)
	assert.Len(t, read.Targets, 2)
	for _, write := range [][2]string{
		{http.MethodPost, "/api/v1/admin/notices"},
		{http.MethodPut, fmt.Sprintf("/api/v1/admin/notices/%d", published.ID)},
		{http.MethodPost, fmt.Sprintf("/api/v1/admin/notices/%d/end", published.ID)},
	} {
		w := send(h, write[0], write[1], `{"effect":"NO_SERVICE","header":"x","description":"y","whole_network":true}`, asViewer)
		assert.Equal(t, http.StatusForbidden, w.Code, "%s %s", write[0], write[1])
	}

	changed := decode(send(h, http.MethodPut, fmt.Sprintf("/api/v1/admin/notices/%d", published.ID),
		`{"effect":"NO_SERVICE","header":"Route 1: no service","description":"Until further notice.","whole_network":true}`, asAdmin), http.StatusOK)
	assert.Equal(t, published.ID, changed.ID)
	feed = apitest.FetchFeed(t, h, "/gtfs-rt/service-alerts")
	require.Len(t, feed.GetEntity(), 1)
	assert.Equal(t, entityID, feed.GetEntity()[0].GetId(), "the same alert, changed")
	alert = feed.GetEntity()[0].GetAlert()
	assert.Equal(t, "Route 1: no service", alert.GetHeaderText().GetTranslation()[0].GetText())
	require.Len(t, alert.GetInformedEntity(), 1)
	assert.Equal(t, "A", alert.GetInformedEntity()[0].GetAgencyId())

	// A server started now reads the same notice from the database.
	restarted, _ := serve()
	feed = apitest.FetchFeed(t, restarted, "/gtfs-rt/service-alerts")
	require.Len(t, feed.GetEntity(), 1)
	assert.Equal(t, entityID, feed.GetEntity()[0].GetId())

	ended := decode(send(h, http.MethodPost, fmt.Sprintf("/api/v1/admin/notices/%d/end", published.ID), "", asAdmin), http.StatusOK)
	assert.Equal(t, "ended", ended.State)
	assert.False(t, ended.InFeed)
	assert.Empty(t, apitest.FetchFeed(t, h, "/gtfs-rt/service-alerts").GetEntity(), "out of the feed at once")
	assert.Equal(t, http.StatusConflict, send(h, http.MethodPost, fmt.Sprintf("/api/v1/admin/notices/%d/end", published.ID), "", asAdmin).Code)

	var list struct {
		Count   int      `json:"count"`
		Notices []notice `json:"notices"`
	}
	w := send(h, http.MethodGet, "/api/v1/admin/notices?state=ended", "", asViewer)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	require.Equal(t, 1, list.Count)
	assert.Equal(t, published.ID, list.Notices[0].ID)
	w = send(h, http.MethodGet, "/api/v1/admin/notices", "", asViewer)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	assert.Zero(t, list.Count)

	rows := storetest.AuditRowsAfter(t, st, mark)
	require.Len(t, rows, 3, "the viewer's refused writes are not among them")
	for i, action := range []string{audit.AuditCreate, audit.AuditUpdate, audit.AuditEnd} {
		assert.Equal(t, audit.AuditNotice, rows[i].ObjectType)
		assert.Equal(t, storetest.IDText(published.ID), rows[i].ObjectID)
		assert.Equal(t, action, rows[i].Action)
		assert.Equal(t, adminUser.Email, rows[i].ActorEmail)
		assert.Equal(t, "198.51.100.44", rows[i].ActorIP)
	}
	assert.Contains(t, rows[1].Before, `"covers": "route R1, route R1 at stop ST2"`)
	assert.Contains(t, rows[1].After, `"covers": "network"`)

	// The log is read back by the notice's number.
	w = send(h, http.MethodGet, fmt.Sprintf("/api/v1/admin/audit?type=notice&id=%d", published.ID), "", asAdmin)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"count":3`)
}
