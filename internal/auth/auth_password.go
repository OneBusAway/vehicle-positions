package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
)

// ChangePasswordRequest is the JSON payload for POST /api/v1/auth/password.
type ChangePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
	// RefreshToken is the caller's own, the sign-in that goes on.
	RefreshToken string `json:"refresh_token"`
}

// HandleChangePassword lets a driver set a new password, given the current one.
// Every other sign-in of theirs ends at once; the one whose refresh token they
// send goes on, with the same refresh token, so an answer lost on the way does
// not sign it out.
//
// A wrong current password is a 422: the apps read a 401 as a sign-in that is
// over. Guesses at it use up the account's and the address's login budget, so a
// phone left signed in is no way round the login's limit.
func HandleChangePassword(st store.OwnPasswordChanger, limiter *LoginRateLimiter, trustProxy bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || !strings.EqualFold(mediaType, "application/json") {
			httpx.WriteJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "Content-Type must be application/json"})
			return
		}
		userID, claimsErr := UserIDFromClaims(r)
		if claimsErr != nil {
			slog.Warn("handleChangePassword: invalid claims", "error", claimsErr)
			httpx.WriteJSON(w, claimsErr.Status, map[string]string{"error": claimsErr.Error()})
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, 1<<10)
		var req ChangePasswordRequest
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
		if req.CurrentPassword == "" || req.NewPassword == "" || req.RefreshToken == "" {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "current_password, new_password and refresh_token are required"})
			return
		}
		if err := ValidatePassword(req.NewPassword); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "new_" + err.Error()})
			return
		}

		email, hash, err := st.GetUserCredentials(r.Context(), userID)
		if err != nil {
			if errors.Is(err, store.ErrUserNotFound) {
				httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token"})
				return
			}
			slog.Error("change password: database error", "sub", userID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}
		ip := httpx.ClientIP(r, trustProxy)
		if limiter != nil && !limiter.Allow(ip, email) {
			slog.Warn("change password: too many attempts", "sub", userID, "ip", ip)
			httpx.SetRetryAfter(w, limiter.RetryAfter())
			httpx.WriteJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many attempts"})
			return
		}
		if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.CurrentPassword)); err != nil {
			if errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
				writeWrongCurrentPassword(w, userID, ip)
				return
			}
			slog.Error("change password: bcrypt error", "sub", userID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}
		if limiter != nil {
			limiter.RecordSuccess(ip, email)
		}

		claims, _ := r.Context().Value(ClaimsKey).(jwt.MapClaims)
		r, err = audit.WithAuditActor(r, claims, trustProxy)
		if err != nil {
			slog.Error("change password: audit actor", "sub", userID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}
		err = st.ChangeOwnPassword(r.Context(), store.PasswordChange{
			UserID: userID, CheckedHash: hash, NewPassword: req.NewPassword,
			KeepTokenHash: store.HashRefreshToken(req.RefreshToken),
		})
		switch {
		case errors.Is(err, store.ErrPasswordChangedMeanwhile):
			writeWrongCurrentPassword(w, userID, ip)
		case errors.Is(err, store.ErrRefreshTokenNotFound):
			slog.Warn("change password: refresh token is not a live one of the account's", "sub", userID, "ip", ip)
			httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "refresh_token is not a current one of this account's"})
		case errors.Is(err, store.ErrUserNotFound):
			httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token"})
		case err != nil:
			slog.Error("change password failed", "sub", userID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		default:
			slog.Info("password changed by its account, other sign-ins ended", "sub", userID, "ip", ip)
			w.WriteHeader(http.StatusNoContent)
		}
	}
}

func writeWrongCurrentPassword(w http.ResponseWriter, userID int64, ip string) {
	slog.Warn("change password: wrong current password", "sub", userID, "ip", ip)
	httpx.WriteJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "current password is wrong"})
}

// MinPasswordLength is the minimum number of characters in a password, and
// maxPasswordBytes is bcrypt's input limit: bcrypt.GenerateFromPassword
// rejects anything longer. Both are enforced everywhere passwords are set —
// the users API, the admin UI forms, and the bootstrap admin path — via
// ValidatePassword. The maximum has to be checked here, before any write:
// api.HandleUpdateUser saves the profile before it hashes the new password,
// so a password bcrypt rejects later would leave the profile changed and the
// password not.
const (
	MinPasswordLength = 8
	maxPasswordBytes  = 72
)

// ValidatePassword enforces the shared password-length policy.
func ValidatePassword(password string) error {
	if utf8.RuneCountInString(password) < MinPasswordLength {
		return fmt.Errorf("password must be at least %d characters", MinPasswordLength)
	}
	if len(password) > maxPasswordBytes {
		return fmt.Errorf("password must be at most %d bytes", maxPasswordBytes)
	}
	return nil
}
