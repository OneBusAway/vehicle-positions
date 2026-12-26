package store_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	. "github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
)

func registerTestRider(t *testing.T, store *Store) *Rider {
	t.Helper()
	r, created, err := store.RegisterRider(context.Background(), uuid.NewString(), "ios", "org.test", "1.0")
	require.NoError(t, err)
	require.True(t, created)
	return r
}

func startTestRide(t *testing.T, store *Store, riderID string) *Ride {
	t.Helper()
	ride := &Ride{ID: uuid.NewString(), RiderID: riderID, TripID: "T1", StartDate: "20260902", RouteID: "R1"}
	require.NoError(t, store.StartRide(context.Background(), ride))
	return ride
}

func TestRiderStore_RegisterIsIdempotent(t *testing.T) {
	store := storetest.New(t)
	inst := uuid.NewString()
	r1, created, err := store.RegisterRider(context.Background(), inst, "ios", "org.test", "1.0")
	require.NoError(t, err)
	assert.True(t, created)
	assert.Equal(t, "new", r1.Tier)
	assert.Equal(t, 0, r1.Score)

	r2, created, err := store.RegisterRider(context.Background(), inst, "ios", "org.test", "1.1")
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, r1.ID, r2.ID)
	assert.Equal(t, "1.1", r2.AppVersion)

	got, err := store.GetRider(context.Background(), r1.ID)
	require.NoError(t, err)
	assert.Equal(t, inst, got.InstallationID)
	_, err = store.GetRider(context.Background(), uuid.NewString())
	assert.ErrorIs(t, err, ErrRiderNotFound)
}

func TestRiderStore_StartRideAndRecordPoints(t *testing.T) {
	store := storetest.New(t)
	r := registerTestRider(t, store)
	ride := startTestRide(t, store, r.ID)
	assert.False(t, ride.StartedAt.IsZero())
	assert.Equal(t, "active", ride.Status)
	assert.Equal(t, "pending", ride.State)

	acc := 5.0
	deviation := 30
	pts := []RidePointRecord{
		{Latitude: 47.6, Longitude: -122.33, Accuracy: &acc, Timestamp: 1756800000, Outcome: "matched", Corroboration: "unavailable", AlongShape: 10, DistanceToShape: 1},
		{Latitude: 47.601, Longitude: -122.33, Timestamp: 1756800005, Outcome: "matched", Corroboration: "none", AlongShape: 20, DistanceToShape: 2, ScheduleDeviationSeconds: &deviation},
	}
	prog := RideProgress{State: "verified", Corroborated: false, PointsTotal: 2, PointsMatched: 2}
	require.NoError(t, store.RecordRidePoints(context.Background(), ride.ID, r.ID, pts, prog))

	n, err := store.Queries().CountRidePointsForRide(context.Background(), ride.ID)
	require.NoError(t, err)
	assert.EqualValues(t, 2, n)
	got, err := store.Queries().GetRide(context.Background(), ride.ID)
	require.NoError(t, err)
	assert.Equal(t, "verified", got.State)
	assert.EqualValues(t, 2, got.PointsMatched)

	rider, err := store.GetRider(context.Background(), r.ID)
	require.NoError(t, err)
	assert.True(t, rider.LastSeenAt.After(r.LastSeenAt), "recording points touches the rider")
}

func TestRiderStore_RecordRidePointsIsIdempotent(t *testing.T) {
	store := storetest.New(t)
	r := registerTestRider(t, store)
	ride := startTestRide(t, store, r.ID)
	points := []RidePointRecord{
		{Latitude: 47.6, Longitude: -122.33, Timestamp: 1756800000, Outcome: "matched", Corroboration: "none"},
		{Latitude: 47.601, Longitude: -122.33, Timestamp: 1756800005, Outcome: "matched", Corroboration: "none"},
	}
	progress := RideProgress{State: "verified", PointsTotal: 2, PointsMatched: 2}

	require.NoError(t, store.RecordRidePoints(context.Background(), ride.ID, r.ID, points, progress))
	// Replaying a committed batch must not duplicate its raw point records.
	require.NoError(t, store.RecordRidePoints(context.Background(), ride.ID, r.ID, points, progress))

	count, err := store.Queries().CountRidePointsForRide(context.Background(), ride.ID)
	require.NoError(t, err)
	assert.EqualValues(t, 2, count)
}

func TestRiderStore_FinishRide_UpdatesScoreAndTier(t *testing.T) {
	store := storetest.New(t)
	r := registerTestRider(t, store)
	for i := 0; i < 3; i++ {
		ride := startTestRide(t, store, r.ID)
		updated, err := store.FinishRide(context.Background(), ride.ID, RideOutcome{
			EndReason: "arrived", ScoreDelta: 1, Corroborated: true,
			Progress: RideProgress{State: "verified", Corroborated: true, PointsTotal: 50, PointsMatched: 50, PointsCorroborated: 40},
		})
		require.NoError(t, err)
		assert.Equal(t, i+1, updated.Score)
		assert.Equal(t, i+1, updated.RidesTotal)
	}
	got, _ := store.GetRider(context.Background(), r.ID)
	assert.Equal(t, "trusted", got.Tier)
	assert.Equal(t, 3, got.RidesCorroborated)

	ride := startTestRide(t, store, r.ID)
	updated, err := store.FinishRide(context.Background(), ride.ID, RideOutcome{EndReason: "contradicted", ScoreDelta: -3, Rejected: true, Progress: RideProgress{State: "rejected"}})
	require.NoError(t, err)
	assert.Equal(t, 0, updated.Score)
	assert.Equal(t, "new", updated.Tier)
	assert.Equal(t, 1, updated.RidesRejected)

	// ListRides is not scoped to a rider and the table outlives the test run,
	// so assert on the newest rides rather than an exact count.
	rides, err := store.ListRides(context.Background(), "ended", 10, 0)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(rides), 4)
	assert.Equal(t, "contradicted", rides[0].EndReason, "newest first")
	assert.NotNil(t, rides[0].EndedAt)

	_, err = store.FinishRide(context.Background(), ride.ID, RideOutcome{EndReason: "arrived"})
	assert.ErrorIs(t, err, ErrRideNotFound, "already ended")
}

func TestRiderStore_ScoreClamps(t *testing.T) {
	store := storetest.New(t)
	r := registerTestRider(t, store)
	var last *Rider
	for i := 0; i < 5; i++ {
		ride := startTestRide(t, store, r.ID)
		var err error
		// Progress carries the ride's final state, which the rides_state_check
		// constraint requires to be one of the three known states.
		last, err = store.FinishRide(context.Background(), ride.ID, RideOutcome{
			EndReason: "contradicted", ScoreDelta: -3, Rejected: true,
			Progress: RideProgress{State: "rejected"},
		})
		require.NoError(t, err)
	}
	assert.Equal(t, -10, last.Score)
	assert.Equal(t, "blocked", last.Tier)
}

// riderLock serialises starts within one process, so this is the guard for a
// deployment running more than one: the database, not the handler, is what
// makes "one rider, one active ride" true.
func TestRiderStore_OneActiveRidePerRider(t *testing.T) {
	store := storetest.New(t)
	r := registerTestRider(t, store)
	first := startTestRide(t, store, r.ID)

	second := &Ride{ID: uuid.NewString(), RiderID: r.ID, TripID: "T2", StartDate: "20260902"}
	err := store.StartRide(context.Background(), second)
	require.ErrorIs(t, err, ErrActiveRideExists)

	// Ending the first frees the rider to start another.
	_, err = store.FinishRide(context.Background(), first.ID, RideOutcome{
		EndReason: "arrived", Progress: RideProgress{State: "verified"},
	})
	require.NoError(t, err)
	require.NoError(t, store.StartRide(context.Background(), second))

	// And an ended ride is no bar to the next one: the index covers only
	// active rows, so a rider's history can grow without limit.
	_, err = store.FinishRide(context.Background(), second.ID, RideOutcome{
		EndReason: "arrived", Progress: RideProgress{State: "verified"},
	})
	require.NoError(t, err)
	startTestRide(t, store, r.ID)
}

func TestRiderStore_EndAllActiveRides_AndCascade(t *testing.T) {
	store := storetest.New(t)
	// Two riders, not two rides of one: idx_rides_one_active_per_rider means a
	// rider cannot hold two active rides, and this is about ending everyone's.
	r := registerTestRider(t, store)
	r2 := registerTestRider(t, store)
	a := startTestRide(t, store, r.ID)
	b := startTestRide(t, store, r2.ID)
	// Recorded while a is still active; the cascade assertion below needs a
	// point row to exist in the first place.
	require.NoError(t, store.RecordRidePoints(context.Background(), a.ID, r.ID,
		[]RidePointRecord{{Latitude: 1, Longitude: 1, Timestamp: 1, Outcome: "matched", Corroboration: "none"}},
		RideProgress{State: "pending", PointsTotal: 1, PointsMatched: 1}))
	before, err := store.Queries().CountRidePointsForRide(context.Background(), a.ID)
	require.NoError(t, err)
	require.EqualValues(t, 1, before)

	n, err := store.EndAllActiveRides(context.Background(), "server_restart")
	require.NoError(t, err)
	assert.GreaterOrEqual(t, n, int64(2))
	ga, _ := store.Queries().GetRide(context.Background(), a.ID)
	gb, _ := store.Queries().GetRide(context.Background(), b.ID)
	assert.Equal(t, "server_restart", ga.EndReason)
	assert.Equal(t, "ended", gb.Status)
	active, err := store.ListRides(context.Background(), "active", 200, 0)
	require.NoError(t, err)
	for _, ride := range active {
		assert.NotContains(t, []string{r.ID, r2.ID}, ride.RiderID, "these riders have no active rides left")
	}

	tiers, err := store.CountRidersByTier(context.Background())
	require.NoError(t, err)
	assert.GreaterOrEqual(t, tiers["new"], 1)

	// Deleting the rider cascades to rides and points.
	_, err = store.Pool().Exec(context.Background(), "DELETE FROM riders WHERE id = $1", r.ID)
	require.NoError(t, err)
	_, err = store.Queries().GetRide(context.Background(), a.ID)
	assert.ErrorIs(t, err, pgx.ErrNoRows)
	points, err := store.Queries().CountRidePointsForRide(context.Background(), a.ID)
	require.NoError(t, err)
	assert.EqualValues(t, 0, points, "points go with the ride")
}

func TestRiderStore_DeleteRidePointsBefore(t *testing.T) {
	store := storetest.New(t)
	r := registerTestRider(t, store)
	ride := startTestRide(t, store, r.ID)
	require.NoError(t, store.RecordRidePoints(context.Background(), ride.ID, r.ID,
		[]RidePointRecord{{Latitude: 1, Longitude: 1, Timestamp: 1, Outcome: "matched", Corroboration: "none"}}, RideProgress{State: "pending", PointsTotal: 1}))

	_, err := store.DeleteRidePointsBefore(context.Background(), time.Now().Add(-time.Hour))
	require.NoError(t, err)
	n, err := store.Queries().CountRidePointsForRide(context.Background(), ride.ID)
	require.NoError(t, err)
	assert.EqualValues(t, 1, n, "a point received just now survives an hour-old cutoff")

	deleted, err := store.DeleteRidePointsBefore(context.Background(), time.Now().Add(time.Hour))
	require.NoError(t, err)
	assert.GreaterOrEqual(t, deleted, int64(1))
	n, err = store.Queries().CountRidePointsForRide(context.Background(), ride.ID)
	require.NoError(t, err)
	assert.EqualValues(t, 0, n, "a cutoff in the future prunes the point")
}

func TestRiderStore_RecordRidePointsDoesNotResurrectEndedRide(t *testing.T) {
	store := storetest.New(t)
	r := registerTestRider(t, store)
	ride := startTestRide(t, store, r.ID)

	_, err := store.FinishRide(context.Background(), ride.ID, RideOutcome{
		EndReason: "arrived", ScoreDelta: 1,
		Progress: RideProgress{State: "verified", Corroborated: true, PointsTotal: 3, PointsMatched: 3, PointsCorroborated: 2},
	})
	require.NoError(t, err)

	// A batch that was in flight when the ride ended, arriving late. Neither the
	// ride's counters nor its point history may be rewritten, and the caller is
	// told so it can answer 409 rather than reporting the batch as stored.
	err = store.RecordRidePoints(context.Background(), ride.ID, r.ID,
		[]RidePointRecord{{Latitude: 47.6, Longitude: -122.33, Timestamp: 1756800000, Outcome: "matched", Corroboration: "none"}},
		RideProgress{State: "pending", PointsTotal: 99, PointsMatched: 99})
	require.ErrorIs(t, err, ErrRideNotFound)

	got, err := store.Queries().GetRide(context.Background(), ride.ID)
	require.NoError(t, err)
	assert.Equal(t, "ended", got.Status)
	assert.Equal(t, "verified", got.State)
	assert.True(t, got.Corroborated)
	assert.EqualValues(t, 3, got.PointsTotal, "the finished ride's counters stand")
	assert.EqualValues(t, 2, got.PointsCorroborated)

	points, err := store.Queries().CountRidePointsForRide(context.Background(), ride.ID)
	require.NoError(t, err)
	assert.EqualValues(t, 0, points, "no points are appended to an ended ride")
}

// TestRiderStore_ListRidesOfAnyStatus: with no status the list is every
// ride, in progress or ended, newest first. The table outlives the test run,
// so the two rides are found among whatever else is there.
func TestRiderStore_ListRidesOfAnyStatus(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	ended := startTestRide(t, store, registerTestRider(t, store).ID)
	_, err := store.FinishRide(ctx, ended.ID, RideOutcome{EndReason: "arrived", Progress: RideProgress{State: "pending"}})
	require.NoError(t, err)
	active := startTestRide(t, store, registerTestRider(t, store).ID)

	rides, err := store.ListRides(ctx, "", 200, 0)
	require.NoError(t, err)
	at := func(id string) int {
		return slices.IndexFunc(rides, func(r Ride) bool { return r.ID == id })
	}
	require.GreaterOrEqual(t, at(ended.ID), 0, "the ended ride is listed")
	require.GreaterOrEqual(t, at(active.ID), 0, "and so is the one in progress")
	assert.Less(t, at(active.ID), at(ended.ID), "newest first")
	assert.Equal(t, "ended", rides[at(ended.ID)].Status)
	assert.Equal(t, "active", rides[at(active.ID)].Status)

	page, err := store.ListRides(ctx, "", 1, at(ended.ID))
	require.NoError(t, err)
	require.Len(t, page, 1)
	assert.Equal(t, ended.ID, page[0].ID, "the offset counts rides of every status")
}

// TestRiderStore_CountRidesByDay adds up a seeded week. The rides table
// outlives the test run, so the week is one no other test rides on, and its
// rides are cleared before and after.
func TestRiderStore_CountRidesByDay(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	clear := func() {
		_, err := store.Pool().Exec(ctx, `DELETE FROM rides WHERE start_date BETWEEN '20310301' AND '20310311'`)
		require.NoError(t, err)
	}
	clear()
	t.Cleanup(clear)

	r := registerTestRider(t, store)
	seed := func(tripID, startDate, status string, matched, total int) {
		t.Helper()
		_, err := store.Pool().Exec(ctx,
			`INSERT INTO rides (id, rider_id, trip_id, start_date, status, points_matched, points_total) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			uuid.NewString(), r.ID, tripID, startDate, status, matched, total)
		require.NoError(t, err)
	}
	seed("T1", "20310302", "ended", 50, 50) // the day before the week
	seed("T1", "20310303", "ended", 5, 6)
	seed("T1", "20310303", "ended", 3, 4) // a second rider on the same trip
	seed("T2", "20310303", "ended", 0, 2)
	seed("T9", "20310305", "ended", 7, 9)
	seed("T1", "20310309", "ended", 1, 1)
	seed("T3", "20310309", "active", 0, 0)  // a ride in progress counts too
	seed("T1", "20310310", "ended", 50, 50) // the day after

	days, err := store.CountRidesByDay(ctx, "20310303", "20310309")
	require.NoError(t, err)
	assert.Equal(t, []RideDay{
		{StartDate: "20310303", Rides: 3, Trips: 2, PointsMatched: 8, PointsTotal: 12},
		{StartDate: "20310305", Rides: 1, Trips: 1, PointsMatched: 7, PointsTotal: 9},
		{StartDate: "20310309", Rides: 2, Trips: 2, PointsMatched: 1, PointsTotal: 1},
	}, days, "oldest first, the days either side left out, a day with no ride absent")

	days, err = store.CountRidesByDay(ctx, "20310304", "20310304")
	require.NoError(t, err)
	assert.NotNil(t, days)
	assert.Empty(t, days, "a day with no ride")
}

// TestStore_RidesStartDateIndexExists guards the index CountRidesByDay reads
// its days through. Its test passes without it, since a sequential scan
// finds the same rides, so only this test notices the migration going
// missing.
func TestStore_RidesStartDateIndexExists(t *testing.T) {
	store := storetest.New(t)

	var indexDef string
	err := store.Pool().QueryRow(context.Background(),
		`SELECT indexdef FROM pg_indexes
		 WHERE schemaname = current_schema() AND tablename = 'rides' AND indexname = 'idx_rides_start_date'`,
	).Scan(&indexDef)
	require.NoError(t, err, "migrations must create idx_rides_start_date on rides")
	assert.Contains(t, indexDef, "USING btree (start_date)")
}

func TestRiderStore_SearchRideHistoryFiltersBeforePaging(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	rider := registerTestRider(t, db)
	t.Cleanup(func() {
		_, err := db.Pool().Exec(ctx, "DELETE FROM rides WHERE rider_id = $1", rider.ID)
		require.NoError(t, err)
		_, err = db.Pool().Exec(ctx, "DELETE FROM riders WHERE id = $1", rider.ID)
		require.NoError(t, err)
	})

	r1, r2 := "route_"+uuid.NewString(), "route_"+uuid.NewString()
	now := time.Now()
	add := func(routeID, endReason string, started time.Time) string {
		t.Helper()
		f := Ride{ID: uuid.NewString(), RiderID: rider.ID, TripID: "T1", StartDate: "20260902", RouteID: routeID}
		require.NoError(t, db.StartRide(ctx, &f))
		if endReason != "" {
			_, err := db.FinishRide(ctx, f.ID, RideOutcome{EndReason: endReason, Progress: RideProgress{State: "pending"}})
			require.NoError(t, err)
		}
		_, err := db.Pool().Exec(ctx, "UPDATE rides SET started_at = $1 WHERE id = $2", started, f.ID)
		require.NoError(t, err)
		return f.ID
	}
	older := add(r1, "off_route", now.Add(-5*time.Minute))
	newer := add(r1, "off_route", now.Add(-4*time.Minute))
	add(r2, "off_route", now.Add(-3*time.Minute))
	add(r1, "arrived", now.Add(-2*time.Minute))
	active := add(r1, "", now.Add(-time.Minute))

	filter := RideHistoryFilter{RouteID: r1, EndReason: "off_route", Limit: 1}
	results, err := db.SearchRideHistory(ctx, filter)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, newer, results[0].ID)
	filter.Offset = 1
	results, err = db.SearchRideHistory(ctx, filter)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, older, results[0].ID)

	results, err = db.SearchRideHistory(ctx, RideHistoryFilter{RouteID: r1, Status: "active", Limit: 10})
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, active, results[0].ID)
}
