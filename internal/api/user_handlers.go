package api

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/mail"
	"strconv"
	"strings"

	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

type CreateUserRequest struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Password string `json:"password"`
	Role     string `json:"role"`
}

type UpdateUserRequest struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	Role  string `json:"role"`
	// Password, when non-empty, replaces the user's password. Blank keeps
	// the current one — the same contract as the admin UI's edit form.
	Password string `json:"password"`
	// Active, when non-nil, toggles the user's active flag. Deactivation
	// revokes every refresh token the user holds. Omitting the field
	// leaves the flag unchanged.
	Active *bool `json:"active,omitempty"`
}

type userListResponse struct {
	Count   int                  `json:"count"`
	HasMore bool                 `json:"has_more"`
	Users   []store.UserResponse `json:"users"`
}

// HandleListUsers returns one page of users, newest first, bounded by the
// limit/offset query params and narrowed by the optional q and role filters.
// Deactivated users are included, as they always have been. It fetches
// limit+1 rows from the store to detect has_more without a separate count
// query, as HandleListTrips does.
func HandleListUsers(st store.UserPager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		limit, offset, ok := httpx.ParseListPageParams(w, r)
		if !ok {
			return
		}

		query := r.URL.Query()
		q := query.Get("q")
		if err := httpx.ValidateListQuery(q); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		role := query.Get("role")
		if !model.ValidUserRoleFilter(role) {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": `role must be "", "driver", "admin" or "viewer"`})
			return
		}

		users, err := st.ListUsersPage(r.Context(), store.UserFilter{
			Role: role,
			Q:    q,
			// Fetch one extra row to detect whether results were truncated at limit.
			Limit:  int32(limit) + 1,
			Offset: int32(offset),
		})
		if err != nil {
			slog.Error("failed to list users", "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		hasMore := len(users) > limit
		if hasMore {
			users = users[:limit]
		}
		if users == nil {
			users = make([]store.UserResponse, 0)
		}

		httpx.WriteJSON(w, http.StatusOK, userListResponse{
			Count:   len(users),
			HasMore: hasMore,
			Users:   users,
		})
	}
}

// HandleGetUser serves GET /api/v1/admin/users/{id}.
func HandleGetUser(st store.UserGetter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := parseUserID(r)
		if err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid user id"})
			return
		}

		user, err := st.GetUser(r.Context(), id)
		if err != nil {
			if errors.Is(err, store.ErrUserNotFound) {
				httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "user not found"})
				return
			}
			slog.Error("failed to get user", "id", id, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}
		httpx.WriteJSON(w, http.StatusOK, user)
	}
}

// HandleCreateUser serves POST /api/v1/admin/users.
func HandleCreateUser(st store.UserCreator) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		contentType := r.Header.Get("Content-Type")
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || !strings.EqualFold(mediaType, "application/json") {
			httpx.WriteJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "Content-Type must be application/json"})
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, 1<<10)

		var req CreateUserRequest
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

		if err := ValidateUserName(req.Name); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if req.Email == "" {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "email is required"})
			return
		}
		if !ValidEmail(req.Email) {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "email is not valid"})
			return
		}
		if req.Password == "" {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "password is required"})
			return
		}
		if err := auth.ValidatePassword(req.Password); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if !model.ValidUserRole(req.Role) {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "role must be 'driver', 'admin' or 'viewer'"})
			return
		}

		user, err := st.CreateUser(r.Context(), req.Name, req.Email, req.Password, req.Role)
		if err != nil {
			if errors.Is(err, store.ErrDuplicateEmail) {
				httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "email already exists"})
				return
			}
			slog.Error("failed to create user", "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}
		httpx.WriteJSON(w, http.StatusCreated, user)
	}
}

// HandleUpdateUser serves PUT /api/v1/admin/users/{id}.
func HandleUpdateUser(st store.UserUpdater) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		contentType := r.Header.Get("Content-Type")
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || !strings.EqualFold(mediaType, "application/json") {
			httpx.WriteJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "Content-Type must be application/json"})
			return
		}

		id, err := parseUserID(r)
		if err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid user id"})
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, 1<<10)

		var req UpdateUserRequest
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

		if err := ValidateUserName(req.Name); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if req.Email == "" {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "email is required"})
			return
		}
		if !ValidEmail(req.Email) {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "email is not valid"})
			return
		}
		if !model.ValidUserRole(req.Role) {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "role must be 'driver', 'admin' or 'viewer'"})
			return
		}
		if req.Password != "" {
			if err := auth.ValidatePassword(req.Password); err != nil {
				httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
		}

		// ── Load the original user BEFORE any writes ──────────────────
		// The last-admin guard needs the pre-update state. Reading after
		// UpdateUser would see the new role, letting an admin demote
		// themselves to driver AND deactivate in the same request —
		// bypassing the guard entirely. A 422 returned after UpdateUser
		// would also leave behind partial profile/password changes.
		original, err := st.GetUser(r.Context(), id)
		if err != nil {
			if errors.Is(err, store.ErrUserNotFound) {
				httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "user not found"})
				return
			}
			slog.Error("failed to get user before update", "id", id, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		// ── Validate role/active changes against the ORIGINAL state ────
		// Determine the effective role and active flag after the proposed
		// update so we can check whether the result would leave zero
		// active admins. This catches deactivation, role demotion, and
		// the combination of both in a single request.
		newRole := req.Role
		newActive := original.Active
		if req.Active != nil {
			newActive = *req.Active
		}

		wasActiveAdmin := original.Role == model.RoleAdmin && original.Active
		willBeActiveAdmin := newRole == model.RoleAdmin && newActive
		if wasActiveAdmin && !willBeActiveAdmin {
			admins, err := st.CountActiveUsersByRole(r.Context(), model.RoleAdmin)
			if err != nil {
				slog.Error("failed to count active admins", "error", err)
				httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
				return
			}
			if admins <= 1 {
				// Worded as in the admin UI. When a request does both,
				// deactivation is named: it locks the account out even with
				// the admin role kept, so dropping the role change alone
				// would not make the request acceptable.
				msg := "cannot demote the last active admin"
				if !newActive {
					msg = "cannot deactivate the last active admin"
				}
				httpx.WriteJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": msg})
				return
			}
		}

		// ── All validation passed — now commit writes ──────────────────
		user, err := st.UpdateUser(r.Context(), id, req.Name, req.Email, req.Role)
		if err != nil {
			if errors.Is(err, store.ErrUserNotFound) {
				httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "user not found"})
				return
			}
			if errors.Is(err, store.ErrDuplicateEmail) {
				httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "email already exists"})
				return
			}
			if errors.Is(err, store.ErrViewerWithTrip) {
				httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": store.ErrViewerWithTrip.Error()})
				return
			}
			slog.Error("failed to update user", "id", id, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		if req.Password != "" {
			// A password reset is how an admin responds to a stolen phone, so
			// it has to end the sessions that phone holds. The access token
			// still runs out its own clock, but without this the thief's
			// refresh token renews indefinitely and the reset accomplishes
			// nothing. Reported as a failure rather than logged and ignored:
			// an admin who sees success must not be left believing the
			// account is secured when it is not.
			if err := st.SetUserPasswordAndRevokeSessions(r.Context(), id, req.Password); err != nil {
				if errors.Is(err, store.ErrUserNotFound) {
					httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "user not found"})
					return
				}
				slog.Error("failed to change user password and revoke refresh tokens", "id", id, "error", err)
				httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
				return
			}
		}

		if req.Active != nil {
			if err := st.SetUserActiveAndRevokeSessions(r.Context(), id, *req.Active); err != nil {
				if errors.Is(err, store.ErrUserNotFound) {
					httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "user not found"})
					return
				}
				slog.Error("failed to set user active", "id", id, "active", *req.Active, "error", err)
				httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
				return
			}
			user.Active = *req.Active
		}

		httpx.WriteJSON(w, http.StatusOK, user)
	}
}

// HandleDeleteUser serves DELETE /api/v1/admin/users/{id}.
func HandleDeleteUser(st store.UserDeleter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := parseUserID(r)
		if err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid user id"})
			return
		}

		if err := st.DeleteUser(r.Context(), id); err != nil {
			if errors.Is(err, store.ErrUserNotFound) {
				httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "user not found"})
				return
			}
			if errors.Is(err, store.ErrUserHasTrips) {
				httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "cannot delete a user who has trips; deactivate the user instead"})
				return
			}
			if errors.Is(err, store.ErrLastActiveAdmin) {
				httpx.WriteJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "cannot delete the last active admin"})
				return
			}
			slog.Error("failed to delete user", "id", id, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// ValidateUserName checks a user's name, for the API, the forms and the CSV
// import alike.
func ValidateUserName(name string) error {
	if name == "" {
		return errors.New("name is required")
	}
	return model.ValidateStorable("name", name)
}

// ValidEmail reports whether email is a bare address that net/mail parses
// back unchanged. ParseAddress also accepts "Name <a@example.com>", a
// "(comment)" or surrounding spaces and returns only the address inside, so
// comparing the two refuses anything but the address itself. It takes none that
// Postgres can't hold: a NUL or a byte that isn't UTF-8 does not parse.
func ValidEmail(email string) bool {
	addr, err := mail.ParseAddress(email)
	return err == nil && addr.Address == email
}

func parseUserID(r *http.Request) (int64, error) {
	idStr := r.PathValue("id")
	if idStr == "" {
		return 0, errors.New("missing id")
	}
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("invalid id")
	}
	return id, nil
}
