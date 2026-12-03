package store

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
)

// isDuplicateEmail must keep recognizing a duplicate after the constraint
// changed from users_email_key to users_email_lower_key.
func TestIsDuplicateEmail_LowerIndex(t *testing.T) {
	assert.True(t, isDuplicateEmail(&pgconn.PgError{Code: "23505", ConstraintName: "users_email_lower_key"}))
	assert.False(t, isDuplicateEmail(&pgconn.PgError{Code: "23505", ConstraintName: "user_vehicles_pkey"}))
	assert.False(t, isDuplicateEmail(errors.New("other")))
}
