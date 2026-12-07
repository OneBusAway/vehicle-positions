package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin"
	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// changingStore is the server's store, with a change that comes after a sign-in
// has read the account and before it is done.
type changingStore struct {
	serverStore
	meanwhile func() error
}

func (s *changingStore) GetUserByEmail(ctx context.Context, email string) (*model.User, error) {
	user, err := s.serverStore.GetUserByEmail(ctx, email)
	if err == nil && s.meanwhile != nil {
		err = s.meanwhile()
	}
	return user, err
}

// TestSignIn_RacingAPasswordChange_ThroughTheServer: a sign-in with the password
// that another phone changes while it is under way is answered as one with a
// wrong password, hands out nothing, and is noted as failed. The next one, with
// the new password, signs in, and its token is good at once.
func TestSignIn_RacingAPasswordChange_ThroughTheServer(t *testing.T) {
	st := storetest.NewAuditTestStore(t)
	ctx := context.Background()
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return nil }, reportertest.Settings)

	ways := []struct {
		name, via string
		send      func(h http.Handler, password string) *httptest.ResponseRecorder
		// credential is what the answer signs in with, "" for nothing.
		credential func(t *testing.T, w *httptest.ResponseRecorder) string
		ok         int
		refusal    string
		// use sends it back, and returns the answer's code.
		use func(h http.Handler, credential string) int
	}{
		{"API", audit.AuditViaAPI, func(h http.Handler, password string) *httptest.ResponseRecorder {
			return authtest.PostLogin(h.ServeHTTP, "aud-ana@example.org", password)
		}, func(t *testing.T, w *httptest.ResponseRecorder) string {
			var tokens auth.LoginResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &tokens))
			return tokens.AccessToken
		}, http.StatusOK, "invalid email or password", func(h http.Handler, credential string) int {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/vehicles", nil)
			req.Header.Set("Authorization", "Bearer "+credential)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			return w.Code
		}},
		{"admin", audit.AuditViaAdmin, func(h http.Handler, password string) *httptest.ResponseRecorder {
			form := url.Values{"email": {"aud-ana@example.org"}, "password": {password}}
			req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			return w
		}, func(_ *testing.T, w *httptest.ResponseRecorder) string {
			for _, c := range w.Result().Cookies() {
				if c.Name == auth.SessionCookieName {
					return c.Value
				}
			}
			return ""
		}, http.StatusSeeOther, "Invalid email or password.", func(h http.Handler, credential string) int {
			req := httptest.NewRequest(http.MethodGet, "/admin/more", nil)
			req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: credential})
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			return w.Code
		}},
	}
	for _, way := range ways {
		t.Run(way.name, func(t *testing.T) {
			storetest.ClearAuditFixture(t, st)
			ana, err := st.CreateUser(ctx, "Ana", "aud-ana@example.org", "old password", model.RoleAdmin)
			require.NoError(t, err)
			noter := &admintest.NotedSignIns{}
			racing := &changingStore{serverStore: serverStore{st, noter}}
			limiter := auth.NewLoginRateLimiter()
			t.Cleanup(limiter.Stop)
			h, err := newHandler(racing, tracker, nil, limiter, limiter, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(),
				admin.AdminUIConfig{Enabled: true, StalenessThreshold: 5 * time.Minute}, false, "", nil, nil, nil,
				alerting.NewAlertWatcher(st, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now), nil)
			require.NoError(t, err)
			racing.meanwhile = storetest.OwnPasswordChange(t, st, ana.ID)
			mark := storetest.LastAuditID(t, st)

			w := way.send(h, "old password")

			assert.Equal(t, http.StatusUnauthorized, w.Code)
			assert.Contains(t, w.Body.String(), way.refusal)
			assert.Empty(t, way.credential(t, w))
			assert.Equal(t, []store.FailedSignIn{{UserID: ana.ID, IP: "192.0.2.1", Via: way.via}}, noter.Noted)
			rows := storetest.AuditRowsAfter(t, st, mark)
			require.Len(t, rows, 1)
			assert.Equal(t, audit.AuditPassword, rows[0].Action, "the change, and no sign-in")
			var kept, seen int
			require.NoError(t, st.Pool().QueryRow(ctx, "SELECT count(*) FROM refresh_tokens WHERE user_id = $1", ana.ID).Scan(&kept))
			assert.Equal(t, 1, kept, "only the other phone's")
			require.NoError(t, st.Pool().QueryRow(ctx, "SELECT count(last_seen_at) FROM users WHERE id = $1", ana.ID).Scan(&seen))
			assert.Zero(t, seen, "not a sign-in")

			racing.meanwhile = nil
			require.Equal(t, http.StatusUnauthorized, way.send(h, "old password").Code)
			w = way.send(h, "new password")
			require.Equal(t, way.ok, w.Code, w.Body.String())
			credential := way.credential(t, w)
			require.NotEmpty(t, credential)
			assert.Equal(t, http.StatusOK, way.use(h, credential))
		})
	}
}
