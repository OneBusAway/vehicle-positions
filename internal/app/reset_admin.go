package app

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/config"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// resetAdminStore is what reset-admin needs from the store.
type resetAdminStore interface {
	GetUserByEmail(ctx context.Context, email string) (*model.User, error)
	CreateUser(ctx context.Context, name, email, password, role string) (*store.UserResponse, error)
	UpdateUser(ctx context.Context, id int64, name, email, role string) (*store.UserResponse, error)
	SetUserPasswordAndRevokeSessions(ctx context.Context, id int64, password string) error
	SetUserActiveAndRevokeSessions(ctx context.Context, id int64, active bool) error
}

// resetAdmin makes email an active admin with password, creating the account
// if there is none. It is the way back in when the only admin has lost their
// password: ADMIN_BOOTSTRAP_* does nothing once an admin exists. Setting the
// password deletes the account's refresh tokens, so a session it already holds
// cannot be renewed; but an access token or admin session cookie already
// issued keeps working until it expires. Signing everyone out at once takes
// rotating JWT_SECRET (docs/operator-manual.md, "Deactivate an account").
func resetAdmin(ctx context.Context, st resetAdminStore, email, password string) error {
	if !api.ValidEmail(email) {
		return fmt.Errorf("email %q is not valid", email)
	}
	if err := auth.ValidatePassword(password); err != nil {
		return err
	}
	user, err := st.GetUserByEmail(ctx, email)
	if errors.Is(err, store.ErrUserNotFound) {
		// Only a new account is held to the length limit: an admin saved with
		// a longer email before there was one still needs this way back in.
		if err := api.ValidateUserEmail(email); err != nil {
			return err
		}
		if _, err := st.CreateUser(ctx, "Administrator", email, password, model.RoleAdmin); err != nil {
			return fmt.Errorf("create admin: %w", err)
		}
		slog.Info("reset-admin: created admin account", "email", email)
		return nil
	}
	if err != nil {
		return fmt.Errorf("look up %s: %w", email, err)
	}
	// The password goes first: each write is its own transaction, and one that
	// fails after the others would leave an active admin with the old password.
	if err := st.SetUserPasswordAndRevokeSessions(ctx, user.ID, password); err != nil {
		return fmt.Errorf("set password for %s: %w", email, err)
	}
	if user.Role != model.RoleAdmin {
		if _, err := st.UpdateUser(ctx, user.ID, user.Name, user.Email, model.RoleAdmin); err != nil {
			return fmt.Errorf("make %s an admin: %w", email, err)
		}
	}
	if !user.Active {
		if err := st.SetUserActiveAndRevokeSessions(ctx, user.ID, true); err != nil {
			return fmt.Errorf("reactivate %s: %w", email, err)
		}
	}
	slog.Info("reset-admin: reset admin account", "email", email, "was_role", user.Role, "was_active", user.Active)
	return nil
}

// readPassword reads the new password from the first line of r. It comes in
// on stdin rather than as a flag so it never appears in the process list or
// the shell history.
func readPassword(r io.Reader) (string, error) {
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read password: %w", err)
	}
	password := strings.TrimRight(line, "\r\n")
	if password == "" {
		return "", errors.New("no password on stdin")
	}
	return password, nil
}

// runResetAdmin is the reset-admin subcommand:
//
//	vehicle-positions reset-admin -email ops@example.org < password.txt
//
// It uses the same DATABASE_URL as the server and returns the exit code.
func runResetAdmin(args []string, stdin io.Reader, stderr io.Writer) int {
	fs := flag.NewFlagSet("reset-admin", flag.ContinueOnError)
	fs.SetOutput(stderr)
	email := fs.String("email", "", "email of the admin account to reset or create (required)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: vehicle-positions reset-admin -email ADDRESS < password-file")
		fmt.Fprintln(stderr, "Reads the new password from the first line of stdin and makes ADDRESS an active admin.")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *email == "" || fs.NArg() > 0 {
		fs.Usage()
		return 2
	}
	password, err := readPassword(stdin)
	if err != nil {
		fmt.Fprintln(stderr, "reset-admin:", err)
		return 1
	}

	ctx := context.Background()
	databaseURL := config.EnvOrDefault("DATABASE_URL", defaultDatabaseURL)
	store, err := store.NewStore(ctx, databaseURL)
	if err != nil {
		fmt.Fprintln(stderr, "reset-admin:", err)
		return 1
	}
	defer store.Close()
	if err := store.Migrate(databaseURL); err != nil {
		fmt.Fprintln(stderr, "reset-admin:", err)
		return 1
	}
	if err := resetAdmin(ctx, store, *email, password); err != nil {
		fmt.Fprintln(stderr, "reset-admin:", err)
		return 1
	}
	fmt.Fprintf(stderr, "reset-admin: %s is an active admin with the new password\n", *email)
	return 0
}

// warnIfNoActiveAdmin logs a WARN when nobody can sign in to the admin UI, so
// a server started without ADMIN_BOOTSTRAP_* says so instead of starting
// silently with no way in.
func warnIfNoActiveAdmin(ctx context.Context, store interface {
	CountActiveUsersByRole(ctx context.Context, role string) (int, error)
}) {
	n, err := store.CountActiveUsersByRole(ctx, model.RoleAdmin)
	if err != nil {
		slog.Warn("could not count active admins", "error", err)
		return
	}
	if n == 0 {
		slog.Warn("no active admin account: nobody can sign in to the admin UI. " +
			"Set ADMIN_BOOTSTRAP_EMAIL and ADMIN_BOOTSTRAP_PASSWORD on an empty database, " +
			"or run `vehicle-positions reset-admin -email ADDRESS` with the password on stdin")
	}
}

// subcommand runs a named subcommand and exits, if os.Args names one.
func subcommand() {
	if len(os.Args) < 2 {
		return
	}
	switch os.Args[1] {
	case "reset-admin":
		os.Exit(runResetAdmin(os.Args[2:], os.Stdin, os.Stderr))
	case "check-gtfs":
		slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
		os.Exit(runCheckGTFS(os.Args[2:], os.Stdout, os.Stderr))
	}
}
