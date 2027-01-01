package admin

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// apiKeyRow is a single row in the API keys table. There is no key column:
// only a key's hash is stored, so the page can never show one again.
type apiKeyRow struct {
	ID       int64
	Name     string
	Created  string
	LastUsed string
	Active   bool
	// New marks the key this response has just made, which the page tints.
	New bool
}

// apiKeyForm is the state of the create form on the API keys page: the
// submitted name and error to re-render after a refused submission, or the
// new key after an accepted one. NewKey is set only on the response to the
// POST that made the key.
type apiKeyForm struct {
	Name       string
	Error      string
	NewKey     string
	NewKeyName string
}

func apiKeysPageURL(page int) string {
	return "/admin/api-keys?page=" + strconv.Itoa(page)
}

// apiKeysList is what one page of the API keys page is drawn from: the keys
// for that page, plus the first key of the next page if there is one, which
// is how renderAPIKeys knows to link to it, and how many keys are active.
type apiKeysList struct {
	keys   []model.APIKey
	active int
}

func (ui *AdminUI) listAPIKeysPage(r *http.Request, page int) (apiKeysList, error) {
	keys, err := ui.apiKeys.ListAPIKeysPage(r.Context(), adminPageSize+1, adminPageOffset(page))
	if err != nil {
		return apiKeysList{}, err
	}
	active, err := ui.apiKeys.CountActiveAPIKeys(r.Context())
	if err != nil {
		return apiKeysList{}, err
	}
	return apiKeysList{keys: keys, active: active}, nil
}

// apiKeysHeadline is the API keys page's headline.
func apiKeysHeadline(active int) string {
	switch active {
	case 0:
		return "No keys are active"
	case 1:
		return "1 key is active"
	default:
		return strconv.Itoa(active) + " keys are active"
	}
}

// renderAPIKeys renders one page of keys with the create form above it. list
// is what listAPIKeysPage read for that page.
func (ui *AdminUI) renderAPIKeys(w http.ResponseWriter, r *http.Request, status int, list apiKeysList, page int, form apiKeyForm) {
	keys := list.keys
	hasMore := len(keys) > adminPageSize
	if hasMore {
		keys = keys[:adminPageSize]
	}

	rows := make([]apiKeyRow, 0, len(keys))
	for i, k := range keys {
		row := apiKeyRow{
			ID:       k.ID,
			Name:     k.Name,
			Created:  formatTripTimestamp(k.CreatedAt),
			LastUsed: "never",
			Active:   k.Active,
			New:      form.NewKey != "" && i == 0,
		}
		if k.LastUsedAt != nil {
			row.LastUsed = formatTripTimestamp(*k.LastUsedAt)
		}
		rows = append(rows, row)
	}

	ui.renderAdmin(w, r, status, "api_keys.html", map[string]interface{}{
		"Title":      "API keys",
		"Page":       "api-keys",
		"Headline":   apiKeysHeadline(list.active),
		"Keys":       rows,
		"Name":       form.Name,
		"Error":      form.Error,
		"NewKey":     form.NewKey,
		"NewKeyName": form.NewKeyName,
		"Shown":      newPagerCount(len(rows), "key", "keys"),
		"PageNum":    page,
		"HasMore":    hasMore,
		"PrevURL":    apiKeysPageURL(page - 1),
		"NextURL":    apiKeysPageURL(page + 1),
	})
}

// apiKeysPage renders the feed's API keys, newest first, with the form that
// makes a new one.
func (ui *AdminUI) apiKeysPage(w http.ResponseWriter, r *http.Request) {
	page := adminPageNumber(r.URL.Query())
	list, err := ui.listAPIKeysPage(r, page)
	if err != nil {
		slog.Error("api keys: list api keys", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	ui.renderAPIKeys(w, r, http.StatusOK, list, page, apiKeyForm{})
}

// apiKeyCreate makes a key from the form's name and answers with the list
// page carrying the raw key. There is no redirect: the key is not stored, so
// it could only cross one in a URL or a cookie, and this response is the one
// place it is ever shown.
//
// The name is checked by api.CreateAPIKeyRequest.Validate and the key is made
// by api.IssueAPIKey, the same two the JSON API uses, so the form and the API
// cannot disagree about either.
//
// The first page and the count are read before the key is made. Reading them
// afterwards would leave a failed read with a stored key and no page to show
// it on.
func (ui *AdminUI) apiKeyCreate(w http.ResponseWriter, r *http.Request) {
	list, err := ui.listAPIKeysPage(r, 1)
	if err != nil {
		slog.Error("api key create: list api keys", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	if err := r.ParseForm(); err != nil {
		ui.renderAPIKeys(w, r, http.StatusBadRequest, list, 1, apiKeyForm{Error: "Invalid form submission."})
		return
	}
	req := api.CreateAPIKeyRequest{Name: strings.TrimSpace(r.PostFormValue("name"))}
	if err := req.Validate(); err != nil {
		ui.renderAPIKeys(w, r, http.StatusUnprocessableEntity, list, 1, apiKeyForm{Name: req.Name, Error: err.Error()})
		return
	}

	key, rawKey, err := api.IssueAPIKey(r.Context(), ui.apiKeys, req.Name)
	if err != nil {
		slog.Error("api key create: create api key", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	// Keeps the page, and the key on it, out of the browser's cache.
	w.Header().Set("Cache-Control", "no-store")
	list.keys = append([]model.APIKey{*key}, list.keys...)
	list.active++
	ui.renderAPIKeys(w, r, http.StatusOK, list, 1, apiKeyForm{NewKey: rawKey, NewKeyName: key.Name})
}

// apiKeyDeactivate revokes a key from its row on the list. It mirrors
// api.HandleDeactivateAPIKey, except that an id that cannot be a key is a 404
// like an unknown one, as on the other admin pages. There is no way back:
// the API has no reactivate, so neither does the page.
func (ui *AdminUI) apiKeyDeactivate(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	if err := ui.apiKeys.DeactivateAPIKey(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrAPIKeyNotFound) {
			http.NotFound(w, r)
			return
		}
		slog.Error("api key deactivate: deactivate api key", "api_key_id", id, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	slog.Info("api key revoked", "api_key_id", id, "admin_sub", api.AdminSub(r))
	setFlash(w, "api_key_deactivated")
	http.Redirect(w, r, "/admin/api-keys", http.StatusSeeOther)
}
