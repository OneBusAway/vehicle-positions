package httpx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseListSearchParams(t *testing.T) {
	t.Run("defaults and trims q", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/?limit=25&offset=10&q=%20bus%207%20", nil)
		w := httptest.NewRecorder()

		limit, offset, q, ok := ParseListSearchParams(w, req)
		require.True(t, ok)
		assert.Equal(t, 25, limit)
		assert.Equal(t, 10, offset)
		assert.Equal(t, "bus 7", q)
	})

	t.Run("rejects overlong q", func(t *testing.T) {
		tooLong := strings.Repeat("a", MaxFieldLength+1)
		req := httptest.NewRequest(http.MethodGet, "/?q="+tooLong, nil)
		w := httptest.NewRecorder()

		_, _, _, ok := ParseListSearchParams(w, req)
		assert.False(t, ok)
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "at most 255 characters")
	})

	t.Run("rejects invalid limit before validating q", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/?limit=0&q="+strings.Repeat("a", MaxFieldLength+1), nil)
		w := httptest.NewRecorder()

		_, _, _, ok := ParseListSearchParams(w, req)
		assert.False(t, ok)
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "limit must be between")
	})
}

func TestTrimListPage(t *testing.T) {
	t.Run("nil becomes non-nil empty slice", func(t *testing.T) {
		got, hasMore := TrimListPage([]int(nil), 10)
		assert.False(t, hasMore)
		assert.NotNil(t, got)
		assert.Empty(t, got)
	})

	t.Run("exact limit sets hasMore false", func(t *testing.T) {
		got, hasMore := TrimListPage([]int{1, 2}, 2)
		assert.False(t, hasMore)
		assert.Equal(t, []int{1, 2}, got)
	})

	t.Run("lookahead row trims to limit and sets hasMore true", func(t *testing.T) {
		got, hasMore := TrimListPage([]int{1, 2, 3}, 2)
		assert.True(t, hasMore)
		assert.Equal(t, []int{1, 2}, got)
	})
}
