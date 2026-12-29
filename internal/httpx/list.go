package httpx

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// DefaultListLimit and MaxListLimit bound the limit query param on the
	// list endpoints: vehicles, users, API keys, the audit log and both trip
	// lists, so every one bounds a page the same way.
	DefaultListLimit = 50
	MaxListLimit     = 200

	// MaxListOffset is the largest offset those endpoints accept: the paged
	// queries take an int32 offset, and a larger value would wrap negative
	// and be rejected by Postgres as a 500 instead of a 400.
	MaxListOffset = math.MaxInt32
)

// ParseListPageParams reads the limit/offset paging params shared by the
// admin list endpoints. It writes the 400 response itself and reports
// ok=false, so callers return without repeating the error handling.
func ParseListPageParams(w http.ResponseWriter, r *http.Request) (limit, offset int, ok bool) {
	q := r.URL.Query()

	limit, err := ParseOptionalInt(q.Get("limit"), DefaultListLimit)
	if err != nil || limit < 1 || limit > MaxListLimit {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("limit must be between 1 and %d", MaxListLimit)})
		return 0, 0, false
	}

	offset, err = ParseOptionalInt(q.Get("offset"), 0)
	if err != nil || offset < 0 || offset > MaxListOffset {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("offset must be between 0 and %d", MaxListOffset)})
		return 0, 0, false
	}

	return limit, offset, true
}

// ParseListSearchParams reads limit, offset, and the trimmed free-text search
// query q, writing a 400 JSON response and returning ok=false on any invalid
// paging or search parameter.
func ParseListSearchParams(w http.ResponseWriter, r *http.Request) (limit, offset int, q string, ok bool) {
	limit, offset, ok = ParseListPageParams(w, r)
	if !ok {
		return 0, 0, "", false
	}

	q = strings.TrimSpace(r.URL.Query().Get("q"))
	if err := ValidateListQuery(q); err != nil {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return 0, 0, "", false
	}
	return limit, offset, q, true
}

// TrimListPage slices a limit+1 lookahead query result to at most limit items,
// reporting whether more items exist and replacing nil slices with an empty
// slice so JSON encodes [].
func TrimListPage[T any](items []T, limit int) ([]T, bool) {
	hasMore := limit >= 0 && len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	if items == nil {
		items = make([]T, 0)
	}
	return items, hasMore
}

// MaxFieldLength is the longest a free-text field such as a label or a name
// may be, in characters.
const MaxFieldLength = 255

// ValidateListQuery checks the free-text search param shared by the admin
// list endpoints. An unbounded search string is a cheap way to make Postgres
// do expensive substring work on an admin endpoint, so q is capped at the
// same MaxFieldLength the write paths already enforce.
func ValidateListQuery(q string) error {
	if utf8.RuneCountInString(q) > MaxFieldLength {
		return fmt.Errorf("q must be at most %d characters", MaxFieldLength)
	}
	return nil
}

// ParseOptionalInt reads s as an int, and gives defaultVal when s is empty.
func ParseOptionalInt(s string, defaultVal int) (int, error) {
	if s == "" {
		return defaultVal, nil
	}
	return strconv.Atoi(s)
}
