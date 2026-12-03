package admin

import (
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOpenAPI_AuditEnumsMatchCode pins the audit log's kinds of object and
// actions in the spec to the Go they come from: audit.AuditObjectTypes, the kinds
// audit.ParseAuditFilter accepts for ?type=, and auditActions, which gives each
// action the log records its words on the Audit log page. A kind or an action
// added there fails here until the spec lists it too.
func TestOpenAPI_AuditEnumsMatchCode(t *testing.T) {
	t.Parallel()
	spec := apitest.LoadOpenAPISpec(t)
	mappings := spec.Mappings()

	kinds := make([]any, 0, len(audit.AuditObjectTypes))
	for _, k := range audit.AuditObjectTypes {
		kinds = append(kinds, k.Kind)
	}
	seen := make(map[string]struct{})
	actions := make([]any, 0)
	for _, byAction := range auditActions {
		for action := range byAction {
			if _, ok := seen[action]; !ok {
				seen[action] = struct{}{}
				actions = append(actions, action)
			}
		}
	}

	operation, ok := spec.Operation("/api/v1/admin/audit", "GET")
	require.True(t, ok, "GET /api/v1/admin/audit must be in the spec")
	var typeSchema map[string]any
	params, _ := operation["parameters"].([]any)
	for _, p := range params {
		if param, ok := p.(map[string]any); ok && param["name"] == "type" {
			typeSchema, _ = param["schema"].(map[string]any)
		}
	}
	require.NotNil(t, typeSchema, "GET /api/v1/admin/audit must document ?type=")

	entry := "#/components/schemas/AuditEntry/properties/"
	assert.ElementsMatch(t, kinds, typeSchema["enum"], "?type= must list the kinds audit.ParseAuditFilter accepts")
	assert.ElementsMatch(t, kinds, mappings[entry+"object_type"]["enum"], "object_type must list audit.AuditObjectTypes")
	assert.ElementsMatch(t, actions, mappings[entry+"action"]["enum"], "action must list the actions in auditActions")
}
