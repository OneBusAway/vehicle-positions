package reporting

import (
	"slices"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

const (
	// DefaultReportOnTimeEarly and DefaultReportOnTimeLate are the on-time
	// window: a stop passed from one minute early to five minutes late is on
	// time. They are the cut-offs the Android driver app shows its driver.
	DefaultReportOnTimeEarly = time.Minute
	DefaultReportOnTimeLate  = 5 * time.Minute

	// ReportDateLayout is the date format of the API's date parameter and the
	// page's date picker.
	ReportDateLayout = "2006-01-02"
)

// ReportSettings are the thresholds a service report judges runs by.
type ReportSettings struct {
	OnTimeEarly time.Duration
	OnTimeLate  time.Duration
	// MaxShapeDistance is the off-route distance (RIDER_MAX_SHAPE_DISTANCE)
	// tracking.TripLocator places reports with.
	MaxShapeDistance float64
}

// ServiceReport is one service day's report: for each route with service
// that day, the trips scheduled, how many ran, and how close to schedule.
type ServiceReport struct {
	Date         string        `json:"date"`
	Timezone     string        `json:"timezone"`
	OnTimeEarlyS int           `json:"on_time_early_s"`
	OnTimeLateS  int           `json:"on_time_late_s"`
	Routes       []RouteReport `json:"routes"`
	// Drivers is each driver who ran a scheduled trip that day.
	Drivers []DriverReport `json:"drivers"`

	// serviceEnds is the day's last scheduled arrival.
	serviceEnds time.Time
	// Location is the agency timezone the page shows times in.
	Location *time.Location `json:"-"`
}

// RouteReport is one route's row of a service report. The stop counts are
// over the timepoints of the trips that ran.
type RouteReport struct {
	RouteID        string       `json:"route_id"`
	ShortName      string       `json:"short_name"`
	LongName       string       `json:"long_name"`
	TripsScheduled int          `json:"trips_scheduled"`
	TripsRun       int          `json:"trips_run"`
	StopsOnTime    int          `json:"stops_on_time"`
	StopsEarly     int          `json:"stops_early"`
	StopsLate      int          `json:"stops_late"`
	StopsUnknown   int          `json:"stops_unknown"`
	OnTimePercent  *float64     `json:"on_time_percent"`
	UnknownPercent *float64     `json:"unknown_percent"`
	Trips          []TripReport `json:"trips"`
	// Gaps is the gaps between vehicles on the route's frequent service, a
	// direction at a time; empty for a route with no trip in frequencies.txt
	// and no timetable every FrequentSpacing or more often.
	Gaps []DirectionGaps `json:"gaps"`
}

// TripReport is one scheduled trip of a route, run or not. A trip run more
// than once, say by a second vehicle after a breakdown, is judged at each stop
// on the first run known to have passed it. A trip in frequencies.txt is not
// judged at all: it has Frequencies, its scheduled departure is its first
// run's and its scheduled arrival its last run's.
type TripReport struct {
	GtfsTripID          string    `json:"gtfs_trip_id"`
	Headsign            string    `json:"headsign"`
	ScheduledDeparture  time.Time `json:"scheduled_departure"`
	ScheduledArrival    time.Time `json:"scheduled_arrival"`
	Runs                []TripRun `json:"runs"`
	DepartureDeviationS *int      `json:"departure_deviation_s"`
	ArrivalDeviationS   *int      `json:"arrival_deviation_s"`
	StopsOnTime         int       `json:"stops_on_time"`
	StopsEarly          int       `json:"stops_early"`
	StopsLate           int       `json:"stops_late"`
	StopsUnknown        int       `json:"stops_unknown"`
	OnTimePercent       *float64  `json:"on_time_percent"`
	UnknownPercent      *float64  `json:"unknown_percent"`
	// Frequencies is nil for a trip run by timetable.
	Frequencies *TripFrequencies `json:"frequencies"`

	// slots are the runs a trip in frequencies.txt is scheduled to run.
	slots []runSlot
	// tallies is what each of Runs counts for its driver, in their order.
	tallies []driverCounts
	// starts is when each of the runs of a trip in frequencies.txt was
	// started, in their order and on the agency's clock.
	starts []time.Time
}

// TripFrequencies is a trip that frequencies.txt runs, by headway or at exact
// times: the windows it runs in, and how many of the runs they schedule a
// driver ran.
type TripFrequencies struct {
	Windows       []FrequencyWindow `json:"windows"`
	RunsScheduled int               `json:"runs_scheduled"`
	RunsRun       int               `json:"runs_run"`
}

// FrequencyWindow is one frequencies.txt row of a trip on the day: a run
// every HeadwayS seconds from Start up to but not including End. ExactTimes
// is set when the runs leave at those times, exact_times=1.
type FrequencyWindow struct {
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
	HeadwayS   int       `json:"headway_s"`
	ExactTimes bool      `json:"exact_times"`
}

// runSlot is one run a trip's windows schedule: when it is due to leave the
// first stop, and whether a driver ran it.
type runSlot struct {
	at  time.Time
	run bool
}

// TripRun is a driver's trip that ran a scheduled trip.
type TripRun struct {
	ID           int64  `json:"id"`
	VehicleID    string `json:"vehicle_id"`
	VehicleLabel string `json:"vehicle_label"`
	UserID       int64  `json:"user_id"`
	DriverName   string `json:"driver_name"`
	// The rest is the run judged on its own vehicle's trail, as its
	// driver's totals count it: how far from schedule it left the trip's
	// first stop and reached its last, in seconds and positive when late,
	// each nil when the run is not known to have, and the trip's
	// timepoints it is judged at. A trip run once has the trip's figures.
	// A driver's runs of one trip are judged together and the figures are
	// on their first: a later run of theirs has none. A run of a trip in
	// frequencies.txt is not judged and has none.
	DepartureDeviationS *int `json:"departure_deviation_s"`
	ArrivalDeviationS   *int `json:"arrival_deviation_s"`
	StopsOnTime         int  `json:"stops_on_time"`
	StopsEarly          int  `json:"stops_early"`
	StopsLate           int  `json:"stops_late"`
	StopsUnknown        int  `json:"stops_unknown"`
}

// buildServiceReport is a day's report from the driver trips that ran its
// scheduled trips and the trail of each, both keyed by GTFS trip id, a trip's
// trails in the order of its runs.
func buildServiceReport(ix *rider.Index, day time.Time, runs map[string][]model.TripSummary, trails map[string][][]model.LocationPoint, s ReportSettings) (*ServiceReport, error) {
	date := day.Format(model.GtfsDateLayout)
	dayStart, err := rider.ServiceDayStart(date, ix.Timezone())
	if err != nil {
		return nil, err
	}
	rep := &ServiceReport{
		Date:         day.Format(ReportDateLayout),
		Timezone:     ix.Timezone().String(),
		OnTimeEarlyS: int(s.OnTimeEarly / time.Second),
		OnTimeLateS:  int(s.OnTimeLate / time.Second),
		Routes:       make([]RouteReport, 0),
		Drivers:      make([]DriverReport, 0),
		serviceEnds:  dayStart,
		Location:     ix.Timezone(),
	}

	for _, route := range ix.Routes() {
		scheduled := ix.TripsOnRoute(route.ID, date)
		if len(scheduled) == 0 {
			continue
		}
		row := RouteReport{
			RouteID:   route.ID,
			ShortName: route.ShortName,
			LongName:  route.LongName,
			Trips:     make([]TripReport, 0, len(scheduled)),
		}
		var counts stopCounts
		for _, trip := range scheduled {
			if trip.InFrequencies() {
				tr := newFrequencyTripReport(trip, dayStart, runs[trip.ID])
				tr.setRunTallies(nil, s)
				if ends := tr.ScheduledArrival; ends.After(rep.serviceEnds) {
					rep.serviceEnds = ends
				}
				row.TripsScheduled += tr.Frequencies.RunsScheduled
				row.TripsRun += tr.Frequencies.RunsRun
				row.Trips = append(row.Trips, tr)
				continue
			}
			tr := NewTripReport(trip, dayStart, runs[trip.ID])
			if ends := tr.ScheduledArrival; ends.After(rep.serviceEnds) {
				rep.serviceEnds = ends
			}
			row.TripsScheduled++
			if len(tr.Runs) > 0 {
				row.TripsRun++
				drivers := make([]int64, 0, len(tr.Runs))
				for _, run := range tr.Runs {
					drivers = append(drivers, run.UserID)
				}
				eval, each := evaluateRuns(trip, dayStart, trails[trip.ID], drivers, s)
				tr.SetEvaluation(eval)
				tr.setRunTallies(each, s)
				counts.merge(eval.counts)
			}
			row.Trips = append(row.Trips, tr)
		}
		row.StopsOnTime, row.StopsEarly, row.StopsLate, row.StopsUnknown = counts.onTime, counts.early, counts.late, counts.unknown
		row.OnTimePercent, row.UnknownPercent = counts.onTimePercent(), counts.unknownPercent()
		row.Gaps = routeGaps(rep, scheduled, dayStart, runs, trails, s)
		rep.Routes = append(rep.Routes, row)
	}
	rep.Drivers = newDriverReports(rep.Routes)
	return rep, nil
}

func NewTripReport(trip *rider.TripInfo, dayStart time.Time, runs []model.TripSummary) TripReport {
	first, last := trip.StopTimes[0], trip.StopTimes[len(trip.StopTimes)-1]
	tr := TripReport{
		GtfsTripID:         trip.ID,
		Headsign:           trip.Headsign,
		ScheduledDeparture: dayStart.Add(first.Departure),
		ScheduledArrival:   dayStart.Add(last.Arrival),
		Runs:               make([]TripRun, 0, len(runs)),
	}
	for _, t := range runs {
		tr.Runs = append(tr.Runs, TripRun{ID: t.ID, VehicleID: t.VehicleID, VehicleLabel: t.VehicleLabel, UserID: t.UserID, DriverName: t.DriverName})
	}
	return tr
}

// newFrequencyTripReport is a trip that frequencies.txt runs, with the driver
// trips that ran it on the service day starting at dayStart. Its stop times
// are only the pattern each run follows, so no stop is judged against them,
// as the trip page and the feed's schedule deviation judge none. It counts
// the runs its windows schedule and those a driver ran.
func newFrequencyTripReport(trip *rider.TripInfo, dayStart time.Time, runs []model.TripSummary) TripReport {
	tr := NewTripReport(trip, dayStart, runs)
	rows := trip.Frequencies()
	f := &TripFrequencies{Windows: make([]FrequencyWindow, 0, len(rows))}
	for _, row := range rows {
		f.Windows = append(f.Windows, FrequencyWindow{
			Start: dayStart.Add(row.StartTime), End: dayStart.Add(row.EndTime),
			HeadwayS: int(row.Headway / time.Second), ExactTimes: row.ExactTimes,
		})
	}
	starts := make([]time.Time, 0, len(runs))
	for _, t := range runs {
		starts = append(starts, t.StartTime)
	}
	tr.starts = make([]time.Time, 0, len(starts))
	for _, start := range starts {
		tr.starts = append(tr.starts, start.In(dayStart.Location()))
	}
	slots := scheduledRuns(rows, dayStart)
	filled := fillRuns(slots, starts)
	tr.slots = make([]runSlot, 0, len(slots))
	for i, at := range slots {
		tr.slots = append(tr.slots, runSlot{at: at, run: filled[i]})
		if filled[i] {
			f.RunsRun++
		}
	}
	f.RunsScheduled = len(slots)
	tr.Frequencies = f
	if len(slots) > 0 {
		pattern := trip.StopTimes[len(trip.StopTimes)-1].Arrival - trip.StopTimes[0].Departure
		tr.ScheduledDeparture = slots[0]
		tr.ScheduledArrival = slots[len(slots)-1].Add(pattern)
	}
	return tr
}

// scheduledRuns are when the runs rows schedule on the service day starting
// at dayStart leave the first stop, in time order: one every headway from a
// row's start_time up to but not including its end_time. A row with no
// headway is one run at its start_time, as rider.TripInfo.Run reads it.
func scheduledRuns(rows []rider.Frequency, dayStart time.Time) []time.Time {
	out := make([]time.Time, 0)
	for _, row := range rows {
		if row.Headway <= 0 {
			out = append(out, dayStart.Add(row.StartTime))
			continue
		}
		for at := row.StartTime; at < row.EndTime; at += row.Headway {
			out = append(out, dayStart.Add(at))
		}
	}
	slices.SortFunc(out, time.Time.Compare)
	return out
}

// fillRuns says which of slots, the runs a trip's windows schedule in time
// order, a driver ran. Each run of starts, earliest first, fills the free slot
// nearest its start, the earlier of two as near. So a run that left late or
// early still counts in the hour it was due, two runs close together count
// twice, and a run beyond those the windows schedule fills none: a trip is
// never run more than scheduled, as a timetabled trip run twice counts once.
func fillRuns(slots, starts []time.Time) []bool {
	filled := make([]bool, len(slots))
	for _, start := range slices.SortedFunc(slices.Values(starts), time.Time.Compare) {
		best := -1
		for i, at := range slots {
			if !filled[i] && (best < 0 || at.Sub(start).Abs() < slots[best].Sub(start).Abs()) {
				best = i
			}
		}
		if best >= 0 {
			filled[best] = true
		}
	}
	return filled
}

// ScheduledBy is how many of tr's runs were due to leave the first stop by
// t: each run of a trip in frequencies.txt, or a timetabled trip once.
func (tr TripReport) ScheduledBy(t time.Time) int {
	if tr.Frequencies == nil {
		if tr.ScheduledDeparture.After(t) {
			return 0
		}
		return 1
	}
	n := 0
	for _, slot := range tr.slots {
		if !slot.at.After(t) {
			n++
		}
	}
	return n
}

// RunBy is how many of the runs ScheduledBy counts a driver has run: the
// trips run "of those due to have left by now", as the Overview's Trips today
// tile says. A trip a driver starts before it is due counts once it is due,
// so the tile never reads more trips run than scheduled.
func (tr TripReport) RunBy(t time.Time) int {
	if tr.Frequencies == nil {
		if len(tr.Runs) == 0 || tr.ScheduledDeparture.After(t) {
			return 0
		}
		return 1
	}
	n := 0
	for _, slot := range tr.slots {
		if slot.run && !slot.at.After(t) {
			n++
		}
	}
	return n
}

func (tr *TripReport) SetEvaluation(eval RunEvaluation) {
	tr.DepartureDeviationS = durationSeconds(eval.departure)
	tr.ArrivalDeviationS = durationSeconds(eval.arrival)
	tr.StopsOnTime, tr.StopsEarly, tr.StopsLate, tr.StopsUnknown = eval.counts.onTime, eval.counts.early, eval.counts.late, eval.counts.unknown
	tr.OnTimePercent, tr.UnknownPercent = eval.counts.onTimePercent(), eval.counts.unknownPercent()
}

// setRunTallies works out what each of tr's runs counts for its driver: a
// trip run, and with each, the runs judged on their own trails in the runs'
// order, how its stops and its first stop stood, which the run then says
// too. A run with no evaluation, as every run of a trip in frequencies.txt
// is, counts no stop.
func (tr *TripReport) setRunTallies(each []RunEvaluation, s ReportSettings) {
	tr.tallies = make([]driverCounts, len(tr.Runs))
	for i := range tr.Runs {
		tr.tallies[i] = driverCounts{trips: 1}
		if i < len(each) {
			tr.tallies[i] = runTally(each[i], s)
			run, counts := &tr.Runs[i], each[i].counts
			run.DepartureDeviationS, run.ArrivalDeviationS = durationSeconds(each[i].departure), durationSeconds(each[i].arrival)
			run.StopsOnTime, run.StopsEarly, run.StopsLate, run.StopsUnknown = counts.onTime, counts.early, counts.late, counts.unknown
		}
	}
}

func durationSeconds(d *time.Duration) *int {
	if d == nil {
		return nil
	}
	s := int(*d / time.Second)
	return &s
}
