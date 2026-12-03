package apitest

import (
	"context"
	"fmt"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
)

// SeedAPIKeys builds n active keys with zero-padded names so a name like
// "Consumer 050" can't be a substring of another row's name.
func SeedAPIKeys(n int) []model.APIKey {
	keys := make([]model.APIKey, 0, n)
	for i := 1; i <= n; i++ {
		keys = append(keys, model.APIKey{ID: int64(i), Name: fmt.Sprintf("Consumer %03d", i), Active: true})
	}
	return keys
}

// FakeAPIKeyManager is the admin CRUD surface, recording what the handlers
// persist so tests can assert on the stored row rather than the response only.
type FakeAPIKeyManager struct {
	Keys          []model.APIKey
	CreateErr     error
	ListErr       error
	CountErr      error
	DeactivateErr error
	Deactivated   []int64
}

func (f *FakeAPIKeyManager) CreateAPIKey(_ context.Context, name, keyHash string) (*model.APIKey, error) {
	if f.CreateErr != nil {
		return nil, f.CreateErr
	}
	key := model.APIKey{
		ID:        int64(len(f.Keys) + 1),
		Name:      name,
		KeyHash:   keyHash,
		Active:    true,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	f.Keys = append(f.Keys, key)
	return &key, nil
}

// ListAPIKeysPage pages over keys in the order they are held, which the tests
// treat as newest first, the order the real query returns.
func (f *FakeAPIKeyManager) ListAPIKeysPage(_ context.Context, limit, offset int) ([]model.APIKey, error) {
	if f.ListErr != nil {
		return nil, f.ListErr
	}
	start := min(offset, len(f.Keys))
	end := min(start+limit, len(f.Keys))
	keys := make([]model.APIKey, 0, end-start)
	return append(keys, f.Keys[start:end]...), nil
}

func (f *FakeAPIKeyManager) CountActiveAPIKeys(_ context.Context) (int, error) {
	if f.CountErr != nil {
		return 0, f.CountErr
	}
	active := 0
	for _, k := range f.Keys {
		if k.Active {
			active++
		}
	}
	return active, nil
}

func (f *FakeAPIKeyManager) DeactivateAPIKey(_ context.Context, id int64) error {
	if f.DeactivateErr != nil {
		return f.DeactivateErr
	}
	f.Deactivated = append(f.Deactivated, id)
	return nil
}
