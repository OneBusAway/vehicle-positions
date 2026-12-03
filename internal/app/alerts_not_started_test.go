package app

import (
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOpenAPI_AlertNextTrip holds the next_trip schema to the struct it
// documents.
func TestOpenAPI_AlertNextTrip(t *testing.T) {
	spec := apitest.LoadOpenAPISpec(t)
	schema, ok := spec.Mappings()["#/components/schemas/AlertNextTrip"]
	require.True(t, ok, "schema AlertNextTrip must exist")
	properties, ok := schema["properties"].(map[string]any)
	require.True(t, ok)

	documented := make([]string, 0, len(properties))
	for name := range properties {
		documented = append(documented, name)
	}
	marshalled := make([]string, 0)
	for _, field := range structJSONFields(t)["AlertNextTrip"] {
		marshalled = append(marshalled, field.name)
	}
	assert.ElementsMatch(t, marshalled, documented)
	assert.ElementsMatch(t, []any{"gtfs_trip_id", "route_id", "block_id"}, schema["required"])
}
