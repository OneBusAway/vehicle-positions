// Package httpx is the HTTP plumbing the server's handlers share: JSON
// replies, list paging, the caller's address, gzip and the request log.
package httpx

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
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

// RequireJSON answers 415 unless the request says its body is JSON, with or
// without a charset. It reports whether the request did, having answered when
// it didn't.
func RequireJSON(w http.ResponseWriter, r *http.Request) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, "application/json") {
		WriteJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "Content-Type must be application/json"})
		return false
	}
	return true
}

// DecodeJSONBody reads the request's body, at most maxBytes of it, into dst:
// one JSON object, with no field dst lacks and nothing after it but space. It
// reports whether it did, having answered when it didn't: 413 for a body over
// maxBytes, and 400 for anything else.
func DecodeJSONBody(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) bool {
	return decodeJSONBody(w, r, dst, maxBytes, http.StatusRequestEntityTooLarge)
}

// DecodeJSONBodyWithTooLargeStatus is like DecodeJSONBody, except a body over
// maxBytes is answered with tooLargeStatus instead of 413.
func DecodeJSONBodyWithTooLargeStatus(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64, tooLargeStatus int) bool {
	return decodeJSONBody(w, r, dst, maxBytes, tooLargeStatus)
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64, tooLargeStatus int) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	var firstValue bytes.Buffer
	decoder := json.NewDecoder(io.TeeReader(r.Body, &firstValue))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		writeDecodeError(w, err, tooLargeStatus)
		return false
	}
	firstJSON := bytes.Clone(bytes.TrimSpace(firstValue.Bytes()))
	if err := decoder.Decode(new(json.RawMessage)); err == nil {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: request body must contain a single JSON object and no trailing data"})
		return false
	} else if err != io.EOF {
		// A body whose object fits but whose trailing bytes pass the cap is
		// still too large, so it gets tooLargeStatus here too, not a trailing-data error.
		writeDecodeError(w, err, tooLargeStatus)
		return false
	}
	if bytes.Equal(firstJSON, []byte("null")) {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: request body must contain a single JSON object"})
		return false
	}
	return true
}

// writeDecodeError answers a failed decode: tooLargeStatus when the body passed
// its cap, and 400 for JSON the client fixes.
func writeDecodeError(w http.ResponseWriter, err error, tooLargeStatus int) {
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) {
		WriteJSON(w, tooLargeStatus, map[string]string{"error": "request body too large"})
		return
	}
	WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + SanitizeJSONError(err)})
}
