package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// adminBootstrapStore is the narrow store interface bootstrapAdmin needs.
type adminBootstrapStore interface {
	CountUsersByRole(ctx context.Context, role string) (int, error)
	CreateUser(ctx context.Context, name, email, password, role string) (*store.UserResponse, error)
}

// bootstrapAdmin creates the first admin account from ADMIN_BOOTSTRAP_* env
// vars, but only when the users table holds zero admins (spec §4.12).
func bootstrapAdmin(ctx context.Context, st adminBootstrapStore, email, password string) error {
	n, err := st.CountUsersByRole(ctx, model.RoleAdmin)
	if err != nil {
		return fmt.Errorf("bootstrap admin: count: %w", err)
	}
	if n > 0 {
		slog.Info("admin bootstrap skipped: admin users already exist", "count", n)
		return nil
	}
	// Held to the check every other way of creating a user applies. An
	// address the admin sign-in form cannot submit would leave an admin
	// nobody can sign in as, and bootstrap never runs again once one exists.
	if err := api.ValidateUserEmail(email); err != nil {
		return fmt.Errorf("bootstrap admin: %w: %q", err, email)
	}
	if err := auth.ValidatePassword(password); err != nil {
		return fmt.Errorf("bootstrap admin: %w", err)
	}
	if _, err := st.CreateUser(ctx, "Administrator", email, password, model.RoleAdmin); err != nil {
		// Two instances starting concurrently can both observe zero admins;
		// the users.email unique index makes the INSERT the arbiter. The
		// loser sees a duplicate-email error and must treat it as "already
		// bootstrapped" rather than fail startup.
		if errors.Is(err, store.ErrDuplicateEmail) {
			slog.Info("admin bootstrap skipped: bootstrap email already exists", "email", email)
			return nil
		}
		return fmt.Errorf("bootstrap admin: create: %w", err)
	}
	slog.Info("bootstrapped initial admin user", "email", email)
	return nil
}
