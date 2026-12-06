package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// signInWays are the two ways in, each as a function that tries email and
// password on a server whose accounts are users, tries times, and returns the
// status of each answer.
var signInWays = []struct {
	name, via string
	try       func(t *testing.T, users auth.UserFetcher, failures auth.FailedSignInNoter, tries int, email, password string) []int
}{
	{"API", audit.AuditViaAPI, func(t *testing.T, users auth.UserFetcher, failures auth.FailedSignInNoter, tries int, email, password string) []int {
		limiter := auth.NewLoginRateLimiter()
		t.Cleanup(limiter.Stop)
		handler := auth.HandleLogin(users, authtest.NewFakeRefreshTokens(), failures, authtest.TestSecret, authtest.TestTTLs, limiter, true)
		codes := make([]int, 0, tries)
		for range tries {
			body, err := json.Marshal(auth.LoginRequest{Email: email, Password: password})
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			handler(w, sentThroughProxy(req))
			codes = append(codes, w.Code)
		}
		return codes
	}},
	{"admin site", audit.AuditViaAdmin, func(t *testing.T, users auth.UserFetcher, failures auth.FailedSignInNoter, tries int, email, password string) []int {
		ui := newTestAdminUI(t)
		ui.cfg.TrustProxy = true
		ui.users, ui.failedSignIns = users, failures
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)
		codes := make([]int, 0, tries)
		for range tries {
			form := url.Values{"email": {email}, "password": {password}}
			req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, sentThroughProxy(req))
			codes = append(codes, w.Code)
		}
		return codes
	}},
}

// failingUsers is a UserFetcher that can't look anyone up.
type failingUsers struct{ fakeUserFetcher }

func (failingUsers) GetUserByEmail(context.Context, string) (*model.User, error) {
	return nil, errors.New("connection refused")
}

// TestFailedSignIns_WhichAreRecorded tries each kind of sign-in that can fail,
// both ways in, through the real recorder.
func TestFailedSignIns_WhichAreRecorded(t *testing.T) {
	// Five failed sign-ins for one email fit in the limiter's window; its own
	// tests pin the number.
	const signInsPerEmail = 5
	deactivated := func(role string) *model.User {
		u := sessionAccount(t, role)
		u.Active = false
		return u
	}
	unreadable := sessionAccount(t, model.RoleAdmin)
	unreadable.PasswordHash = "not a hash"
	tests := []struct {
		name     string
		user     *model.User
		email    string
		password string
		tries    int
		want     []int // the attempts in each row
	}{
		{"an admin's wrong password", sessionAccount(t, model.RoleAdmin), "admin@test.com", "nope", 1, []int{1}},
		{"a viewer's wrong password", sessionAccount(t, model.RoleViewer), "viewer@test.com", "nope", 1, []int{1}},
		{"a deactivated admin's right password", deactivated(model.RoleAdmin), "admin@test.com", admintest.SessionPassword, 1, []int{1}},
		{"a deactivated viewer's wrong password", deactivated(model.RoleViewer), "viewer@test.com", "nope", 1, []int{1}},
		{"an unknown email", sessionAccount(t, model.RoleAdmin), "ghost@test.com", "nope", 1, []int{}},
		{"a driver's wrong password", sessionAccount(t, model.RoleDriver), "driver@test.com", "nope", 1, []int{}},
		{"a deactivated driver", deactivated(model.RoleDriver), "driver@test.com", admintest.SessionPassword, 1, []int{}},
		{"the right password", sessionAccount(t, model.RoleAdmin), "admin@test.com", admintest.SessionPassword, 1, []int{}},
		{"a driver's right password", sessionAccount(t, model.RoleDriver), "driver@test.com", admintest.SessionPassword, 1, []int{}},
		{"a hash that can't be read", unreadable, "admin@test.com", admintest.SessionPassword, 1, []int{}},
		{"tries past the limit", sessionAccount(t, model.RoleAdmin), "admin@test.com", "nope", signInsPerEmail + 3, []int{1, signInsPerEmail - 1}},
	}
	for _, way := range signInWays {
		for _, tc := range tests {
			t.Run(way.name+": "+tc.name, func(t *testing.T) {
				h := authtest.NewRecorderHarness(t, &authtest.FakeFailedSignInStore{})
				users := &fakeUserFetcher{users: map[string]*model.User{tc.user.Email: tc.user}}

				codes := way.try(t, users, h, tc.tries, tc.email, tc.password)

				if len(tc.want) > 0 {
					require.Equal(t, http.StatusUnauthorized, codes[0])
				}
				if tc.tries > 1 {
					require.Equal(t, http.StatusTooManyRequests, codes[len(codes)-1], "the limit was reached")
				}
				h.Stop()
				assert.Equal(t, tc.want, h.Store.Attempts())
				for _, row := range h.Store.Recorded() {
					assert.Equal(t, store.FailedSignIn{UserID: 9, IP: "198.51.100.9", Via: way.via}, row.FailedSignIn)
				}
			})
		}

		t.Run(way.name+": the database can't be read", func(t *testing.T) {
			h := authtest.NewRecorderHarness(t, &authtest.FakeFailedSignInStore{})
			codes := way.try(t, &failingUsers{}, h, 1, "admin@test.com", "nope")
			require.Equal(t, []int{http.StatusInternalServerError}, codes)
			h.Stop()
			assert.Empty(t, h.Store.Recorded())
		})
	}
}

// TestFailedSignIns_AnswerDoesNotWaitForTheRow: the sign-in is answered while
// the database holds the row up. Waiting for it is what would tell an admin's
// email from an unknown one.
func TestFailedSignIns_AnswerDoesNotWaitForTheRow(t *testing.T) {
	for _, way := range signInWays {
		t.Run(way.name, func(t *testing.T) {
			store := &authtest.FakeFailedSignInStore{Hold: make(chan struct{})}
			h := authtest.NewRecorderHarness(t, store)
			user := sessionAccount(t, model.RoleAdmin)
			users := &fakeUserFetcher{users: map[string]*model.User{user.Email: user}}

			answered := make(chan []int, 1)
			go func() { answered <- way.try(t, users, h, 3, user.Email, "nope") }()

			require.Eventually(t, func() bool { return len(answered) == 1 }, 5*time.Second, time.Millisecond, "the answer waited")
			assert.Equal(t, []int{http.StatusUnauthorized, http.StatusUnauthorized, http.StatusUnauthorized}, <-answered)
			assert.Empty(t, store.Recorded(), "no row is written yet")
			require.Eventually(t, store.Writing, 5*time.Second, time.Millisecond)
			close(store.Hold)
			h.Stop()
			assert.Equal(t, []int{1, 2}, store.Attempts())
		})
	}
}

// TestAuditPage_FailedSignInRows checks a failed sign-in, and a count of them,
// are by no one known, and that the server's own rows still name it.
func TestAuditPage_FailedSignInRows(t *testing.T) {
	at := time.Date(2026, 11, 24, 14, 5, 0, 0, time.UTC)
	log := &apitest.FakeAuditLog{Entries: []audit.AuditEntry{
		{
			ID: 4, At: at, ActorIP: "198.51.100.9", ObjectType: audit.AuditSession, ObjectID: "7", Action: audit.AuditSignInFail, AccountName: "Ana Diaz",
			After: apitest.FieldsJSON(t, audit.FailedSignInAudit{Via: audit.AuditViaAdmin, Attempts: 37}),
		},
		{
			ID: 3, At: at, ActorIP: "198.51.100.9", ObjectType: audit.AuditSession, ObjectID: "7", Action: audit.AuditSignInFail, AccountName: "Ana Diaz",
			After: apitest.FieldsJSON(t, audit.FailedSignInAudit{Via: audit.AuditViaAdmin, Attempts: 1}),
		},
		{
			ID: 2, At: at, ActorIP: "198.51.100.10", ObjectType: audit.AuditSession, ObjectID: "8", Action: audit.AuditSignInFail,
			After: apitest.FieldsJSON(t, audit.FailedSignInAudit{Via: audit.AuditViaAPI, Attempts: 2}),
		},
		{
			ID: 1, At: at, ObjectType: audit.AuditUser, ObjectID: "5", Action: audit.AuditCreate,
			After: apitest.FieldsJSON(t, audit.UserAudit{Name: "Administrator", Email: "boot@example.org", Role: model.RoleAdmin, Active: true}),
		},
	}}
	mux := newAuditMux(t, log)
	body := getAdminPage(t, mux, "/admin/audit")

	assert.Contains(t, body, `37 failed sign-ins as <a href="/admin/audit?id=7&amp;type=session">Ana Diaz</a>`)
	assert.Contains(t, body, `Failed sign-in as <a href="/admin/audit?id=7&amp;type=session">Ana Diaz</a>`)
	assert.Contains(t, body, `2 failed sign-ins as <a href="/admin/audit?id=8&amp;type=session">account 8</a>`)
	assert.Equal(t, 2, strings.Count(body, `<span class="muted">Unknown</span><span class="sub num">198.51.100.9</span>`))
	assert.Equal(t, 1, strings.Count(body, `<span class="muted">Server</span>`), "the account the server made, and nothing else")
	assert.Equal(t, 2, strings.Count(body, `<span class="muted">Through</span> Admin site`))

	req := httptest.NewRequest(http.MethodGet, "/admin/audit", nil)
	req.AddCookie(admintest.CookieFor(t, model.RoleViewer))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `<span class="muted">Unknown</span></td>`)
	assert.NotContains(t, w.Body.String(), "198.51.100.")
}
