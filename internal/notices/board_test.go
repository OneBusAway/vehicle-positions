package notices

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

var boardNow = time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

// boardNotice is a notice over the fixture schedule that started an hour ago.
func boardNotice(id int64, end *time.Time, targets ...Target) Notice {
	return Notice{ID: id, Draft: Draft{
		Effect: "DETOUR", Cause: UnknownCause, Header: "Notice", Description: "Text.",
		StartsAt: boardNow.Add(-time.Hour), EndsAt: end, Targets: targets,
	}}
}

// swappable is a schedule a test can reload.
type swappable struct{ ix atomic.Pointer[rider.Index] }

func (s *swappable) Index() *rider.Index { return s.ix.Load() }

func fixtureSchedule(t *testing.T) *swappable {
	t.Helper()
	s := &swappable{}
	s.ix.Store(ridertest.PlainFixtureIndex(t))
	return s
}

// withFile is the fixture schedule with one member replaced.
func withFile(t *testing.T, name, body string) *rider.Index {
	t.Helper()
	return ridertest.FixtureIndexEdited(t, func(member string, old []byte) []byte {
		if member == name {
			return []byte(body)
		}
		return old
	})
}

func headers(snap *Snapshot) []string {
	out := make([]string, 0, len(snap.Postings))
	for _, p := range snap.Postings {
		out = append(out, p.Notice.Header)
	}
	return out
}

func TestBoard_InTheFeedFromPublishUntilTheEnd(t *testing.T) {
	end := boardNow.Add(2 * time.Hour)
	running := boardNotice(1, &end, Target{RouteID: "R1"})
	running.Header = "running"
	coming := boardNotice(2, nil, Target{StopID: "LP1"})
	coming.Header, coming.StartsAt = "coming", boardNow.Add(24*time.Hour)
	board := NewBoard([]Notice{coming, running}, fixtureSchedule(t).Index)

	snap := board.Snapshot(boardNow)
	assert.Equal(t, []string{"running", "coming"}, headers(snap), "by start; one that starts tomorrow is told today")
	for _, p := range snap.Postings {
		assert.True(t, p.InFeed())
		assert.Empty(t, p.Gone)
	}

	assert.Equal(t, []string{"running", "coming"}, headers(board.Snapshot(end.Add(-time.Nanosecond))))
	assert.Equal(t, []string{"coming"}, headers(board.Snapshot(end)), "out exactly at its end")
	assert.Equal(t, []string{"coming"}, headers(board.Snapshot(end.Add(365*24*time.Hour))), "no end runs until it is ended")
}

func TestBoard_SeededWithNoticesAlreadyOverShowsNone(t *testing.T) {
	past := boardNow.Add(-time.Minute)
	board := NewBoard([]Notice{boardNotice(1, &past, Target{})}, fixtureSchedule(t).Index)
	snap := board.Snapshot(boardNow)
	assert.NotNil(t, snap.Postings, "an empty board is an empty list")
	assert.Empty(t, snap.Postings)
}

func TestBoard_Write(t *testing.T) {
	board := NewBoard(nil, fixtureSchedule(t).Index)
	require.Empty(t, board.Snapshot(boardNow).Postings)

	first := boardNotice(1, nil, Target{RouteID: "R1"})
	got, err := board.Write(func() (*Notice, error) { return &first, nil })
	require.NoError(t, err)
	assert.Equal(t, &first, got)
	assert.Equal(t, []string{"Notice"}, headers(board.Snapshot(boardNow)), "in the feed the moment it is published")

	edited := first
	edited.Header = "Edited"
	_, err = board.Write(func() (*Notice, error) { return &edited, nil })
	require.NoError(t, err)
	assert.Equal(t, []string{"Edited"}, headers(board.Snapshot(boardNow)), "replaced, not added")

	refused := errors.New("the database is away")
	_, err = board.Write(func() (*Notice, error) { return nil, refused })
	assert.ErrorIs(t, err, refused)
	assert.Equal(t, []string{"Edited"}, headers(board.Snapshot(boardNow)), "a failed write changes nothing")

	ended := edited
	ended.EndedAt = &boardNow
	_, err = board.Write(func() (*Notice, error) { return &ended, nil })
	require.NoError(t, err)
	assert.Empty(t, board.Snapshot(boardNow.Add(-time.Hour)).Postings, "ended by hand: off at once, whatever the clock")
}

func TestBoard_SnapshotIsWorkedOutOnlyWhenSomethingChanged(t *testing.T) {
	schedule := fixtureSchedule(t)
	end := boardNow.Add(time.Hour)
	board := NewBoard([]Notice{boardNotice(1, &end, Target{}), boardNotice(2, nil, Target{})}, schedule.Index)

	first := board.Snapshot(boardNow)
	assert.Same(t, first, board.Snapshot(boardNow.Add(59*time.Minute)), "nothing changed")

	afterEnd := board.Snapshot(end)
	assert.NotSame(t, first, afterEnd, "the earliest end passed")
	assert.Len(t, afterEnd.Postings, 1)
	assert.Same(t, afterEnd, board.Snapshot(end.Add(1000*time.Hour)), "no end left to wait for")

	schedule.ix.Store(ridertest.PlainFixtureIndex(t))
	afterReload := board.Snapshot(end)
	assert.NotSame(t, afterEnd, afterReload, "the schedule was reloaded")
	assert.Same(t, afterReload, board.Snapshot(end))

	n := boardNotice(3, nil, Target{})
	_, err := board.Write(func() (*Notice, error) { return &n, nil })
	require.NoError(t, err)
	assert.NotSame(t, afterReload, board.Snapshot(end), "a notice was written")
	assert.Len(t, first.Postings, 2, "a snapshot handed out is not changed")
}

func TestBoard_Selectors(t *testing.T) {
	everyKind := boardNotice(1, nil, Target{RouteID: "R1"}, Target{StopID: "LP1"}, Target{RouteID: "R2", StopID: "LP2"})
	board := NewBoard([]Notice{everyKind, boardNotice(2, nil, Target{})}, fixtureSchedule(t).Index)
	snap := board.Snapshot(boardNow)
	require.Len(t, snap.Postings, 2)
	assert.Equal(t, []Selector{{RouteID: "R1"}, {AgencyID: "A", StopID: "LP1"}, {RouteID: "R2", StopID: "LP2"}}, snap.Postings[0].Selectors,
		"a stop for every route is named with its agency")
	assert.Equal(t, []Selector{{AgencyID: "A"}}, snap.Postings[1].Selectors, "the network is the agency")
	assert.Empty(t, snap.Language, "the fixture gives no language")
}

func TestSnapshot_Posting(t *testing.T) {
	board := NewBoard([]Notice{
		boardNotice(4, nil, Target{RouteID: "R1"}),
		boardNotice(7, nil, Target{RouteID: "R2"}),
	}, fixtureSchedule(t).Index)
	snap := board.Snapshot(boardNow)
	p, ok := snap.Posting(4)
	require.True(t, ok)
	assert.Equal(t, int64(4), p.Notice.ID)
	p7, ok := snap.Posting(7)
	require.True(t, ok)
	assert.Equal(t, int64(7), p7.Notice.ID)
	p7.Notice.Header = "mutated"
	again, ok := snap.Posting(7)
	require.True(t, ok)
	assert.NotEqual(t, "mutated", again.Notice.Header, "returned Posting keeps value semantics")
	_, ok = snap.Posting(5)
	assert.False(t, ok)
}

func BenchmarkSnapshot_Posting(b *testing.B) {
	postings := make([]Posting, 100)
	for i := range postings {
		postings[i].Notice = Notice{ID: int64(i + 1), Effect: "DETOUR", Header: "Header", Description: "Body"}
	}
	snap := Snapshot{Postings: postings}
	for b.Loop() {
		p, ok := snap.Posting(99)
		if !ok || p.Notice.ID != 99 {
			b.Fatal("unexpected posting lookup result")
		}
	}
}

func TestBoard_NetworkOfSeveralAgenciesAndOfOneWithNoID(t *testing.T) {
	schedule := &swappable{}
	schedule.ix.Store(withFile(t, "agency.txt", "agency_id,agency_name,agency_url,agency_timezone,agency_lang\n"+
		"A,Test,http://example.com,America/Los_Angeles,sw\nB,Other,http://example.com,America/Los_Angeles,en\n"))
	board := NewBoard([]Notice{boardNotice(1, nil, Target{})}, schedule.Index)
	snap := board.Snapshot(boardNow)
	require.Len(t, snap.Postings, 1)
	assert.Equal(t, []Selector{{AgencyID: "A"}, {AgencyID: "B"}}, snap.Postings[0].Selectors)
	assert.Equal(t, "sw", snap.Language)

	schedule.ix.Store(ridertest.FixtureIndexEdited(t, func(member string, old []byte) []byte {
		switch member {
		case "agency.txt":
			return []byte("agency_name,agency_url,agency_timezone\nTest,http://example.com,America/Los_Angeles\n")
		case "routes.txt":
			return []byte("route_id,route_short_name,route_long_name,route_type\nR1,1,Straight,3\nR2,2,Loop,3\n")
		}
		return old
	}))
	snap = board.Snapshot(boardNow)
	require.Len(t, snap.Postings, 1)
	assert.ElementsMatch(t, []Selector{{RouteID: "R1"}, {RouteID: "R2"}}, snap.Postings[0].Selectors,
		"an empty agency_id matches nothing, so the network is every route")
}

func TestBoard_AStopIsNamedWithEachAgencyThatCallsThere(t *testing.T) {
	schedule := fixtureSchedule(t)
	board := NewBoard([]Notice{boardNotice(1, nil, Target{StopID: "ST1"}, Target{StopID: "LP2"})}, schedule.Index)
	// The loop, route R2, calls at ST1 as route R1 does.
	const stopTimes = "trip_id,arrival_time,departure_time,stop_id,stop_sequence\n" +
		"T1,08:00:00,08:00:00,ST1,1\nT1,08:05:00,08:05:00,ST2,2\nT1,08:10:00,08:10:00,ST3,3\n" +
		"T3,25:00:00,25:00:00,ST1,1\nT3,25:10:00,25:10:00,LP2,2\nT3,25:15:00,25:15:00,LP3,3\n"
	edit := func(files map[string]string) {
		files["stop_times.txt"] = stopTimes
		schedule.ix.Store(ridertest.FixtureIndexEdited(t, func(member string, old []byte) []byte {
			if text, ok := files[member]; ok {
				return []byte(text)
			}
			return old
		}))
	}

	edit(map[string]string{
		"agency.txt": "agency_id,agency_name,agency_url,agency_timezone\n" +
			"A,Test,http://example.com,America/Los_Angeles\nB,Other,http://example.com,America/Los_Angeles\n",
		"routes.txt": "route_id,agency_id,route_short_name,route_long_name,route_type\nR1,A,1,Straight,3\nR2,B,2,Loop,3\n",
	})
	assert.Equal(t, []Selector{{AgencyID: "A", StopID: "ST1"}, {AgencyID: "B", StopID: "ST1"}, {AgencyID: "B", StopID: "LP2"}},
		board.Snapshot(boardNow).Postings[0].Selectors, "both routes call at ST1, only R2 at LP2")

	edit(map[string]string{
		"agency.txt": "agency_name,agency_url,agency_timezone\nTest,http://example.com,America/Los_Angeles\n",
		"routes.txt": "route_id,route_short_name,route_long_name,route_type\nR1,1,Straight,3\nR2,2,Loop,3\n",
	})
	assert.Equal(t, []Selector{{StopID: "ST1"}, {StopID: "LP2"}}, board.Snapshot(boardNow).Postings[0].Selectors,
		"an agency with no id cannot be named, so the stop goes alone")
}

func TestBoard_AReloadDropsATargetAndALaterOneRestoresIt(t *testing.T) {
	schedule := fixtureSchedule(t)
	board := NewBoard([]Notice{
		boardNotice(1, nil, Target{RouteID: "R2"}, Target{RouteID: "R1"}, Target{RouteID: "R2", StopID: "LP2"}),
		boardNotice(2, nil, Target{StopID: "LP3"}),
	}, schedule.Index)
	require.True(t, board.Snapshot(boardNow).Postings[1].InFeed())

	// In the new schedule route R2's one trip calls nowhere, so the index has
	// neither the route nor its stops.
	schedule.ix.Store(withFile(t, "stop_times.txt", "trip_id,arrival_time,departure_time,stop_id,stop_sequence\n"+
		"T1,08:00:00,08:00:00,ST1,1\nT1,08:05:00,08:05:00,ST2,2\nT1,08:10:00,08:10:00,ST3,3\n"))
	snap := board.Snapshot(boardNow)
	require.Len(t, snap.Postings, 2, "a notice is kept on the board with its targets gone")
	assert.Equal(t, []Selector{{RouteID: "R1"}}, snap.Postings[0].Selectors)
	assert.Equal(t, []Target{{RouteID: "R2"}, {RouteID: "R2", StopID: "LP2"}}, snap.Postings[0].Gone)
	assert.True(t, snap.Postings[0].InFeed(), "sent for what is left")
	assert.False(t, snap.Postings[1].InFeed(), "nothing left to send it for")
	assert.NotNil(t, snap.Postings[1].Selectors)
	assert.Equal(t, []Target{{StopID: "LP3"}}, snap.Postings[1].Gone)

	schedule.ix.Store(ridertest.PlainFixtureIndex(t))
	snap = board.Snapshot(boardNow)
	assert.Len(t, snap.Postings[0].Selectors, 3)
	assert.Empty(t, snap.Postings[0].Gone)
	assert.True(t, snap.Postings[1].InFeed(), "the route came back, and so did the notice")
}

func TestBoard_RouteAtAStopItNoLongerCallsAt(t *testing.T) {
	schedule := fixtureSchedule(t)
	board := NewBoard([]Notice{boardNotice(1, nil, Target{RouteID: "R1", StopID: "ST2"})}, schedule.Index)
	require.True(t, board.Snapshot(boardNow).Postings[0].InFeed())

	// T4 already skips ST2; now every R1 trip does, and the loop calls there.
	schedule.ix.Store(withFile(t, "stop_times.txt", "trip_id,arrival_time,departure_time,stop_id,stop_sequence\n"+
		"T1,08:00:00,08:00:00,ST1,1\nT1,08:10:00,08:10:00,ST3,2\n"+
		"T3,25:00:00,25:00:00,LP1,1\nT3,25:10:00,25:10:00,ST2,2\nT3,25:15:00,25:15:00,LP3,3\n"))
	p := board.Snapshot(boardNow).Postings[0]
	assert.False(t, p.InFeed())
	assert.Equal(t, []Target{{RouteID: "R1", StopID: "ST2"}}, p.Gone)
}

// TestBoard_ConcurrentWritesAndReads is for the race detector: writes are
// taken one at a time, and a snapshot can be read during any of them.
func TestBoard_ConcurrentWritesAndReads(t *testing.T) {
	board := NewBoard(nil, fixtureSchedule(t).Index)
	var wg sync.WaitGroup
	var saving atomic.Int32
	for i := range 20 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			n := boardNotice(int64(i), nil, Target{})
			_, err := board.Write(func() (*Notice, error) {
				assert.Equal(t, int32(1), saving.Add(1), "one write at a time")
				defer saving.Add(-1)
				return &n, nil
			})
			assert.NoError(t, err)
		}()
		go func() {
			defer wg.Done()
			board.Snapshot(boardNow.Add(time.Duration(i) * time.Second))
		}()
	}
	wg.Wait()
	assert.Len(t, board.Snapshot(boardNow).Postings, 20)
}

// memoryWriter is a Writer that keeps what it is given and numbers it.
type memoryWriter struct {
	saved map[int64]Notice
	err   error
}

func (m *memoryWriter) CreateNotice(_ context.Context, d Draft) (*Notice, error) {
	if m.err != nil {
		return nil, m.err
	}
	n := Notice{ID: int64(len(m.saved) + 1), Draft: d}
	m.saved[n.ID] = n
	return &n, nil
}

func (m *memoryWriter) UpdateNotice(_ context.Context, id int64, d Draft, _ time.Time) (*Notice, error) {
	if m.err != nil {
		return nil, m.err
	}
	n := m.saved[id]
	n.Draft = d
	m.saved[id] = n
	return &n, nil
}

func (m *memoryWriter) EndNotice(_ context.Context, id int64, now time.Time) (*Notice, error) {
	if m.err != nil {
		return nil, m.err
	}
	n := m.saved[id]
	n.EndedAt = &now
	m.saved[id] = n
	return &n, nil
}

func TestBoard_PublishChangeEnd(t *testing.T) {
	ctx := context.Background()
	st := &memoryWriter{saved: map[int64]Notice{}}
	board := NewBoard(nil, fixtureSchedule(t).Index)

	d := boardNotice(0, nil, Target{RouteID: "R1"}, Target{RouteID: "R1"}).Draft
	d.Header = "  Route 1: diverted  "
	published, err := board.Publish(ctx, st, d, boardNow)
	require.NoError(t, err)
	assert.Equal(t, "Route 1: diverted", published.Header, "stored as Validate returns it")
	assert.Equal(t, []Target{{RouteID: "R1"}}, st.saved[published.ID].Targets)
	assert.Equal(t, []string{"Route 1: diverted"}, headers(board.Snapshot(boardNow)), "in the feed at once")

	d.Header = "Route 1: no service"
	changed, err := board.Change(ctx, st, published.ID, d, boardNow)
	require.NoError(t, err)
	assert.Equal(t, published.ID, changed.ID)
	assert.Equal(t, []string{"Route 1: no service"}, headers(board.Snapshot(boardNow)))

	_, err = board.End(ctx, st, published.ID, boardNow)
	require.NoError(t, err)
	assert.Empty(t, board.Snapshot(boardNow).Postings, "out of the feed at once")
	require.NotNil(t, st.saved[published.ID].EndedAt)
}

func TestBoard_ARefusedWriteReachesNeitherTheStoreNorTheBoard(t *testing.T) {
	ctx := context.Background()
	st := &memoryWriter{saved: map[int64]Notice{}}
	board := NewBoard(nil, fixtureSchedule(t).Index)
	good := boardNotice(0, nil, Target{RouteID: "R1"}).Draft
	published, err := board.Publish(ctx, st, good, boardNow)
	require.NoError(t, err)

	bad := good
	bad.Targets = []Target{{RouteID: "R9"}}
	var fe *FieldError
	_, err = board.Publish(ctx, st, bad, boardNow)
	require.ErrorAs(t, err, &fe, "checked against the loaded schedule")
	assert.Equal(t, "targets", fe.Field)
	_, err = board.Change(ctx, st, published.ID, bad, boardNow)
	require.ErrorAs(t, err, &fe)
	assert.Len(t, st.saved, 1)
	assert.Equal(t, good.Targets, st.saved[published.ID].Targets)

	st.err = errors.New("the database is away")
	_, err = board.Publish(ctx, st, good, boardNow)
	assert.ErrorIs(t, err, st.err)
	_, err = board.End(ctx, st, published.ID, boardNow)
	assert.ErrorIs(t, err, st.err)
	assert.Len(t, board.Snapshot(boardNow).Postings, 1, "the board is as the database left it")
}

func TestBoard_WithNoScheduleNothingIsSentAndNothingIsLost(t *testing.T) {
	schedule := fixtureSchedule(t)
	board := NewBoard([]Notice{boardNotice(1, nil, Target{}), boardNotice(2, nil, Target{RouteID: "R1"}, Target{StopID: "ST1"})}, schedule.Index)
	loaded := schedule.ix.Swap(nil)

	snap := board.Snapshot(boardNow)
	require.Len(t, snap.Postings, 2, "still on the board")
	assert.Empty(t, snap.Language)
	for _, p := range snap.Postings {
		assert.False(t, p.InFeed())
	}
	assert.Empty(t, snap.Postings[0].Gone, "the network names nothing the schedule could lack")
	assert.Equal(t, []Target{{RouteID: "R1"}, {StopID: "ST1"}}, snap.Postings[1].Gone)

	schedule.ix.Store(loaded)
	for _, p := range board.Snapshot(boardNow).Postings {
		assert.True(t, p.InFeed(), "sent again once a schedule is loaded")
	}
}

// TestBoard_EachNoticeLeavesAtItsOwnEnd: the snapshot is worked out again
// when the earliest end passes, whichever notice was put on the board first.
func TestBoard_EachNoticeLeavesAtItsOwnEnd(t *testing.T) {
	sooner, later := boardNow.Add(time.Hour), boardNow.Add(3*time.Hour)
	for name, open := range map[string][]Notice{
		"the later end first":  {boardNotice(1, &later, Target{}), boardNotice(2, &sooner, Target{})},
		"the sooner end first": {boardNotice(2, &sooner, Target{}), boardNotice(1, &later, Target{})},
	} {
		t.Run(name, func(t *testing.T) {
			board := NewBoard(open, fixtureSchedule(t).Index)
			require.Len(t, board.Snapshot(boardNow).Postings, 2)
			require.Len(t, board.Snapshot(sooner.Add(-time.Second)).Postings, 2)

			after := board.Snapshot(sooner).Postings
			require.Len(t, after, 1, "an end is exclusive")
			assert.Equal(t, int64(1), after[0].Notice.ID)
			assert.Empty(t, board.Snapshot(later).Postings)
		})
	}
}
