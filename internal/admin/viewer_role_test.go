package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// TestRequireAdminPage_Viewer: a viewer's session opens a page, and a form
// post from it is refused with a 403 before the handler runs. A driver's
// session is still sent to sign in.
func TestRequireAdminPage_Viewer(t *testing.T) {
	for _, tc := range []struct {
		role, method string
		want         int
	}{
		{model.RoleViewer, http.MethodGet, http.StatusOK},
		{model.RoleViewer, http.MethodHead, http.StatusOK},
		{model.RoleViewer, http.MethodPost, http.StatusForbidden},
		{model.RoleAdmin, http.MethodPost, http.StatusOK},
		{model.RoleDriver, http.MethodGet, http.StatusSeeOther},
	} {
		t.Run(tc.role+" "+tc.method, func(t *testing.T) {
			reached := false
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reached = true
				claims, _ := r.Context().Value(auth.ClaimsKey).(jwt.MapClaims)
				assert.Equal(t, tc.role, claims["role"])
				w.WriteHeader(http.StatusOK)
			})
			req := httptest.NewRequest(tc.method, "/admin/vehicles", nil)
			req.AddCookie(admintest.CookieFor(t, tc.role))
			w := httptest.NewRecorder()
			requireAdminPage(authtest.TestSecret, authtest.NewFakeRevocations(), false)(next).ServeHTTP(w, req)
			assert.Equal(t, tc.want, w.Code)
			assert.Equal(t, tc.want == http.StatusOK, reached)
		})
	}
}

func TestAdminLogin_Viewer(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("password123"), store.BcryptCost)
	require.NoError(t, err)
	viewer := &model.User{ID: 4, Email: "look@test.com", PasswordHash: string(hash), Role: model.RoleViewer, Active: true}
	driver := &model.User{ID: 2, Email: "drv@test.com", PasswordHash: string(hash), Role: model.RoleDriver, Active: true}
	ui := newTestAdminUI(t)
	ui.users = &fakeUserFetcher{users: map[string]*model.User{viewer.Email: viewer, driver.Email: driver}}
	ui.stats = &fakeAdminStats{vehicles: 3, drivers: 2}
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	post := func(email string) *httptest.ResponseRecorder {
		form := url.Values{"email": {email}, "password": {"password123"}}
		req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}

	w := post(viewer.Email)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	assert.Equal(t, "/admin/map", w.Header().Get("Location"))
	cookies := w.Result().Cookies()
	require.Len(t, cookies, 1)
	claims, err := auth.ParseSessionToken(cookies[0].Value, authtest.TestSecret)
	require.NoError(t, err)
	assert.Equal(t, model.RoleViewer, claims["role"], "the session carries the viewer role, not an admin's")

	// The session it was given opens the admin, and the sign-in page sends
	// it on rather than asking again.
	req := httptest.NewRequest(http.MethodGet, "/admin/login", nil)
	req.AddCookie(cookies[0])
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/admin/map", w.Header().Get("Location"))

	w = post(driver.Email)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, w.Body.String(), "Admin access required")
	assert.Empty(t, w.Result().Cookies(), "a driver gets no session")
}

// TestViewer_WelcomeHasNoAddButton: a server with no vehicle or no driver
// opens on the welcome. A viewer sees how far along its steps are, but not
// the button for the next one, a change it can't make; an admin sees both.
// TestViewer_PagesHaveNoWriteControls misses the button, as its fixture has
// vehicles and drivers and the steps link to list pages.
func TestViewer_WelcomeHasNoAddButton(t *testing.T) {
	for _, tc := range []struct {
		vehicles, drivers int
		step, current     string
		action            string
	}{
		{0, 0, "Step 1 of 4", "/admin/vehicles", "Add vehicles"},
		{1, 0, "Step 2 of 4", "/admin/users", "Add drivers"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			_, mux := newOverviewMux(t, tc.vehicles, tc.drivers)
			current := `<a class="step current" href="` + tc.current + `">`

			admin := admintest.ServeAs(t, mux, model.RoleAdmin, http.MethodGet, "/admin/dashboard")
			require.Equal(t, http.StatusOK, admin.Code)
			assert.Contains(t, admin.Body.String(), current)
			assert.Contains(t, admin.Body.String(), `<span class="btn btn-primary">`+tc.action+`</span>`)
			assert.Contains(t, admin.Body.String(), "Four steps. A driver's phone does the rest")

			viewer := admintest.ServeAs(t, mux, model.RoleViewer, http.MethodGet, "/admin/dashboard")
			require.Equal(t, http.StatusOK, viewer.Code)
			body := viewer.Body.String()
			require.Contains(t, body, "Viewer: can look at every page, can't change anything")
			require.Contains(t, body, "Get your first vehicle on the map")
			assert.NotContains(t, body, ">"+tc.action+"<", "a viewer is not offered the change")
			assert.Contains(t, body, `aria-label="`+tc.step+`"`)
			assert.Contains(t, body, current, "the step to take next is still marked")
			assert.Contains(t, body, "An admin takes these four steps. A driver's phone does the rest")
			assert.NotContains(t, body, "Four steps.")
		})
	}
}

// TestUsersPage_Viewers: the Drivers and users page counts viewers, can show
// only them, and names the role on a viewer's row.
func TestUsersPage_Viewers(t *testing.T) {
	ui := newTestAdminUI(t)
	ui.userPager = &admintest.ViewerPagesStore{}
	ui.stats = &fakeAdminStats{drivers: 11, admins: 1, viewers: 2}
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	body := getAdminPage(t, mux, "/admin/users")
	assert.Contains(t, body, "11 drivers, 1 admin and 2 viewers")
	assert.Contains(t, body, `<a href="/admin/users?page=1&amp;role=viewer">Viewers</a>`)
	assert.Contains(t, body, `<span class="muted">Viewer</span>`)

	pager := &apitest.MockUserPager{}
	ui.userPager = pager
	getAdminPage(t, mux, "/admin/users?role=viewer")
	assert.Equal(t, model.RoleViewer, pager.GotFilter.Role)
}

// viewerAssignments is the page tests' assignment store answering every
// assignment as the real one answers one for a viewer.
type viewerAssignments struct{ *fakeAssignmentStore }

func (viewerAssignments) CreateAssignment(context.Context, int64, string) (*store.AssignmentResponse, error) {
	return nil, store.ErrAssignToViewer
}

// viewerOnTripUsers is the page tests' user store answering a change as the
// real one answers a change to viewer while the account has a trip running.
type viewerOnTripUsers struct{ *fakeUserStore }

func (viewerOnTripUsers) UpdateUser(context.Context, int64, string, string, string) (*store.UserResponse, error) {
	return nil, store.ErrViewerWithTrip
}

// TestAssigningToAViewer_Refused: the API and the Assign form both refuse a
// viewer as the account a vehicle goes to, with a 409 saying why, as they
// refuse an inactive vehicle.
func TestAssigningToAViewer_Refused(t *testing.T) {
	body, err := json.Marshal(api.AssignmentRequest{UserID: 2, VehicleID: "bus-1"})
	require.NoError(t, err)
	w := apitest.PostAssignment(api.HandleCreateAssignment(&apitest.MockAssignmentCreator{Err: store.ErrAssignToViewer}), body, "application/json")
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, "a viewer can't drive, so no vehicles can be assigned to one", apitest.DecodeAssignmentError(t, w))

	ui := newTestAdminUI(t)
	users := newFakeUserStore(store.UserResponse{ID: 2, Name: "Vic Viewer", Email: "vic@test.com", Role: model.RoleViewer, Active: true})
	assignments := newFakeAssignmentStore()
	wireFakeUserStore(ui, users, assignments)
	ui.assignments = viewerAssignments{assignments}
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	req := httptest.NewRequest(http.MethodPost, "/admin/users/2/vehicles", strings.NewReader("vehicle_id=bus-1"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, "a viewer can't drive, so no vehicles can be assigned to one\n", w.Body.String())
	assert.Empty(t, assignments.byUser[2])
}

// TestChangeToViewerWithATrip_Refused: the API and the account form both
// refuse to make an account a viewer while it has a trip running, with a 409
// saying to end the trip.
func TestChangeToViewerWithATrip_Refused(t *testing.T) {
	updater := &apitest.MockUserUpdater{Err: store.ErrViewerWithTrip, GetUserResp: &store.UserResponse{ID: 1, Role: model.RoleDriver, Active: true}}
	put := httptest.NewRequest("PUT", "/api/v1/admin/users/1", bytes.NewReader([]byte(`{"name":"Ana","email":"ana@example.com","role":"viewer"}`)))
	put.Header.Set("Content-Type", "application/json")
	put.SetPathValue("id", "1")
	w := httptest.NewRecorder()
	api.HandleUpdateUser(updater)(w, put)
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, "end this account's running trip before making it a viewer", apitest.DecodeErrorResponse(t, w))

	ui := newTestAdminUI(t)
	users := newFakeUserStore(store.UserResponse{ID: 1, Name: "Ana Driver", Email: "ana@test.com", Role: model.RoleDriver, Active: true})
	wireFakeUserStore(ui, users, newFakeAssignmentStore())
	ui.userManager = viewerOnTripUsers{users}
	wireFakeVehicleStore(ui, newFakeVehicleStore())
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	form := url.Values{"name": {"Ana Driver"}, "email": {"ana@test.com"}, "role": {model.RoleViewer}}
	req := httptest.NewRequest(http.MethodPost, "/admin/users/1", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Contains(t, w.Body.String(), "end this account&#39;s running trip before making it a viewer")
	assert.Contains(t, w.Body.String(), `id="role-err"`, "the error is on the role field")
	assert.Equal(t, model.RoleDriver, users.users[1].Role)
}
