package audit

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestParseAuditFilter_Wording checks the API keeps naming the query
// parameters in its messages while the Audit log page names the fields as its
// form labels them.
func TestParseAuditFilter_Wording(t *testing.T) {
	tests := []struct {
		name        string
		query       string
		field       string
		apiProblem  string
		pageProblem string
	}{
		{
			"unknown type", "type=driver", "type",
			"type must be vehicle, user, trip, api_key, session, notice or alert_webhook",
			"Type must be vehicle, user, trip, api_key, session, notice or alert_webhook",
		},
		{"id without type", "id=v-12", "id", "id needs a type", "ID needs a type"},
		{"actor not a user id", "actor=ops", "actor", "actor must be a user id", "Actor must be a user id"},
		{"actor zero", "actor=0", "actor", "actor must be a user id", "Actor must be a user id"},
		{"bad from", "from=bad", "from",
			"from must be a date in YYYY-MM-DD form", "From must be a date in YYYY-MM-DD form"},
		{"bad through", "through=bad", "through",
			"through must be a date in YYYY-MM-DD form", "Through must be a date in YYYY-MM-DD form"},
		{"from after through", "from=2026-12-30&through=2026-12-01", "through",
			"from must be on or before through", "Through must be on or after From"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q, err := url.ParseQuery(tt.query)
			require.NoError(t, err)

			_, field, problem := ParseAuditFilter(q)
			assert.Equal(t, tt.field, field)
			assert.Equal(t, tt.apiProblem, problem)

			_, pageField, pageProblem := ParseAuditPageFilter(q)
			assert.Equal(t, tt.field, pageField)
			assert.Equal(t, tt.pageProblem, pageProblem)
		})
	}
}
