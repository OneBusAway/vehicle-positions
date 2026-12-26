package store_test

import (
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStore_ListTripAlerts(t *testing.T) {
	store := storetest.New(t)
	trip := storetest.StartAlertTrip(t, store)
	started := trip.StartTime
	ended := started.Add(30 * time.Minute)
	other := trip
	err := store.Pool().QueryRow(t.Context(), `
		INSERT INTO trips (user_id, vehicle_id, route_id, start_time, end_time, status)
		SELECT user_id, vehicle_id, route_id, start_time, $2, 'completed' FROM trips WHERE id = $1
		RETURNING id
	`, trip.ID, ended).Scan(&other.ID)
	require.NoError(t, err)

	cleared := ended.Add(time.Minute)
	insertAlert(t, store, trip, alerting.AlertQuiet, "R1", started.Add(-time.Second), &cleared)
	insertAlert(t, store, trip, alerting.AlertOffRoute, "R1", started, &cleared)
	insertAlert(t, store, trip, alerting.AlertBunched, "R1", ended, nil)
	insertAlert(t, store, trip, alerting.AlertNotStarted, "R1", ended.Add(-time.Second), nil)
	insertAlert(t, store, trip, alerting.AlertNotMoving, "R1", ended.Add(time.Second), nil)
	insertAlert(t, store, other, alerting.AlertQuiet, "R1", started.Add(time.Second), nil)

	rows, err := store.ListTripAlerts(t.Context(), trip.ID, started, ended)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, alerting.AlertOffRoute, rows[0].Kind)
	assert.True(t, started.Equal(rows[0].RaisedAt))
	require.NotNil(t, rows[0].ClearedAt)
	assert.True(t, cleared.Equal(*rows[0].ClearedAt))
	assert.Equal(t, alerting.AlertBunched, rows[1].Kind)
	assert.True(t, ended.Equal(rows[1].RaisedAt))
	assert.Nil(t, rows[1].ClearedAt)
}
