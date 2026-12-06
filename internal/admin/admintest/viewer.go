package admintest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// ViewerPagesStore holds one of everything a page draws a control for: an
// active and a deactivated vehicle, a driver with a vehicle and another to
// assign, a deactivated viewer, a running trip, an API key and an audit row.
type ViewerPagesStore struct{ NoopStore }

var viewerPagesVehicles = []store.VehicleResponse{
	{ID: "bus-1", Label: "Bus 1", Active: true},
	{ID: "bus-2", Label: "Bus 2", Active: false},
	{ID: "bus-3", Label: "Bus 3", Active: true},
}

func (s *ViewerPagesStore) ListVehicles(_ context.Context) ([]store.VehicleResponse, error) {
	return viewerPagesVehicles, nil
}

func (s *ViewerPagesStore) ListVehiclesPage(_ context.Context, _ store.VehicleFilter) ([]store.VehicleResponse, error) {
	return viewerPagesVehicles, nil
}

func (s *ViewerPagesStore) GetVehicle(_ context.Context, id string) (*store.VehicleResponse, error) {
	return &store.VehicleResponse{ID: id, Label: "Bus 1", Active: true}, nil
}

func (s *ViewerPagesStore) VehicleExists(_ context.Context, _ string) (bool, error) {
	return true, nil
}

func (s *ViewerPagesStore) ListUsersPage(_ context.Context, _ store.UserFilter) ([]store.UserResponse, error) {
	return []store.UserResponse{
		{ID: 1, Name: "Ana Driver", Email: "ana@example.org", Role: model.RoleDriver, Active: true},
		{ID: 2, Name: "Vic Viewer", Email: "vic@example.org", Role: model.RoleViewer, Active: false},
	}, nil
}

// GetUser: account 2 is a viewer with no vehicles, account 4 a viewer still
// holding one, and any other id the driver Ana.
func (s *ViewerPagesStore) GetUser(_ context.Context, id int64) (*store.UserResponse, error) {
	switch id {
	case 2:
		return &store.UserResponse{ID: id, Name: "Vic Viewer", Email: "vic@example.org", Role: model.RoleViewer, Active: true}, nil
	case 4:
		return &store.UserResponse{ID: id, Name: "Val Viewer", Email: "val@example.org", Role: model.RoleViewer, Active: true}, nil
	}
	return &store.UserResponse{ID: id, Name: "Ana Driver", Email: "ana@example.org", Role: model.RoleDriver, Active: true}, nil
}

func (s *ViewerPagesStore) ListAssignmentsByUser(_ context.Context, id int64) ([]store.AssignmentResponse, error) {
	if id == 2 {
		return make([]store.AssignmentResponse, 0), nil
	}
	return []store.AssignmentResponse{{UserID: id, VehicleID: "bus-1"}}, nil
}

var viewerPagesTrip = model.TripSummary{ID: 1, VehicleID: "bus-1", VehicleLabel: "Bus 1", UserID: 1, DriverName: "Ana Driver", RouteID: "R1", Status: "active"}

func (s *ViewerPagesStore) ListTrips(_ context.Context, _ model.TripFilter) ([]model.TripSummary, error) {
	viewerPagesTrip.StartTime = time.Now().Add(-10 * time.Minute)
	return []model.TripSummary{viewerPagesTrip}, nil
}

func (s *ViewerPagesStore) GetTripSummary(_ context.Context, _ int64) (*model.TripSummary, error) {
	trip := viewerPagesTrip
	trip.StartTime = time.Now().Add(-10 * time.Minute)
	return &trip, nil
}

func (s *ViewerPagesStore) ListAPIKeysPage(_ context.Context, _, _ int) ([]model.APIKey, error) {
	return []model.APIKey{{ID: 1, Name: "OneBusAway", Active: true, CreatedAt: time.Now()}}, nil
}

// ViewerPagesIP is the address in the audit row, which a viewer's page must
// not show.
const ViewerPagesIP = "203.0.113.24"

func (s *ViewerPagesStore) ListAuditEntries(_ context.Context, _ audit.AuditFilter) ([]audit.AuditEntry, error) {
	actor := int64(5)
	return []audit.AuditEntry{{
		ID: 1, At: time.Now(), ActorID: &actor, ActorEmail: "ops@example.org", ActorIP: ViewerPagesIP,
		ObjectType: audit.AuditVehicle, ObjectID: "bus-1", Action: audit.AuditUpdate,
		Before: json.RawMessage(`{"label":"Bus One","agency_tag":"","active":true}`),
		After:  json.RawMessage(`{"label":"Bus 1","agency_tag":"","active":true}`),
	}}, nil
}

// ServeAs sends method path through h as role: the JSON API with a bearer
// token, a page with a session cookie.
func ServeAs(t *testing.T, h http.Handler, role, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if strings.HasPrefix(path, "/admin") {
		req.AddCookie(CookieFor(t, role))
	} else {
		req.Header.Set("Authorization", "Bearer "+authtest.TokenFor(t, role))
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}
