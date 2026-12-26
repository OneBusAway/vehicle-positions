package model

import "time"

// User represents a row in the users table.
type User struct {
	ID           int64
	Name         string
	Email        string
	PasswordHash string
	Role         string
	Active       bool
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

const (
	UserSeenNever  = "never"
	UserSeenRecent = "recent"
	UserSeenOlder  = "older"
)

// ValidUserSeenFilter validates the list filter used by both admin interfaces.
func ValidUserSeenFilter(seen string) bool {
	switch seen {
	case "", UserSeenNever, UserSeenRecent, UserSeenOlder:
		return true
	default:
		return false
	}
}
