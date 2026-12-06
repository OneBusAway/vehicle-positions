package apitest

import (
	"context"

	"github.com/OneBusAway/vehicle-positions/internal/model"
)

// MockStore is a location store that keeps nothing: it records whether a
// report was saved, how many were and the last one's driver, and fails
// AuthorizeLocation with AuthErr and SaveLocation with Err when they are set.
type MockStore struct {
	Err          error
	AuthErr      error
	Saved        bool
	SaveCount    int
	LastDriverID string
}

func (m *MockStore) AuthorizeLocation(_ context.Context, _ *model.LocationReport) error {
	return m.AuthErr
}

func (m *MockStore) SaveLocation(ctx context.Context, loc *model.LocationReport) error {
	if m.Err != nil {
		return m.Err
	}
	m.Saved = true
	m.SaveCount++
	m.LastDriverID = loc.DriverID
	return nil
}
