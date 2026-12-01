package httpx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
)

func TestDatabaseAway(t *testing.T) {
	pg := func(code string) error { return fmt.Errorf("save: %w", &pgconn.PgError{Code: code}) }
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"connection failure", pg("08006"), true},
		{"too many connections", pg("53300"), true},
		{"disk full", pg("53100"), true},
		{"shutting down", pg("57P01"), true},
		{"starting up", pg("57P03"), true},
		{"a query that took too long", pg("57014"), true},
		{"an I/O error", pg("58030"), true},
		{"a deadlock", pg("40P01"), true},
		{"a lock not had in time", pg("55P03"), true},
		{"a lock refused for another reason", pg("55006"), false},
		{"a byte that isn't UTF-8", pg("22021"), false},
		{"a broken constraint", pg("23505"), false},
		{"SQL that is wrong", pg("42703"), false},
		{"out of time", fmt.Errorf("acquire: %w", context.DeadlineExceeded), true},
		{"a connection cut off", fmt.Errorf("read: %w", io.ErrUnexpectedEOF), true},
		{"a connection closed", fmt.Errorf("read: %w", io.EOF), true},
		{"any other error", errors.New("bad id"), false},
		{"none", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, DatabaseAway(tt.err))
		})
	}
}
