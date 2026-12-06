package apitest

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/require"
)

// MockAssignmentCreator answers CreateAssignment with Assignment, or with Err
// when it is set.
type MockAssignmentCreator struct {
	Assignment *store.AssignmentResponse
	Err        error
}

func (m *MockAssignmentCreator) CreateAssignment(ctx context.Context, userID int64, vehicleID string) (*store.AssignmentResponse, error) {
	if m.Err != nil {
		return nil, m.Err
	}
	return m.Assignment, nil
}

// PostAssignment posts body, with contentType when it is not empty, to the
// assignment handler.
func PostAssignment(handler http.HandlerFunc, body []byte, contentType string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/api/v1/admin/assignments", bytes.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	handler(w, req)
	return w
}

// DecodeAssignmentError decodes the JSON error response body and returns the
// "error" field.
func DecodeAssignmentError(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	return resp["error"]
}
