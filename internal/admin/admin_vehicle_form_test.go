package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestVehicleText_HeldToItsLengthEverywhere: the vehicle form, the API and the
// CSV import take a label and an agency tag of the same length, counted in
// characters, so what one refuses another does not save.
func TestVehicleText_HeldToItsLengthEverywhere(t *testing.T) {
	texts := []struct {
		name             string
		label, agencyTag string
		problem          string
	}{
		{name: "as long as they may be", label: strings.Repeat("l", httpx.MaxFieldLength), agencyTag: strings.Repeat("t", httpx.MaxFieldLength)},
		{name: "a label as long as it may be in Devanagari", label: strings.Repeat("ब", httpx.MaxFieldLength)},
		{name: "an agency tag as long as it may be in Devanagari", agencyTag: strings.Repeat("ब", httpx.MaxFieldLength)},
		{name: "a label too long", label: strings.Repeat("l", httpx.MaxFieldLength+1), problem: "label must be at most 255 characters"},
		{name: "an agency tag too long", agencyTag: strings.Repeat("t", httpx.MaxFieldLength+1), problem: "agency_tag must be at most 255 characters"},
		{name: "a label too long in Devanagari", label: strings.Repeat("ब", httpx.MaxFieldLength+1), problem: "label must be at most 255 characters"},
	}
	for _, tt := range texts {
		form := url.Values{"id": {"bus-1"}, "label": {tt.label}, "agency_tag": {tt.agencyTag}}
		post := func(t *testing.T, path string, store *fakeVehicleStore) *httptest.ResponseRecorder {
			ui := newTestAdminUI(t)
			wireFakeVehicleStore(ui, store)
			mux := http.NewServeMux()
			RegisterAdminUI(mux, ui)
			return postAdminForm(t, mux, path, form.Encode())
		}
		// refused is the form shown again with what was typed and why.
		refused := func(t *testing.T, w *httptest.ResponseRecorder) {
			require.Equal(t, http.StatusUnprocessableEntity, w.Code)
			assert.Contains(t, w.Body.String(), "The vehicle was not saved.</b> "+tt.problem)
			if tt.label != "" {
				assert.Contains(t, w.Body.String(), `value="`+tt.label+`"`)
			}
			if tt.agencyTag != "" {
				assert.Contains(t, w.Body.String(), `value="`+tt.agencyTag+`"`)
			}
		}

		t.Run("new vehicle form, "+tt.name, func(t *testing.T) {
			store := newFakeVehicleStore()
			w := post(t, "/admin/vehicles", store)
			if tt.problem != "" {
				refused(t, w)
				assert.Contains(t, w.Body.String(), `value="bus-1"`)
				assert.Empty(t, store.vehicles)
				return
			}
			require.Equal(t, http.StatusSeeOther, w.Code)
			assert.Equal(t, tt.label, store.vehicles["bus-1"].Label)
			assert.Equal(t, tt.agencyTag, store.vehicles["bus-1"].AgencyTag)
		})
		t.Run("edit form, "+tt.name, func(t *testing.T) {
			store := newFakeVehicleStore(store.VehicleResponse{ID: "bus-1", Label: "Old label", AgencyTag: "old-tag", Active: true})
			w := post(t, "/admin/vehicles/bus-1", store)
			if tt.problem != "" {
				refused(t, w)
				assert.Contains(t, w.Body.String(), `action="/admin/vehicles/bus-1"`, "still the edit form")
				assert.Equal(t, "Old label", store.vehicles["bus-1"].Label)
				assert.Equal(t, "old-tag", store.vehicles["bus-1"].AgencyTag)
				return
			}
			require.Equal(t, http.StatusSeeOther, w.Code)
			assert.Equal(t, tt.label, store.vehicles["bus-1"].Label)
			assert.Equal(t, tt.agencyTag, store.vehicles["bus-1"].AgencyTag)
		})
		t.Run("API and import, "+tt.name, func(t *testing.T) {
			req := api.UpsertVehicleRequest{ID: "bus-1", Label: tt.label, AgencyTag: tt.agencyTag}
			_, views := vehicleRows([]importRecord{{Line: 2, Cells: map[string]string{"id": "bus-1", "label": tt.label, "agency_tag": tt.agencyTag}}})
			require.Len(t, views, 1)
			if tt.problem != "" {
				assert.EqualError(t, req.Validate(), tt.problem)
				assert.Equal(t, tt.problem, views[0].Reason)
				return
			}
			assert.NoError(t, req.Validate())
			assert.Empty(t, views[0].Reason)
		})
	}
}

// TestVehicleText_TrimmedEverywhere: the vehicle form and the API save a label
// and an agency tag without the spaces around them, as the CSV import does, so
// the agency tag filter finds the vehicle and a blank label leaves its id shown.
func TestVehicleText_TrimmedEverywhere(t *testing.T) {
	texts := []struct {
		name                     string
		label, agencyTag         string
		wantLabel, wantAgencyTag string
	}{
		{name: "surrounding spaces", label: "  Bus 1 ", agencyTag: "north\t", wantLabel: "Bus 1", wantAgencyTag: "north"},
		{name: "only spaces", label: "   ", agencyTag: " "},
		{name: "as long as they may be once trimmed", label: " " + strings.Repeat("l", httpx.MaxFieldLength) + " ", wantLabel: strings.Repeat("l", httpx.MaxFieldLength)},
	}
	for _, tt := range texts {
		form := url.Values{"id": {"bus-1"}, "label": {tt.label}, "agency_tag": {tt.agencyTag}}
		post := func(t *testing.T, path string, store *fakeVehicleStore) {
			ui := newTestAdminUI(t)
			wireFakeVehicleStore(ui, store)
			mux := http.NewServeMux()
			RegisterAdminUI(mux, ui)
			require.Equal(t, http.StatusSeeOther, postAdminForm(t, mux, path, form.Encode()).Code)
		}
		saved := func(t *testing.T, store *fakeVehicleStore) {
			require.Contains(t, store.vehicles, "bus-1")
			assert.Equal(t, tt.wantLabel, store.vehicles["bus-1"].Label)
			assert.Equal(t, tt.wantAgencyTag, store.vehicles["bus-1"].AgencyTag)
		}

		t.Run("new vehicle form, "+tt.name, func(t *testing.T) {
			store := newFakeVehicleStore()
			post(t, "/admin/vehicles", store)
			saved(t, store)
		})
		t.Run("edit form, "+tt.name, func(t *testing.T) {
			store := newFakeVehicleStore(store.VehicleResponse{ID: "bus-1", Label: "Old label", AgencyTag: "old-tag", Active: true})
			post(t, "/admin/vehicles/bus-1", store)
			saved(t, store)
		})
		t.Run("API, "+tt.name, func(t *testing.T) {
			store := newFakeVehicleStore()
			body, err := json.Marshal(api.UpsertVehicleRequest{ID: "bus-1", Label: tt.label, AgencyTag: tt.agencyTag})
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/vehicles", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			api.HandleUpsertVehicle(store)(w, req)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			saved(t, store)
		})
	}
}

// TestVehicleID_OnlyDotsIsRefusedEverywhere: the API, the new vehicle form and
// the CSV import refuse an id a path can't hold, and take the ids nearest it.
func TestVehicleID_OnlyDotsIsRefusedEverywhere(t *testing.T) {
	const problem = "vehicle id must not be only dots"
	tests := []struct {
		id      string
		refused bool
	}{
		{".", true},
		{"..", true},
		{"...", false},
		{".bus", false},
		{"bus.", false},
	}
	for _, tt := range tests {
		t.Run(tt.id, func(t *testing.T) {
			ui := newTestAdminUI(t)
			store := newFakeVehicleStore()
			wireFakeVehicleStore(ui, store)
			mux := http.NewServeMux()
			RegisterAdminUI(mux, ui)
			form := postAdminForm(t, mux, "/admin/vehicles", url.Values{"id": {tt.id}}.Encode())
			_, views := vehicleRows([]importRecord{{Line: 2, Cells: map[string]string{"id": tt.id}}})
			require.Len(t, views, 1)
			err := (&api.UpsertVehicleRequest{ID: tt.id}).Validate()

			if tt.refused {
				assert.EqualError(t, err, problem)
				assert.Equal(t, http.StatusUnprocessableEntity, form.Code)
				assert.Contains(t, form.Body.String(), problem)
				assert.Empty(t, store.vehicles)
				assert.Equal(t, problem, views[0].Reason)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, http.StatusSeeOther, form.Code)
			assert.Contains(t, store.vehicles, tt.id)
			assert.Empty(t, views[0].Reason)
		})
	}
}
