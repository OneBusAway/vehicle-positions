package admin

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

func TestAdminLogin_RecordsLastSeen(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("password123"), store.BcryptCost)
	require.NoError(t, err)
	admin := &model.User{ID: 1, Email: "boss@test.com", PasswordHash: string(hash), Role: model.RoleAdmin, Active: true}
	driver := &model.User{ID: 2, Email: "drv@test.com", PasswordHash: string(hash), Role: model.RoleDriver, Active: true}
	inactive := &model.User{ID: 3, Email: "gone@test.com", PasswordHash: string(hash), Role: model.RoleAdmin, Active: false}

	// Each case gets its own admin UI, so its rate limiter starts empty.
	setup := func(t *testing.T) (*fakeUserFetcher, func(email, password string) *httptest.ResponseRecorder) {
		t.Helper()
		ui := newTestAdminUI(t)
		ui.stats = &fakeAdminStats{vehicles: 3, drivers: 2}
		users := &fakeUserFetcher{users: map[string]*model.User{admin.Email: admin, driver.Email: driver, inactive.Email: inactive}}
		ui.users = users
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)
		return users, func(email, password string) *httptest.ResponseRecorder {
			form := url.Values{"email": {email}, "password": {password}}
			req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			return w
		}
	}

	t.Run("a successful sign-in", func(t *testing.T) {
		users, post := setup(t)
		require.Equal(t, http.StatusSeeOther, post(admin.Email, "password123").Code)
		assert.Equal(t, []int64{admin.ID}, users.seen)
	})

	for _, tc := range []struct {
		name, email, password string
		code                  int
	}{
		{"a wrong password", admin.Email, "nope", http.StatusUnauthorized},
		{"an unknown email", "ghost@test.com", "password123", http.StatusUnauthorized},
		{"a deactivated user", inactive.Email, "password123", http.StatusUnauthorized},
		{"a driver, who may not use the admin", driver.Email, "password123", http.StatusForbidden},
	} {
		t.Run(tc.name+" is not recorded", func(t *testing.T) {
			users, post := setup(t)
			require.Equal(t, tc.code, post(tc.email, tc.password).Code)
			assert.Empty(t, users.seen)
		})
	}

	t.Run("a rate-limited attempt is not recorded", func(t *testing.T) {
		users, post := setup(t)
		// Five failed sign-ins for one email fit in the limiter's window.
		for range 5 {
			require.Equal(t, http.StatusUnauthorized, post(admin.Email, "nope").Code)
		}
		require.Equal(t, http.StatusTooManyRequests, post(admin.Email, "password123").Code)
		assert.Empty(t, users.seen)
	})

	t.Run("a failed write still signs in", func(t *testing.T) {
		users, post := setup(t)
		users.seenErr = errors.New("database is down")
		w := post(admin.Email, "password123")
		require.Equal(t, http.StatusSeeOther, w.Code)
		require.NotEmpty(t, w.Result().Cookies())
		assert.Equal(t, auth.SessionCookieName, w.Result().Cookies()[0].Name)
		assert.Equal(t, []int64{admin.ID}, users.seen, "the write was tried")
	})
}

func TestUsersPage_ShowsLastSeen(t *testing.T) {
	seen := time.Date(2026, 11, 19, 7, 5, 0, 0, time.UTC)
	users := seedUsers(2)
	users[0].LastSeenAt = &seen
	ui := newTestAdminUI(t)
	wireFakeUserStore(ui, newFakeUserStore(users...), newFakeAssignmentStore())
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	body := getAdminPage(t, mux, "/admin/users")

	assert.Contains(t, body, "<th>Last seen</th>")
	assert.Contains(t, body, `<td class="num nowrap" data-label="Last seen">2026-11-19 07:05 UTC</td>`)
	assert.Contains(t, body, `<td class="num nowrap" data-label="Last seen"><span class="muted">never</span></td>`)
}
