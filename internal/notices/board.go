package notices

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// Selector is one informed entity of a notice, as the feed sends it: an
// agency, a route, a stop with or without an agency, or a route at a stop.
type Selector struct {
	AgencyID string
	RouteID  string
	StopID   string
}

// Posting is a notice on the board, read against the loaded schedule.
type Posting struct {
	Notice Notice
	// Selectors are the notice's targets as the feed sends them. It is empty
	// when the schedule has none of them, and the notice is then not sent: an
	// app cannot place an id it does not know.
	Selectors []Selector
	// Gone are the targets the loaded schedule does not have. They are kept
	// with the notice, and sent again if a later schedule has them.
	Gone []Target
}

// InFeed reports whether the feed sends the notice.
func (p Posting) InFeed() bool { return len(p.Selectors) > 0 }

// Snapshot is the board at one moment: every notice that has not ended, by
// start. Nothing in it is changed once it is handed out.
type Snapshot struct {
	Postings []Posting
	// Language is the schedule's language, a BCP 47 tag, or "".
	Language string
}

// Posting returns the posting of the notice with the id, and false when the
// notice is not on the board: it has ended, or there is none.
func (s *Snapshot) Posting(id int64) (Posting, bool) {
	for i := range s.Postings {
		if s.Postings[i].Notice.ID == id {
			return s.Postings[i], true
		}
	}
	return Posting{}, false
}

// Board is the notices that have not ended, kept in memory so the feed does
// not read the database on every fetch. The feed and the admin site read the
// same snapshot of it, so the site cannot say a notice is in the feed while
// the feed says otherwise.
//
// It runs nothing in the background. A snapshot is worked out again only
// after a write, a schedule reload, or the earliest end among its notices
// passing. Like the tracker it is this process's memory: a second server
// would not see the first one's writes until it restarts.
type Board struct {
	schedule func() *rider.Index

	// writing is held across a write to the database and the board, so the
	// board takes changes in the order the database did.
	writing sync.Mutex

	mu      sync.Mutex
	notices map[int64]Notice
	// snap is the last snapshot, nil when a write has made it stale. It was
	// worked out against index and holds until nextEnd, the earliest end among
	// its notices: the zero time when none of them has one.
	snap    *Snapshot
	index   *rider.Index
	nextEnd time.Time
}

// NewBoard returns a board of open, the notices that have not ended, read
// against whatever schedule returns when a snapshot is asked for.
func NewBoard(open []Notice, schedule func() *rider.Index) *Board {
	b := &Board{schedule: schedule, notices: make(map[int64]Notice, len(open))}
	for _, n := range open {
		b.notices[n.ID] = n
	}
	return b
}

// Schedule returns the schedule the board reads its notices against.
func (b *Board) Schedule() *rider.Index { return b.schedule() }

// Write runs save, which stores one change to a notice, and puts the notice
// it returns on the board. One that save ended leaves the board with the next
// snapshot, as one whose end has passed does. Nothing changes when save fails.
func (b *Board) Write(save func() (*Notice, error)) (*Notice, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	n, err := save()
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.notices[n.ID] = *n
	b.snap = nil
	return n, nil
}

// Writer is the database a notice is written to.
type Writer interface {
	CreateNotice(ctx context.Context, d Draft) (*Notice, error)
	UpdateNotice(ctx context.Context, id int64, d Draft, now time.Time) (*Notice, error)
	EndNotice(ctx context.Context, id int64, now time.Time) (*Notice, error)
}

// Publish checks d against the rules and the loaded schedule, stores it as a
// new notice and puts it on the board, so it is in the feed from the next
// fetch. A draft the rules refuse is answered with a *FieldError. The admin
// API and the admin site both publish through it.
func (b *Board) Publish(ctx context.Context, st Writer, d Draft, now time.Time) (*Notice, error) {
	d, err := Validate(d, b.schedule(), now)
	if err != nil {
		return nil, err
	}
	return b.Write(func() (*Notice, error) { return st.CreateNotice(ctx, d) })
}

// Change replaces the fields and targets of the notice with the id, as
// Publish stores a new one. The store refuses a notice that has ended.
func (b *Board) Change(ctx context.Context, st Writer, id int64, d Draft, now time.Time) (*Notice, error) {
	d, err := Validate(d, b.schedule(), now)
	if err != nil {
		return nil, err
	}
	return b.Write(func() (*Notice, error) { return st.UpdateNotice(ctx, id, d, now) })
}

// End ends the notice with the id at now and takes it off the board, so it is
// out of the feed from the next fetch.
func (b *Board) End(ctx context.Context, st Writer, id int64, now time.Time) (*Notice, error) {
	return b.Write(func() (*Notice, error) { return st.EndNotice(ctx, id, now) })
}

// Snapshot returns the board as of now.
func (b *Board) Snapshot(now time.Time) *Snapshot {
	ix := b.schedule()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.snap != nil && b.index == ix && (b.nextEnd.IsZero() || now.Before(b.nextEnd)) {
		return b.snap
	}

	snap := &Snapshot{Postings: make([]Posting, 0, len(b.notices))}
	if ix != nil {
		snap.Language = ix.Language()
	}
	b.nextEnd = time.Time{}
	for id, n := range b.notices {
		if n.Over(now) {
			// It cannot come back: an ended notice is never changed.
			delete(b.notices, id)
			continue
		}
		if n.EndsAt != nil && (b.nextEnd.IsZero() || n.EndsAt.Before(b.nextEnd)) {
			b.nextEnd = *n.EndsAt
		}
		snap.Postings = append(snap.Postings, post(n, ix))
	}
	slices.SortFunc(snap.Postings, func(a, c Posting) int {
		if d := a.Notice.StartsAt.Compare(c.Notice.StartsAt); d != 0 {
			return d
		}
		return cmp.Compare(a.Notice.ID, c.Notice.ID)
	})
	b.snap, b.index = snap, ix
	return snap
}

// post reads n's targets against the schedule ix.
func post(n Notice, ix *rider.Index) Posting {
	p := Posting{Notice: n, Selectors: make([]Selector, 0, len(n.Targets)), Gone: make([]Target, 0)}
	for _, t := range n.Targets {
		switch {
		case ix == nil:
			// With no schedule nothing can be placed, so nothing is sent.
			if !t.Network() {
				p.Gone = append(p.Gone, t)
			}
		case t.Network():
			p.Selectors = append(p.Selectors, network(ix)...)
		case checkTarget(t, ix) == nil:
			for _, target := range ExpandStationTargets(ix, []Target{t}) {
				p.Selectors = append(p.Selectors, placed(target, ix)...)
			}
		default:
			p.Gone = append(p.Gone, t)
		}
	}
	seen := make(map[Selector]bool, len(p.Selectors))
	p.Selectors = slices.DeleteFunc(p.Selectors, func(selector Selector) bool {
		duplicate := seen[selector]
		seen[selector] = true
		return duplicate
	})
	return p
}

// placed is a target the schedule has, as selectors. A stop for every route
// is named with the agency of each route that calls there: OneBusAway's
// Maglev drops an alert that names only stops when the feed is listed with
// agency-ids, and a stop named with its agency is the same stop to any other
// reader. A schedule that gives its agency no id sends the stop alone.
func placed(t Target, ix *rider.Index) []Selector {
	if t.RouteID != "" {
		return []Selector{{RouteID: t.RouteID, StopID: t.StopID}}
	}
	agencies := ix.StopAgencyIDs(t.StopID)
	if len(agencies) == 0 {
		return []Selector{{StopID: t.StopID}}
	}
	out := make([]Selector, len(agencies))
	for i, id := range agencies {
		out[i] = Selector{AgencyID: id, StopID: t.StopID}
	}
	return out
}

// network is the whole network as selectors: each agency by its id. A
// schedule with one agency may give it no id, and a selector with an empty
// agency_id matches nothing, so that network is every route instead.
func network(ix *rider.Index) []Selector {
	agencies := ix.AgencyIDs()
	if len(agencies) > 0 {
		out := make([]Selector, len(agencies))
		for i, id := range agencies {
			out[i] = Selector{AgencyID: id}
		}
		return out
	}
	routes := ix.Routes()
	out := make([]Selector, len(routes))
	for i, r := range routes {
		out[i] = Selector{RouteID: r.ID}
	}
	return out
}
