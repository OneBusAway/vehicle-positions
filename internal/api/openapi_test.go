package api

import (
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOpenAPI_ConstraintsMatchCode pins the spec's validation keywords to the
// Go constants they mirror, so changing a limit in Go forces a spec update.
//
// Only constraints backed by a named constant are listed. The rest — the
// latitude and longitude bounds, the 100-character trip and route ids, the
// 8-character password minimum — are bare literals in the handlers, so
// checking them here would compare a literal against a literal and prove
// nothing. They stay a manual read.
func TestOpenAPI_ConstraintsMatchCode(t *testing.T) {
	t.Parallel()
	spec := apitest.LoadOpenAPISpec(t)
	mappings := spec.Mappings()

	const (
		upsertVehicle = "#/components/schemas/UpsertVehicleRequest/properties"
		historyLimit  = "#/components/schemas/HistoryLimit"
		tripListLimit = "#/components/schemas/TripListLimit"
		listLimit     = "#/components/schemas/ListLimit"
		listOffset    = "#/components/schemas/ListOffset"
		riderLimit    = "#/components/schemas/RiderRideListLimit"
		riderBatch    = "#/components/schemas/PositionsRequest/properties/positions"
		riderRegister = "#/components/schemas/RiderRegisterResponse/properties"
		password      = "#/components/schemas/Password"
		expiresIn     = "#/components/schemas/LoginResponse/properties/expires_in"
	)

	constraints := []struct {
		location string
		keyword  string
		want     any
		constant string
	}{
		{apitest.VehicleIDSchemaRef, "pattern", model.VehicleIDPattern.String(), "model.VehicleIDPattern"},
		{apitest.VehicleIDSchemaRef, "maxLength", model.MaxVehicleIDLength, "model.MaxVehicleIDLength"},
		{upsertVehicle + "/label", "maxLength", httpx.MaxFieldLength, "httpx.MaxFieldLength"},
		{upsertVehicle + "/agency_tag", "maxLength", httpx.MaxFieldLength, "httpx.MaxFieldLength"},
		{"#/components/schemas/CreateUserRequest/properties/name", "maxLength", httpx.MaxFieldLength, "httpx.MaxFieldLength"},
		{"#/components/schemas/CreateUserRequest/properties/email", "maxLength", httpx.MaxFieldLength, "httpx.MaxFieldLength"},
		{"#/components/schemas/UpdateUserRequest/properties/name", "maxLength", httpx.MaxFieldLength, "httpx.MaxFieldLength"},
		{"#/components/schemas/UpdateUserRequest/properties/email", "maxLength", httpx.MaxFieldLength, "httpx.MaxFieldLength"},
		{"#/components/schemas/CreateAPIKeyRequest/properties/name", "maxLength", httpx.MaxFieldLength, "httpx.MaxFieldLength"},
		{"#/components/schemas/StartTripRequest/properties/route_id", "maxLength", model.MaxTripFieldLength, "model.MaxTripFieldLength"},
		{"#/components/schemas/StartTripRequest/properties/gtfs_trip_id", "maxLength", model.MaxTripFieldLength, "model.MaxTripFieldLength"},
		{historyLimit, "maximum", MaxHistoryLimit, "MaxHistoryLimit"},
		{historyLimit, "default", defaultHistoryLimit, "defaultHistoryLimit"},
		{tripListLimit, "maximum", httpx.MaxListLimit, "httpx.MaxListLimit"},
		{tripListLimit, "default", httpx.DefaultListLimit, "httpx.DefaultListLimit"},
		{listLimit, "maximum", httpx.MaxListLimit, "httpx.MaxListLimit"},
		{listLimit, "default", httpx.DefaultListLimit, "httpx.DefaultListLimit"},
		{listOffset, "maximum", httpx.MaxListOffset, "httpx.MaxListOffset"},
		{riderLimit, "maximum", maxRiderRideListLimit, "maxRiderRideListLimit"},
		{riderLimit, "default", defaultRiderRideListLimit, "defaultRiderRideListLimit"},
		{riderBatch, "maxItems", riderMaxBatchSize, "riderMaxBatchSize"},
		{password, "minLength", auth.MinPasswordLength, "minPasswordLength"},
		{expiresIn, "example", int(auth.DefaultAccessTokenTTL.Seconds()), "defaultAccessTokenTTL"},
	}

	for _, constraint := range constraints {
		t.Run(constraint.location+"/"+constraint.keyword, func(t *testing.T) {
			node, ok := mappings[constraint.location]
			require.Truef(t, ok, "%s must exist in the spec", constraint.location)
			assert.Equalf(t, constraint.want, node[constraint.keyword],
				"%s %s must match %s in Go", constraint.location, constraint.keyword, constraint.constant)
		})
	}
}
