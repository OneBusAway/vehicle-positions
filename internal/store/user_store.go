package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/crypto/bcrypt"
)

// BcryptCost is the cost every password is hashed at, the server's dummy
// hash for an unknown account included, so both take the same time.
const BcryptCost = bcrypt.DefaultCost

// UserResponse is the API representation of a user (never includes password_hash).
type UserResponse struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Email     string    `json:"email"`
	Role      string    `json:"role"`
	Active    bool      `json:"active"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// LastSeenAt is when the user last signed in or renewed a session, in
	// UTC, nil if never.
	LastSeenAt *time.Time `json:"last_seen_at"`
}

// lastSeen is a last_seen_at column as UserResponse holds it.
func lastSeen(at pgtype.Timestamptz) *time.Time {
	if !at.Valid {
		return nil
	}
	utc := at.Time.UTC()
	return &utc
}

var ErrUserNotFound = errors.New("user not found")
var ErrDuplicateEmail = errors.New("email already exists")
var ErrUserHasTrips = errors.New("user has trips")

// ErrLastActiveAdmin is returned for a demotion, deactivation, or delete that
// would leave no active admin, and so nobody who can sign in to the admin
// site.
var ErrLastActiveAdmin = errors.New("last active admin")

// lastActiveAdminLockKey is a fixed transaction-scoped advisory lock key
// ("ADMINLCK") used to serialize admin demotions, deactivations, and deletes
// so concurrent transactions cannot both pass the active-admin count check.
const lastActiveAdminLockKey int64 = 0x41444d494e4c434b

type UserLister interface {
	ListUsers(ctx context.Context) ([]UserResponse, error)
}

// UserPager lists users one page at a time, for the paginated admin user
// list and the users API endpoint. UserLister.ListUsers stays the call for
// anything that needs every user in one go.
type UserPager interface {
	ListUsersPage(ctx context.Context, f UserFilter) ([]UserResponse, error)
}

// UserFilter narrows the user list. Zero values mean "no filter", so a
// zero-value filter lists every user — active and deactivated alike — as the
// unfiltered list always has.
type UserFilter struct {
	Role       string // "" = all roles
	Q          string // ILIKE substring on name and email
	Seen       string // "" = all login activity, use model.UserSeen values to narrow
	ActiveOnly bool   // false = both active and deactivated users
	Limit      int32  // callers pass limit+1 to detect hasMore
	Offset     int32
}

type UserGetter interface {
	GetUser(ctx context.Context, id int64) (*UserResponse, error)
}

type UserCreator interface {
	CreateUser(ctx context.Context, name, email, password, role string) (*UserResponse, error)
}

type UserUpdater interface {
	UpdateUser(ctx context.Context, id int64, name, email, role string) (*UserResponse, error)
	SetUserPasswordAndRevokeSessions(ctx context.Context, id int64, password string) error
	SetUserActiveAndRevokeSessions(ctx context.Context, id int64, active bool) error
	// GetUser and CountActiveUsersByRole are needed by the last-admin
	// deactivation guard in api.HandleUpdateUser, mirroring the check in the
	// admin UI's setUserActive.
	GetUser(ctx context.Context, id int64) (*UserResponse, error)
	CountActiveUsersByRole(ctx context.Context, role string) (int, error)
}

type UserDeleter interface {
	DeleteUser(ctx context.Context, id int64) error
}

// UserActivator toggles a user's active flag, ending their sessions when it
// deactivates them.
type UserActivator interface {
	SetUserActiveAndRevokeSessions(ctx context.Context, id int64, active bool) error
}

// UserPasswordUpdater changes a user's password and ends every session the old
// one left behind, in one transaction. The plaintext password is
// bcrypt-hashed inside the implementation before it ever reaches storage.
type UserPasswordUpdater interface {
	SetUserPasswordAndRevokeSessions(ctx context.Context, id int64, password string) error
}

// UserRoleCounter provides role-based user counts, used by the admin
// dashboard and by bootstrapAdmin to detect whether an admin already exists.
type UserRoleCounter interface {
	CountUsersByRole(ctx context.Context, role string) (int, error)
	CountActiveUsersByRole(ctx context.Context, role string) (int, error)
}

// ListUsers returns users newest-first, capped at the query's 1000-row
// safety bound. Callers that page through the list use ListUsersPage.
func (s *Store) ListUsers(ctx context.Context) ([]UserResponse, error) {
	rows, err := s.queries.ListUsers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}

	users := make([]UserResponse, 0, len(rows))
	for _, row := range rows {
		users = append(users, UserResponse{
			ID:         row.ID,
			Name:       row.Name,
			Email:      row.Email,
			Role:       row.Role,
			Active:     row.Active,
			CreatedAt:  row.CreatedAt.Time,
			UpdatedAt:  row.UpdatedAt.Time,
			LastSeenAt: lastSeen(row.LastSeenAt),
		})
	}
	return users, nil
}

// ListUsersPage returns one page of users in the same order as ListUsers,
// narrowed by f. Filtering runs in SQL rather than after the fetch, so a
// page of the admin list holds a full page of rows.
//
// Dynamic WHERE clauses make this a hand-written query rather than sqlc, the
// same trade ListTrips documents. Every value goes through arg(), so only $N
// placeholders ever reach the SQL string.
func (s *Store) ListUsersPage(ctx context.Context, f UserFilter) ([]UserResponse, error) {
	query := `
		SELECT id, name, email, role, active, created_at, updated_at, last_seen_at
		FROM users`
	var conds []string
	var args []any
	arg := func(v any) string { args = append(args, v); return fmt.Sprintf("$%d", len(args)) }
	if f.Role != "" {
		conds = append(conds, "role = "+arg(f.Role))
	}
	if f.ActiveOnly {
		conds = append(conds, "active")
	}
	if f.Q != "" {
		p := arg(likeSubstringPattern(f.Q))
		conds = append(conds, fmt.Sprintf("(name ILIKE %s OR email ILIKE %s)", p, p))
	}
	switch f.Seen {
	case model.UserSeenNever:
		conds = append(conds, "last_seen_at IS NULL")
	case model.UserSeenRecent:
		conds = append(conds, "last_seen_at >= NOW() - INTERVAL '720 hours'")
	case model.UserSeenOlder:
		conds = append(conds, "last_seen_at < NOW() - INTERVAL '720 hours'")
	}
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY created_at DESC, id DESC LIMIT " + arg(f.Limit) + " OFFSET " + arg(f.Offset)

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list users page: %w", err)
	}
	defer rows.Close()

	users := make([]UserResponse, 0)
	for rows.Next() {
		var u UserResponse
		var createdAt, updatedAt, lastSeenAt pgtype.Timestamptz
		if err := rows.Scan(&u.ID, &u.Name, &u.Email, &u.Role, &u.Active, &createdAt, &updatedAt, &lastSeenAt); err != nil {
			return nil, fmt.Errorf("scan user: %w", err)
		}
		u.CreatedAt = createdAt.Time
		u.UpdatedAt = updatedAt.Time
		u.LastSeenAt = lastSeen(lastSeenAt)
		users = append(users, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list users page: %w", err)
	}
	return users, nil
}

var _ UserPager = (*Store)(nil)

func (s *Store) GetUser(ctx context.Context, id int64) (*UserResponse, error) {
	row, err := s.queries.GetUserByID(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("get user: %w", err)
	}

	return &UserResponse{
		ID:         row.ID,
		Name:       row.Name,
		Email:      row.Email,
		Role:       row.Role,
		Active:     row.Active,
		CreatedAt:  row.CreatedAt.Time,
		UpdatedAt:  row.UpdatedAt.Time,
		LastSeenAt: lastSeen(row.LastSeenAt),
	}, nil
}

func (s *Store) CreateUser(ctx context.Context, name, email, password, role string) (*UserResponse, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), BcryptCost)
	if err != nil {
		return nil, fmt.Errorf("hash password: %w", err)
	}

	var row db.CreateUserRow
	err = s.inTx(ctx, func(q *db.Queries) error {
		var err error
		row, err = createUser(ctx, q, db.CreateUserParams{
			Name:         name,
			Email:        email,
			PasswordHash: string(hash),
			Role:         role,
		})
		return err
	})
	if err != nil {
		if isDuplicateEmail(err) {
			return nil, ErrDuplicateEmail
		}
		return nil, fmt.Errorf("create user: %w", err)
	}

	return &UserResponse{
		ID:        row.ID,
		Name:      row.Name,
		Email:     row.Email,
		Role:      row.Role,
		Active:    row.Active,
		CreatedAt: row.CreatedAt.Time,
		UpdatedAt: row.UpdatedAt.Time,
	}, nil
}

// createUser makes an account through q and records it in the audit log. The
// user form, the API and the CSV import all make accounts through it. A
// duplicate email comes back as the database's error, for the caller to tell
// apart with isDuplicateEmail.
func createUser(ctx context.Context, q *db.Queries, params db.CreateUserParams) (db.CreateUserRow, error) {
	row, err := q.CreateUser(ctx, params)
	if err != nil {
		return db.CreateUserRow{}, err
	}
	err = recordAudit(ctx, q, audit.AuditChange{
		ObjectType: audit.AuditUser, ObjectID: strconv.FormatInt(row.ID, 10), Action: audit.AuditCreate,
		After: audit.UserAudit{Name: row.Name, Email: row.Email, Role: row.Role, Active: row.Active},
	})
	if err != nil {
		return db.CreateUserRow{}, err
	}
	return row, nil
}

// UpdateUser updates a user's name, email, and role. A role change ends every
// token issued to the user before it, for good: changing the role back later
// does not revive them. A change to viewer also unassigns the account's
// vehicles, and is refused with ErrViewerWithTrip while it has a trip running.
func (s *Store) UpdateUser(ctx context.Context, id int64, name, email, role string) (*UserResponse, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", lastActiveAdminLockKey); err != nil {
		return nil, fmt.Errorf("lock active admins: %w", err)
	}
	row, err := updateUser(ctx, s.queries.WithTx(tx), s.now, id, name, email, role)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit update user: %w", err)
	}

	return &UserResponse{
		ID:         row.ID,
		Name:       row.Name,
		Email:      row.Email,
		Role:       row.Role,
		Active:     row.Active,
		CreatedAt:  row.CreatedAt.Time,
		UpdatedAt:  row.UpdatedAt.Time,
		LastSeenAt: lastSeen(row.LastSeenAt),
	}, nil
}

// updateUser is UpdateUser through q, recording what changed in the audit
// log. The user form, the API and the CSV import all update accounts through
// it. It returns ErrUserNotFound, ErrDuplicateEmail and ErrViewerWithTrip as
// UpdateUser does. now is the store's clock, which a role change's end of the
// account's sign-ins is read from (Store.clock).
func updateUser(ctx context.Context, q *db.Queries, now func() time.Time, id int64, name, email, role string) (db.UpdateUserRow, error) {
	old, err := q.GetUserForUpdate(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.UpdateUserRow{}, ErrUserNotFound
	}
	if err != nil {
		return db.UpdateUserRow{}, fmt.Errorf("update user: %w", err)
	}
	if old.Role == model.RoleAdmin && old.Active && role != model.RoleAdmin {
		admins, err := q.CountActiveUsersByRole(ctx, model.RoleAdmin)
		if err != nil {
			return db.UpdateUserRow{}, fmt.Errorf("update user: %w", err)
		}
		if admins <= 1 {
			return db.UpdateUserRow{}, ErrLastActiveAdmin
		}
	}
	row, err := q.UpdateUser(ctx, db.UpdateUserParams{
		Name:    name,
		Email:   email,
		Role:    role,
		EndedAt: pgtype.Timestamptz{Time: now(), Valid: true},
		ID:      id,
	})
	if err != nil {
		if isDuplicateEmail(err) {
			return db.UpdateUserRow{}, ErrDuplicateEmail
		}
		return db.UpdateUserRow{}, fmt.Errorf("update user: %w", err)
	}
	err = recordAudit(ctx, q, audit.AuditChange{
		ObjectType: audit.AuditUser, ObjectID: strconv.FormatInt(id, 10), Action: audit.AuditUpdate,
		Before: audit.UserAudit(old),
		After:  audit.UserAudit{Name: row.Name, Email: row.Email, Role: row.Role, Active: row.Active},
	})
	if err != nil {
		return db.UpdateUserRow{}, err
	}
	// A viewer can't drive, so an account made one loses its vehicles in the
	// same change.
	if role == model.RoleViewer && old.Role != model.RoleViewer {
		if err := dropAssignments(ctx, q, id); err != nil {
			return db.UpdateUserRow{}, err
		}
	}
	return row, nil
}

// DeleteUser removes a user from the database by ID. It returns
// ErrUserHasTrips when the user still owns trips (FK violation),
// ErrLastActiveAdmin when the user is the only active admin, and
// ErrUserNotFound when no matching row exists.
func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", lastActiveAdminLockKey); err != nil {
		return fmt.Errorf("lock active admins: %w", err)
	}
	q := s.queries.WithTx(tx)
	old, err := q.GetUserForUpdate(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrUserNotFound
	}
	if err != nil {
		return fmt.Errorf("delete user: %w", err)
	}
	// The update refuses to deactivate or demote the last active admin,
	// and a delete would do the same harm with no account left to put
	// right. The advisory lock serializes this count with other admin
	// changes across rows.
	if old.Role == model.RoleAdmin && old.Active {
		admins, err := q.CountActiveUsersByRole(ctx, model.RoleAdmin)
		if err != nil {
			return fmt.Errorf("delete user: %w", err)
		}
		if admins <= 1 {
			return ErrLastActiveAdmin
		}
	}
	if _, err := q.DeleteUser(ctx, id); err != nil {
		if isFKViolation(err) {
			return ErrUserHasTrips
		}
		return fmt.Errorf("delete user: %w", err)
	}
	if err := recordAudit(ctx, q, audit.AuditChange{
		ObjectType: audit.AuditUser, ObjectID: strconv.FormatInt(id, 10), Action: audit.AuditDelete,
		Before: audit.UserAudit(old),
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// CountUsersByRole returns the total number of users with the given role.
func (s *Store) CountUsersByRole(ctx context.Context, role string) (int, error) {
	n, err := s.queries.CountUsersByRole(ctx, role)
	if err != nil {
		return 0, fmt.Errorf("count users by role: %w", err)
	}
	return int(n), nil
}

// CountActiveUsersByRole returns the number of active users with the given role.
func (s *Store) CountActiveUsersByRole(ctx context.Context, role string) (int, error) {
	n, err := s.queries.CountActiveUsersByRole(ctx, role)
	if err != nil {
		return 0, fmt.Errorf("count active users by role: %w", err)
	}
	return int(n), nil
}

// isDuplicateEmail checks if the error is a PostgreSQL unique violation on the email column.
func isDuplicateEmail(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && strings.Contains(pgErr.ConstraintName, "email") {
		return true
	}
	return false
}
