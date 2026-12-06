package store

import (
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/store/db"
)

// The store's tests that use storetest are in package store_test, because
// storetest imports this package. These are the parts of the store they read
// that nothing else does.

// SetClock replaces the store's clock. Nil puts time.Now back.
func (s *Store) SetClock(now func() time.Time) { s.clock = now }

// Queries is the generated queries the store runs.
func (s *Store) Queries() *db.Queries { return s.queries }

// ListAlertsRaisedBetweenSQL is the query ListAlertsRaisedBetween runs.
const ListAlertsRaisedBetweenSQL = listAlertsRaisedBetweenSQL

var (
	// ImportFailed is importFailed.
	ImportFailed = importFailed
	// IsDuplicateEmail is isDuplicateEmail.
	IsDuplicateEmail = isDuplicateEmail
	// RollbackTx is rollbackTx.
	RollbackTx = rollbackTx
)
