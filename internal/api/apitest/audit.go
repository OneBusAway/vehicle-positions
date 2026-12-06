package apitest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/stretchr/testify/require"
)

// FakeAuditLog is an AuditLogLister over fixed entries that records the
// filter it was asked for.
type FakeAuditLog struct {
	Entries []audit.AuditEntry
	Asked   []audit.AuditFilter
}

func (f *FakeAuditLog) ListAuditEntries(_ context.Context, filter audit.AuditFilter) ([]audit.AuditEntry, error) {
	f.Asked = append(f.Asked, filter)
	return f.Entries, nil
}

// FieldsJSON is fields as the audit log keeps them in a row's before or after.
func FieldsJSON(t *testing.T, fields any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(fields)
	require.NoError(t, err)
	return b
}
