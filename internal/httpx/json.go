// Package httpx is the HTTP plumbing the server's handlers share: JSON
// replies, list paging, the caller's address, gzip and the request log.
package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
)

// WriteJSON answers with v as JSON under status.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("failed to write JSON response", "error", err)
	}
}

// SanitizeJSONError strips internal Go struct names from JSON decoder error messages.
func SanitizeJSONError(err error) string {
	var unmarshalErr *json.UnmarshalTypeError
	if errors.As(err, &unmarshalErr) {
		return fmt.Sprintf("field %q has invalid type", unmarshalErr.Field)
	}
	return err.Error()
}
