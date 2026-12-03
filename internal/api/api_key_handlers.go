package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// CreateAPIKeyRequest is the body of POST /api/v1/admin/api-keys, which the
// admin's API keys page reuses.
type CreateAPIKeyRequest struct {
	Name string `json:"name"`
}

// Validate checks the key's name.
func (r *CreateAPIKeyRequest) Validate() error {
	if r.Name == "" {
		return errors.New("name is required")
	}
	if err := model.ValidateStorable("name", r.Name); err != nil {
		return err
	}
	if utf8.RuneCountInString(r.Name) > httpx.MaxFieldLength {
		return fmt.Errorf("name must be at most %d characters", httpx.MaxFieldLength)
	}
	return nil
}

// createAPIKeyResponse is the only response carrying the raw key. It is shown
// once here and cannot be recovered later, since only its hash is stored.
type createAPIKeyResponse struct {
	model.APIKey
	Key string `json:"key"`
}

// IssueAPIKey makes a new key called name and stores its hash. The JSON API
// and the admin page both make keys through it, so a key is generated, hashed
// and logged the same way whichever one an admin uses. The raw key is returned
// for the caller to show once: it is not stored, and it is not logged here.
func IssueAPIKey(ctx context.Context, st store.APIKeyManager, name string) (*model.APIKey, string, error) {
	rawKey, err := store.GenerateAPIKey()
	if err != nil {
		return nil, "", err
	}

	key, err := st.CreateAPIKey(ctx, name, store.HashAPIKey(rawKey))
	if err != nil {
		return nil, "", err
	}

	slog.Info("api key created", "api_key_id", key.ID, "name", key.Name)
	return key, rawKey, nil
}

// apiKeyListResponse is one page of GET /api/v1/admin/api-keys.
type apiKeyListResponse struct {
	Count   int            `json:"count"`
	HasMore bool           `json:"has_more"`
	APIKeys []model.APIKey `json:"api_keys"`
}

// HandleListAPIKeys returns one page of keys, newest first, bounded by the
// limit/offset query params. It fetches limit+1 rows from the store to detect
// has_more without a separate count query, as HandleListUsers does.
func HandleListAPIKeys(store store.APIKeyManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		limit, offset, ok := httpx.ParseListPageParams(w, r)
		if !ok {
			return
		}

		keys, err := store.ListAPIKeysPage(r.Context(), limit+1, offset)
		if err != nil {
			slog.Error("failed to list api keys", "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		hasMore := len(keys) > limit
		if hasMore {
			keys = keys[:limit]
		}
		httpx.WriteJSON(w, http.StatusOK, apiKeyListResponse{
			Count:   len(keys),
			HasMore: hasMore,
			APIKeys: keys,
		})
	}
}

// HandleCreateAPIKey serves POST /api/v1/admin/api-keys.
func HandleCreateAPIKey(store store.APIKeyManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		contentType := r.Header.Get("Content-Type")
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || !strings.EqualFold(mediaType, "application/json") {
			httpx.WriteJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "Content-Type must be application/json"})
			return
		}

		// 4 KB holds the longest name with every character escaped, up to 12
		// bytes each.
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)

		var req CreateAPIKeyRequest
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(err, &maxBytesErr) {
				httpx.WriteJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large"})
				return
			}
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + httpx.SanitizeJSONError(err)})
			return
		}
		if err := decoder.Decode(new(json.RawMessage)); err == nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: request body must contain a single JSON object and no trailing data"})
			return
		} else if err != io.EOF {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + httpx.SanitizeJSONError(err)})
			return
		}

		if err := req.Validate(); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		key, rawKey, err := IssueAPIKey(r.Context(), store, req.Name)
		if err != nil {
			slog.Error("failed to create api key", "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		httpx.WriteJSON(w, http.StatusCreated, createAPIKeyResponse{APIKey: *key, Key: rawKey})
	}
}

// HandleDeactivateAPIKey serves DELETE /api/v1/admin/api-keys/{id}.
func HandleDeactivateAPIKey(st store.APIKeyManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid api key id"})
			return
		}

		if err := st.DeactivateAPIKey(r.Context(), id); err != nil {
			if errors.Is(err, store.ErrAPIKeyNotFound) {
				httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "api key not found"})
				return
			}
			slog.Error("failed to deactivate api key", "api_key_id", id, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		slog.Info("api key revoked", "api_key_id", id)
		w.WriteHeader(http.StatusNoContent)
	}
}
