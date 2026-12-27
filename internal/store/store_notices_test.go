package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/notices"
	. "github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
)

var noticeNow = time.Date(2026, 12, 7, 11, 20, 0, 0, time.UTC)

func noticeDraft() notices.Draft {
	end := noticeNow.Add(48 * time.Hour)
	return notices.Draft{
		Effect:      "DETOUR",
		Cause:       "CONSTRUCTION",
		Header:      "Route 2: diverted between Jogoo Road 1 and Jogoo Road 4",
		Description: "Board at Jogoo Road 1 instead.\nAllow 10 more minutes.",
		URL:         "https://example.org/detour",
		StartsAt:    noticeNow.Add(-5 * time.Hour),
		EndsAt:      &end,
		Targets:     []notices.Target{{RouteID: "R2"}, {RouteID: "R2", StopID: "S7"}, {StopID: "S2"}},
	}
}

func TestStore_Notices_RoundTrip(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearNotices(t, store)
	ctx := context.Background()

	created, err := store.CreateNotice(ctx, noticeDraft())
	require.NoError(t, err)
	assert.NotZero(t, created.ID)
	assert.Equal(t, noticeDraft(), created.Draft)
	assert.False(t, created.CreatedAt.IsZero())
	assert.Equal(t, created.CreatedAt, created.UpdatedAt)
	assert.Nil(t, created.EndedAt, "a notice not ended by hand has no ended time, not the zero time")

	open := noticeDraft()
	open.EndsAt, open.URL, open.Cause = nil, "", notices.UnknownCause
	open.StartsAt = noticeNow.Add(24 * time.Hour)
	open.Targets = []notices.Target{{}}
	untilFurtherNotice, err := store.CreateNotice(ctx, open)
	require.NoError(t, err)

	listed, err := store.ListOpenNotices(ctx, noticeNow)
	require.NoError(t, err)
	require.Len(t, listed, 2, "by start")
	assert.Equal(t, created.ID, listed[0].ID)
	assert.Equal(t, noticeDraft().Targets, listed[0].Targets, "in the order they were chosen")
	assert.WithinDuration(t, *noticeDraft().EndsAt, *listed[0].EndsAt, 0)
	assert.WithinDuration(t, created.UpdatedAt, listed[0].UpdatedAt, 0)

	assert.Equal(t, untilFurtherNotice.ID, listed[1].ID)
	assert.Nil(t, listed[1].EndsAt, "no end stays none")
	assert.Empty(t, listed[1].URL)
	assert.Equal(t, []notices.Target{{}}, listed[1].Targets, "the whole network is one target with no ids")
}

func TestStore_Notices_ListOpenLeavesOutTheEnded(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearNotices(t, store)
	ctx := context.Background()

	create := func(header string, end *time.Time) *notices.Notice {
		d := noticeDraft()
		d.Header, d.EndsAt = header, end
		n, err := store.CreateNotice(ctx, d)
		require.NoError(t, err)
		return n
	}
	endsNow := noticeNow
	endsNext := noticeNow.Add(time.Second)
	create("its end is now", &endsNow)
	create("its end is in a second", &endsNext)
	create("no end", nil)
	byHand := create("ended by hand", nil)
	_, err := store.EndNotice(ctx, byHand.ID, noticeNow.Add(-time.Minute))
	require.NoError(t, err)

	listed, err := store.ListOpenNotices(ctx, noticeNow)
	require.NoError(t, err)
	var headers []string
	for _, n := range listed {
		headers = append(headers, n.Header)
	}
	assert.ElementsMatch(t, []string{"its end is in a second", "no end"}, headers, "the end is exclusive")

	storetest.ClearNotices(t, store)
	listed, err = store.ListOpenNotices(ctx, noticeNow)
	require.NoError(t, err)
	assert.NotNil(t, listed, "no notices is an empty list")
	assert.Empty(t, listed)
}

func TestStore_Notices_Update(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearNotices(t, store)
	ctx := context.Background()
	created, err := store.CreateNotice(ctx, noticeDraft())
	require.NoError(t, err)

	d := noticeDraft()
	d.Effect, d.Header, d.EndsAt, d.URL = "NO_SERVICE", "Route 2: no service", nil, ""
	d.Targets = []notices.Target{{StopID: "S2"}, {RouteID: "R3"}}
	updated, err := store.UpdateNotice(ctx, created.ID, d, noticeNow)
	require.NoError(t, err)
	assert.Equal(t, created.ID, updated.ID)
	assert.Equal(t, d, updated.Draft)
	assert.Equal(t, created.CreatedAt, updated.CreatedAt)
	assert.True(t, updated.UpdatedAt.After(created.UpdatedAt))

	listed, err := store.ListOpenNotices(ctx, noticeNow)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.Equal(t, d.Targets, listed[0].Targets, "the targets are replaced, not added to")
	assert.Equal(t, "Route 2: no service", listed[0].Header)
	assert.Nil(t, listed[0].EndsAt)
	_, targets := storetest.CountNoticeRows(t, store)
	assert.Equal(t, 2, targets)
}

func TestStore_Notices_End(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearNotices(t, store)
	ctx := context.Background()
	created, err := store.CreateNotice(ctx, noticeDraft())
	require.NoError(t, err)

	ended, err := store.EndNotice(ctx, created.ID, noticeNow)
	require.NoError(t, err)
	require.NotNil(t, ended.EndedAt)
	assert.WithinDuration(t, noticeNow, *ended.EndedAt, 0)
	assert.Equal(t, noticeDraft(), ended.Draft, "the planned times and the targets are kept")
	assert.True(t, ended.UpdatedAt.After(created.UpdatedAt))
	assert.True(t, ended.Over(noticeNow.Add(-time.Hour)))
}

func TestStore_Notices_AnEndedNoticeIsKeptAsItWas(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearNotices(t, store)
	ctx := storetest.AsTestAdmin()

	byHand, err := store.CreateNotice(ctx, noticeDraft())
	require.NoError(t, err)
	_, err = store.EndNotice(ctx, byHand.ID, noticeNow)
	require.NoError(t, err)
	ranOut, err := store.CreateNotice(ctx, noticeDraft())
	require.NoError(t, err)
	afterItsEnd := noticeDraft().EndsAt.Add(time.Nanosecond)
	atItsEnd := *noticeDraft().EndsAt

	mark := storetest.LastAuditID(t, store)
	changed := noticeDraft()
	changed.Header = "Changed"

	_, err = store.UpdateNotice(ctx, byHand.ID, changed, noticeNow)
	assert.ErrorIs(t, err, ErrNoticeEnded)
	_, err = store.EndNotice(ctx, byHand.ID, noticeNow.Add(time.Hour))
	assert.ErrorIs(t, err, ErrNoticeEnded, "ended once")
	_, err = store.UpdateNotice(ctx, ranOut.ID, changed, atItsEnd)
	assert.ErrorIs(t, err, ErrNoticeEnded, "the end is exclusive")
	_, err = store.EndNotice(ctx, ranOut.ID, afterItsEnd)
	assert.ErrorIs(t, err, ErrNoticeEnded)

	_, err = store.UpdateNotice(ctx, ranOut.ID+1000, changed, noticeNow)
	assert.ErrorIs(t, err, ErrNoticeNotFound, "an unknown notice is not an ended one")
	_, err = store.EndNotice(ctx, ranOut.ID+1000, noticeNow)
	assert.ErrorIs(t, err, ErrNoticeNotFound)

	assert.Empty(t, storetest.AuditRowsAfter(t, store, mark), "a refused change records nothing")
	var headers []string
	rows, err := store.Pool().Query(ctx, `SELECT header FROM rider_notices ORDER BY id`)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var h string
		require.NoError(t, rows.Scan(&h))
		headers = append(headers, h)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, []string{noticeDraft().Header, noticeDraft().Header}, headers)
}

func TestStore_Notices_AuditRows(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearNotices(t, store)
	ctx := storetest.AsTestAdmin()
	mark := storetest.LastAuditID(t, store)

	d := noticeDraft()
	created, err := store.CreateNotice(ctx, d)
	require.NoError(t, err)
	_, err = store.UpdateNotice(ctx, created.ID, d, noticeNow)
	require.NoError(t, err, "saved as it was")
	d.Description, d.URL, d.EndsAt = "Board at Jogoo Road 4 instead.", "", nil
	d.Targets = []notices.Target{{}}
	_, err = store.UpdateNotice(ctx, created.ID, d, noticeNow)
	require.NoError(t, err)
	_, err = store.EndNotice(ctx, created.ID, noticeNow)
	require.NoError(t, err)

	rows := storetest.AuditRowsAfter(t, store, mark)
	require.Len(t, rows, 3, "a save that changed nothing records nothing")
	const asCreated = `{"header": "Route 2: diverted between Jogoo Road 1 and Jogoo Road 4", "effect": "DETOUR",
		"cause": "CONSTRUCTION", "description": "Board at Jogoo Road 1 instead.\nAllow 10 more minutes.",
		"url": "https://example.org/detour", "covers": "route R2, route R2 at stop S7, stop S2",
		"starts_at": "2026-12-07T06:20:00Z", "ends_at": "2026-12-09T11:20:00Z"}`
	const asEdited = `{"header": "Route 2: diverted between Jogoo Road 1 and Jogoo Road 4", "effect": "DETOUR",
		"cause": "CONSTRUCTION", "description": "Board at Jogoo Road 4 instead.", "covers": "network",
		"starts_at": "2026-12-07T06:20:00Z"}`
	const asEnded = `{"header": "Route 2: diverted between Jogoo Road 1 and Jogoo Road 4", "effect": "DETOUR",
		"cause": "CONSTRUCTION", "description": "Board at Jogoo Road 4 instead.", "covers": "network",
		"starts_at": "2026-12-07T06:20:00Z", "ended_at": "2026-12-07T11:20:00Z"}`

	for i, want := range []struct{ action, before, after string }{
		{audit.AuditCreate, "", asCreated},
		{audit.AuditUpdate, asCreated, asEdited},
		{audit.AuditEnd, asEdited, asEnded},
	} {
		row := rows[i]
		assert.Equal(t, audit.AuditNotice, row.ObjectType)
		assert.Equal(t, storetest.IDText(created.ID), row.ObjectID)
		assert.Equal(t, want.action, row.Action)
		assert.Equal(t, storetest.TestAuditActor.Email, row.ActorEmail)
		assert.Equal(t, storetest.TestAuditActor.IP, row.ActorIP)
		if want.before == "" {
			assert.Empty(t, row.Before)
		} else {
			assert.JSONEq(t, want.before, row.Before)
		}
		assert.JSONEq(t, want.after, row.After)
	}
}

// TestStore_Notices_AFailedWriteLeavesNothing checks a write that fails
// partway takes its notice, its targets and its audit row with it. Validate
// keeps a target named twice once, so the second of a pair is what fails.
func TestStore_Notices_AFailedWriteLeavesNothing(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearNotices(t, store)
	ctx := storetest.AsTestAdmin()
	twice := noticeDraft()
	twice.Targets = []notices.Target{{RouteID: "R2"}, {StopID: "S2"}, {RouteID: "R2"}}

	mark := storetest.LastAuditID(t, store)
	_, err := store.CreateNotice(ctx, twice)
	require.Error(t, err)
	n, targets := storetest.CountNoticeRows(t, store)
	assert.Zero(t, n, "no notice without its targets")
	assert.Zero(t, targets)
	assert.Empty(t, storetest.AuditRowsAfter(t, store, mark))

	created, err := store.CreateNotice(ctx, noticeDraft())
	require.NoError(t, err)
	mark = storetest.LastAuditID(t, store)
	twice.Header = "Changed"
	_, err = store.UpdateNotice(ctx, created.ID, twice, noticeNow)
	require.Error(t, err)
	listed, err := store.ListOpenNotices(ctx, noticeNow)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.Equal(t, noticeDraft().Header, listed[0].Header, "the fields are as they were")
	assert.Equal(t, noticeDraft().Targets, listed[0].Targets, "and so are the targets")
	assert.WithinDuration(t, created.UpdatedAt, listed[0].UpdatedAt, 0)
	assert.Empty(t, storetest.AuditRowsAfter(t, store, mark))
}

func TestStore_Notices_RefusesAnEndBeforeTheStart(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearNotices(t, store)
	d := noticeDraft()
	d.EndsAt = &d.StartsAt
	_, err := store.CreateNotice(context.Background(), d)
	require.Error(t, err, "the table refuses what Validate should have")
	n, _ := storetest.CountNoticeRows(t, store)
	assert.Zero(t, n)
}

func TestStore_Notices_Get(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearNotices(t, store)
	ctx := context.Background()
	created, err := store.CreateNotice(ctx, noticeDraft())
	require.NoError(t, err)

	got, err := store.GetNotice(ctx, created.ID)
	require.NoError(t, err)
	assert.Equal(t, created, got)

	_, err = store.EndNotice(ctx, created.ID, noticeNow)
	require.NoError(t, err)
	got, err = store.GetNotice(ctx, created.ID)
	require.NoError(t, err, "an ended notice is still read")
	require.NotNil(t, got.EndedAt)
	assert.Equal(t, noticeDraft().Targets, got.Targets)

	_, err = store.GetNotice(ctx, created.ID+1000)
	assert.ErrorIs(t, err, ErrNoticeNotFound)
}

func TestStore_Notices_ListEnded(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearNotices(t, store)
	ctx := context.Background()

	create := func(header string, end *time.Time) *notices.Notice {
		d := noticeDraft()
		d.Header, d.EndsAt = header, end
		d.StartsAt = noticeNow.Add(-30 * 24 * time.Hour)
		n, err := store.CreateNotice(ctx, d)
		require.NoError(t, err)
		return n
	}
	hours := func(n int) *time.Time {
		at := noticeNow.Add(time.Duration(n) * time.Hour)
		return &at
	}
	create("ran out three hours ago", hours(-3))
	create("ran out an hour ago", hours(-1))
	create("its end is now", hours(0))
	create("still running", hours(1))
	create("no end", nil)
	// Planned to run for another day, and ended two hours ago.
	byHand := create("ended by hand two hours ago", hours(24))
	_, err := store.EndNotice(ctx, byHand.ID, *hours(-2))
	require.NoError(t, err)

	headersOf := func(list []notices.Notice) []string {
		out := make([]string, 0, len(list))
		for _, n := range list {
			out = append(out, n.Header)
		}
		return out
	}
	all, err := store.ListEndedNotices(ctx, noticeNow, 10, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{"its end is now", "ran out an hour ago", "ended by hand two hours ago", "ran out three hours ago"},
		headersOf(all), "the latest to end first; one ended by hand ended then")
	assert.Len(t, all[2].Targets, 3, "each with its targets")

	page, err := store.ListEndedNotices(ctx, noticeNow, 2, 1)
	require.NoError(t, err)
	assert.Equal(t, []string{"ran out an hour ago", "ended by hand two hours ago"}, headersOf(page))

	create("20% fewer trips", hours(-5))
	bodyMatch := noticeDraft()
	bodyMatch.Header = "Westbound diversion"
	bodyMatch.Description = "Service will be running at 20% capacity"
	bodyMatch.StartsAt, bodyMatch.EndsAt = *hours(-5), hours(-2)
	_, err = store.CreateNotice(ctx, bodyMatch)
	require.NoError(t, err)
	create("200 fewer trips", hours(-1))
	create("20% fewer trips tomorrow", hours(24))

	matching, err := store.SearchEndedNotices(ctx, noticeNow, "20%", 1, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{"Westbound diversion"}, headersOf(matching))
	matching, err = store.SearchEndedNotices(ctx, noticeNow, "20%", 1, 1)
	require.NoError(t, err)
	assert.Equal(t, []string{"20% fewer trips"}, headersOf(matching))
	matching, err = store.SearchEndedNotices(ctx, noticeNow, "RUNNING AT 20%", 10, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{"Westbound diversion"}, headersOf(matching))

	storetest.ClearNotices(t, store)
	none, err := store.ListEndedNotices(ctx, noticeNow, 10, 0)
	require.NoError(t, err)
	assert.NotNil(t, none)
	assert.Empty(t, none)
}

func TestStore_Notices_LanguagesSurviveEditingAndEnding(t *testing.T) {
	st := storetest.New(t)
	storetest.ClearNotices(t, st)
	ctx := context.Background()
	draft := noticeDraft()
	draft.Language = "en"
	draft.Translations = []notices.Translation{
		{Language: "es", Header: "Desvío", Description: "Suba en la Calle Tercera."},
		{Language: "fr", Header: "Déviation", Description: "Montez à l’arrêt suivant."},
	}

	created, err := st.CreateNotice(ctx, draft)
	require.NoError(t, err)
	saved, err := st.GetNotice(ctx, created.ID)
	require.NoError(t, err)
	assert.Equal(t, draft, saved.Draft)

	draft.Translations = []notices.Translation{{Language: "es", Header: "Nuevo desvío", Description: "Use la parada siguiente."}}
	updated, err := st.UpdateNotice(ctx, created.ID, draft, noticeNow)
	require.NoError(t, err)
	assert.Equal(t, draft, updated.Draft)
	open, err := st.ListOpenNotices(ctx, noticeNow)
	require.NoError(t, err)
	require.Len(t, open, 1)
	assert.Equal(t, draft, open[0].Draft)

	ended, err := st.EndNotice(ctx, created.ID, noticeNow)
	require.NoError(t, err)
	assert.Equal(t, draft, ended.Draft)
	archive, err := st.ListEndedNotices(ctx, noticeNow, 1, 0)
	require.NoError(t, err)
	require.Len(t, archive, 1)
	assert.Equal(t, draft, archive[0].Draft)
}
