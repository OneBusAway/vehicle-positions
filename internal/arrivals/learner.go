package arrivals

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// LearnInterval is how often the learner looks for ended trips.
const LearnInterval = 5 * time.Minute

// learnBatch is how many trips are learned from in one transaction. A server
// turned on over years of kept trails works through them this many at a time,
// so no one transaction holds them all.
const learnBatch = 50

// Learner learns from each driver trip once it has ended: it places the
// trip's trail on the schedule and adds the stretches it shows to the kept
// times. A trip is left for model.MaxTimestampSkew after it ends, the longest
// a live report may still arrive for it. A trip the schedule does not have,
// and one whose trail shows nothing, are done with all the same: the trail of
// an ended trip does not get better.
//
// It also holds the kept times to predict from (Predictor). It reads them
// when it starts, before working through any trips waiting, and again after
// each pass, so they follow what this server and any other on the same
// database have learned.
type Learner struct {
	store            Store
	index            func() *rider.Index
	maxShapeDistance float64
	every            time.Duration
	// table is nil until the kept times have first been read, and
	// predictions until then are the timetable plus the delay.
	table atomic.Pointer[Table]

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
	wg     sync.WaitGroup
}

// StartLearner starts learning from ended trips, at once and then every
// interval. It reads the schedule through index, as tracking.TripLocator
// does, so a refreshed schedule is the one trails are placed on, and takes a
// point further than maxShapeDistance metres from its trip's shape as off the
// route.
func StartLearner(store Store, index func() *rider.Index, maxShapeDistance float64, every time.Duration) *Learner {
	// A background job outlives any request, so it owns its context.
	ctx, cancel := context.WithCancel(context.Background())
	l := &Learner{
		store: store, index: index, maxShapeDistance: maxShapeDistance, every: every,
		ctx: ctx, cancel: cancel, done: make(chan struct{}),
	}
	l.wg.Go(l.run)
	return l
}

// Stop cancels a pass in flight, which then learns nothing from the trips it
// held, and waits for the learner to exit. Safe to call more than once.
func (l *Learner) Stop() {
	l.once.Do(func() {
		close(l.done)
		l.cancel()
	})
	l.wg.Wait()
}

// Predictor predicts with the kept times as last read. It takes no lock.
func (l *Learner) Predictor() tracking.ArrivalPredictor {
	return Predictor(l.table.Load)
}

func (l *Learner) run() {
	ticker := time.NewTicker(l.every)
	defer ticker.Stop()
	l.reload()
	for {
		trips, err := l.learn()
		switch {
		case errors.Is(err, context.Canceled):
			return
		case err != nil:
			// The trips are still to learn from at the next pass.
			slog.Warn("arrivals: learn from ended trips", "error", err)
		case trips > 0:
			slog.Info("arrivals: learned from ended trips", "trips", trips)
		}
		l.reload()
		select {
		case <-ticker.C:
		case <-l.done:
			return
		}
	}
}

// reload reads the kept times to predict from. When they cannot be read,
// predictions go on from the ones read last.
func (l *Learner) reload() {
	rows, err := l.store.SegmentTimes(l.ctx, time.Time{})
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			slog.Warn("arrivals: read the kept times", "error", err)
		}
		return
	}
	l.table.Store(NewTable(rows))
}

// learn learns from every trip that is ready, a batch at a time, and returns
// how many there were. With no schedule loaded it leaves them all for a pass
// that has one.
func (l *Learner) learn() (int, error) {
	ix := l.index()
	if ix == nil {
		return 0, nil
	}
	stretches := func(ended EndedTrip, trail []model.LocationPoint) []Stretch {
		trip, ok := ix.Trip(ended.GTFSTripID)
		if !ok {
			return nil
		}
		return Stretches(trip, trail, l.maxShapeDistance, ix.Timezone())
	}
	trips := 0
	for {
		taken, err := l.store.LearnEndedTrips(l.ctx, time.Now().Add(-model.MaxTimestampSkew), learnBatch, stretches)
		trips += taken
		if err != nil || taken < learnBatch {
			return trips, err
		}
	}
}
