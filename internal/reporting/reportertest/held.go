package reportertest

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// HeldStore holds the read of each day's trips until the test lets that day
// go, so a test can see which days are worked out at the same time. The day
// Fail names, YYYY-MM-DD, is not held: its read fails at once with Err.
type HeldStore struct {
	loc  *time.Location
	Fail string
	Err  error

	mu    sync.Mutex
	gates map[string]chan struct{}
	// held counts the reads of each day waiting now, so two reads of one
	// day count as two.
	held map[string]int
	// MostHeld is the most reads that waited at the same time.
	MostHeld int
	read     []string
}

// NewHeldStore is a store that holds the reads of days in ix's timezone.
func NewHeldStore(ix *rider.Index) *HeldStore {
	return &HeldStore{loc: ix.Timezone(), gates: make(map[string]chan struct{}), held: make(map[string]int)}
}

// gate is the channel that lets date's read go, made on first use.
func (s *HeldStore) gate(date string) chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, ok := s.gates[date]
	if !ok {
		g = make(chan struct{})
		s.gates[date] = g
	}
	return g
}

// Release lets date's reads go, and any later read of it at once.
func (s *HeldStore) Release(date string) {
	gate := s.gate(date)
	select {
	case <-gate:
	default:
		close(gate)
	}
}

// ListTripsStartedBetween reads from the start of the day before the one
// reported, which in the fixture's late summer is that day's local midnight.
func (s *HeldStore) ListTripsStartedBetween(ctx context.Context, from, _ time.Time) ([]model.TripSummary, error) {
	date := from.In(s.loc).AddDate(0, 0, 1).Format(reporting.ReportDateLayout)
	s.mu.Lock()
	s.read = append(s.read, date)
	fail, failErr := s.Fail, s.Err
	s.mu.Unlock()
	if date == fail {
		return nil, failErr
	}
	gate := s.gate(date)
	s.mu.Lock()
	s.held[date]++
	s.MostHeld = max(s.MostHeld, s.holding())
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.held[date]--; s.held[date] == 0 {
			delete(s.held, date)
		}
		s.mu.Unlock()
	}()
	select {
	case <-gate:
		return make([]model.TripSummary, 0), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ListTrails has no trails: the held days have no trips.
func (s *HeldStore) ListTrails(context.Context, []int64) (map[int64][]model.LocationPoint, error) {
	return make(map[int64][]model.LocationPoint), nil
}

// ListServiceDays has no days: the held store keeps none, so every day is
// worked out.
func (s *HeldStore) ListServiceDays(context.Context, time.Time, time.Time) ([]reporting.StoredServiceDay, error) {
	return nil, nil
}

// ListUserNames has no names: the held store has no accounts.
func (s *HeldStore) ListUserNames(context.Context, []int64) (map[int64]string, error) {
	return map[int64]string{}, nil
}

// SaveServiceDay keeps nothing.
func (s *HeldStore) SaveServiceDay(context.Context, reporting.StoredServiceDay) error {
	return nil
}

// holding is how many reads are waiting now. The caller holds s.mu.
func (s *HeldStore) holding() int {
	n := 0
	for _, count := range s.held {
		n += count
	}
	return n
}

// HeldDays are the days whose reads are waiting now, oldest first, a day read
// twice at once listed twice.
func (s *HeldStore) HeldDays() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	days := make([]string, 0, len(s.held))
	for d, count := range s.held {
		for range count {
			days = append(days, d)
		}
	}
	slices.Sort(days)
	return days
}

// ReadDays are the days read so far, in the order their reads began.
func (s *HeldStore) ReadDays() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.read)
}
