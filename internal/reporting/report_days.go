package reporting

import (
	"cmp"
	"math"
	"slices"
	"time"
)

// dayTotalsVersion is the shape of the totals NewDayTotals adds up. A kept
// day of another version is worked out again and replaced, as one judged by
// another on-time window is; a day kept before the totals had a version reads
// as 0. Raise it whenever what the totals count changes.
//
// 1: a trip in frequencies.txt counts the runs its windows schedule, by the
// hour each is due, and none of its stops is judged.
// 2: the gaps between vehicles on a route's frequencies.txt trips, by
// direction and hour, and the day's gaps by tenths of their scheduled gap.
// 3: a run whose trail ends short of a stop passed it no later than its
// trip's scheduled run time and passingLateGrace after its last fix, so a
// trip a driver forgot to end no longer leaves the stop's gaps unknown for
// the rest of the day.
// 4: the gaps are also measured where a route's timetable runs every
// FrequentSpacing or more often at a stop.
// 5: each driver's runs, by route and by the hour their trips leave in.
// 6: a driver's runs of one trip are one trip run, a run that placed no fix
// does not share a trip, and a shared trip is cut on every stop passed.
// 7: drop-off-only visits do not count toward scheduled or measured gaps.
const dayTotalsVersion = 7

// DayTotals is one service day as the Analytics page adds it up over a
// period: each route's counts by the hour its trips leave in, and when the
// trips that ran reached their last stop. A day older than yesterday is kept
// in the database in this form, so a period's past days are read rather than
// worked out again from every trail.
type DayTotals struct {
	// Date is the service date, YYYY-MM-DD.
	Date    string           `json:"-"`
	Version int              `json:"version"`
	Routes  []RouteDayTotals `json:"routes"`
	// Arrivals counts the trips that ran by the whole minute, early (below
	// zero) or late, they reached their last stop in.
	Arrivals []ArrivalMinute `json:"arrivals"`
	// ArrivalsLeftOut is the trips that ran but have no report at their last
	// stop.
	ArrivalsLeftOut int `json:"arrivals_left_out"`
	// GapRatios counts the gaps judged between vehicles by which tenth of
	// their scheduled gap each was, listing only the tenths with any.
	GapRatios []GapRatioCount `json:"gap_ratios"`
	// Drivers is each driver who ran a scheduled trip on the day, by user
	// id. A driver is kept by id alone: the name is read from the account
	// when a page is built, so a renamed driver has one name everywhere.
	Drivers []DriverDayTotals `json:"drivers"`
}

// DriverDayTotals is one driver's runs on the day, a route at a time in the
// day's order of routes.
type DriverDayTotals struct {
	UserID int64                  `json:"user_id"`
	Routes []DriverRouteDayTotals `json:"routes"`
}

// DriverRouteDayTotals is a driver's runs on one route, by hour.
type DriverRouteDayTotals struct {
	RouteID string             `json:"route_id"`
	Hours   []DriverHourTotals `json:"hours"`
}

// DriverHourTotals is a driver's runs on a route in one hour of the service
// day: the hour a timetabled trip is scheduled to leave in, the one the
// route's HourTotals counts it in, so a driver is set beside the others who
// ran the route's trips of that hour; and for a run of a trip in
// frequencies.txt, which has no stop judged, the hour the driver started it.
type DriverHourTotals struct {
	Hour  int `json:"hour"`
	Trips int `json:"trips"`
	// Timetabled is the trips of Trips that are in the timetable. Only
	// they are set beside the other drivers'.
	Timetabled int `json:"timetabled"`
	OnTime     int `json:"on_time"`
	Early      int `json:"early"`
	Late       int `json:"late"`
	Unknown    int `json:"unknown"`
	// The first-stop counts are the runs known to have left their first
	// stop, by how they left it.
	FirstOnTime int `json:"first_on_time"`
	FirstEarly  int `json:"first_early"`
	FirstLate   int `json:"first_late"`
}

// StoredServiceDay is one row of service_day_totals: a day's totals and the
// on-time window they were judged by.
type StoredServiceDay struct {
	// Date is the service date, midnight UTC.
	Date        time.Time
	OnTimeEarly time.Duration
	OnTimeLate  time.Duration
	Totals      DayTotals
}

// RouteDayTotals is one route with service on the day, in the schedule's
// order, named as the day's report named it.
type RouteDayTotals struct {
	RouteID   string       `json:"route_id"`
	ShortName string       `json:"short_name"`
	LongName  string       `json:"long_name"`
	Hours     []HourTotals `json:"hours"`
	// Gaps is the gaps between vehicles on the route's frequent service, a
	// direction at a time, as the day's report gives them.
	Gaps []DirectionGapTotals `json:"gaps"`
}

// HourTotals is a route's trips that leave in one hour of the service day,
// which can pass 23 for a trip after midnight. A trip in frequencies.txt is
// counted once for each of its runs, in the hour the run is due to leave.
type HourTotals struct {
	Hour      int `json:"hour"`
	Scheduled int `json:"scheduled"`
	Run       int `json:"run"`
	OnTime    int `json:"on_time"`
	Early     int `json:"early"`
	Late      int `json:"late"`
	Unknown   int `json:"unknown"`
}

// DirectionGapTotals is one direction of a route's frequent service, its
// gaps by the hour the later vehicle passed in.
type DirectionGapTotals struct {
	DirectionID *int            `json:"direction_id"`
	Headsign    string          `json:"headsign"`
	Hours       []GapHourTotals `json:"hours"`
}

// GapHourTotals is a direction's gaps whose later vehicle passed in one hour
// of the service day, which can pass 23 after midnight.
type GapHourTotals struct {
	Hour int `json:"hour"`
	GapCounts
}

// GapRatioCount is the gaps judged in one tenth of their scheduled gap, the
// last, GapRatioTop, holding 300% and over.
type GapRatioCount struct {
	Tenth int `json:"tenth"`
	Gaps  int `json:"gaps"`
}

// ArrivalMinute is the trips that reached their last stop in one minute
// early or late, sorted by the on-time window the day was judged by.
type ArrivalMinute struct {
	Minute int `json:"minute"`
	OnTime int `json:"on_time"`
	Early  int `json:"early"`
	Late   int `json:"late"`
}

func (h HourTotals) counts() ReportCounts {
	return ReportCounts{Scheduled: h.Scheduled, Run: h.Run, OnTime: h.OnTime, Early: h.Early, Late: h.Late, Unknown: h.Unknown}
}

func (r RouteDayTotals) counts() ReportCounts {
	var c ReportCounts
	for _, h := range r.Hours {
		c.Add(h.counts())
	}
	return c
}

func (d DayTotals) counts() ReportCounts {
	var c ReportCounts
	for _, r := range d.Routes {
		c.Add(r.counts())
	}
	return c
}

// NewDayTotals adds up rep, a day's service report worked out under s.
func NewDayTotals(rep *ServiceReport, s ReportSettings) DayTotals {
	day := DayTotals{
		Date:      rep.Date,
		Version:   dayTotalsVersion,
		Routes:    make([]RouteDayTotals, 0, len(rep.Routes)),
		Arrivals:  make([]ArrivalMinute, 0),
		GapRatios: make([]GapRatioCount, 0),
		Drivers:   newDriverDayTotals(rep),
	}
	arrivals := make(map[int]*ArrivalMinute)
	var ratios [GapRatioTop + 1]int
	for _, route := range rep.Routes {
		hours := make(map[int]*HourTotals)
		inHour := func(at time.Time) *HourTotals {
			hour := serviceHour(rep, at)
			h, ok := hours[hour]
			if !ok {
				h = &HourTotals{Hour: hour}
				hours[hour] = h
			}
			return h
		}
		for _, trip := range route.Trips {
			if trip.Frequencies != nil {
				for _, slot := range trip.slots {
					h := inHour(slot.at)
					h.Scheduled++
					if slot.run {
						h.Run++
					}
				}
				continue
			}
			h := inHour(trip.ScheduledDeparture)
			h.Scheduled++
			// Only a trip that ran has stops judged, so these add nothing for
			// the others.
			h.OnTime += trip.StopsOnTime
			h.Early += trip.StopsEarly
			h.Late += trip.StopsLate
			h.Unknown += trip.StopsUnknown
			if len(trip.Runs) == 0 {
				continue
			}
			h.Run++
			if trip.ArrivalDeviationS == nil {
				day.ArrivalsLeftOut++
				continue
			}
			d := time.Duration(*trip.ArrivalDeviationS) * time.Second
			minute := int(math.Floor(d.Minutes()))
			a, ok := arrivals[minute]
			if !ok {
				a = &ArrivalMinute{Minute: minute}
				arrivals[minute] = a
			}
			switch s.Verdict(d) {
			case stopEarly:
				a.Early++
			case stopLate:
				a.Late++
			default:
				a.OnTime++
			}
		}
		totals := RouteDayTotals{
			RouteID: route.RouteID, ShortName: route.ShortName, LongName: route.LongName,
			Hours: make([]HourTotals, 0, len(hours)), Gaps: make([]DirectionGapTotals, 0, len(route.Gaps)),
		}
		for _, h := range hours {
			totals.Hours = append(totals.Hours, *h)
		}
		slices.SortFunc(totals.Hours, func(a, b HourTotals) int { return cmp.Compare(a.Hour, b.Hour) })
		for _, d := range route.Gaps {
			totals.Gaps = append(totals.Gaps, DirectionGapTotals{DirectionID: d.DirectionID, Headsign: d.Headsign, Hours: d.Hours})
			for tenth, n := range d.ratios {
				ratios[tenth] += n
			}
		}
		day.Routes = append(day.Routes, totals)
	}
	for tenth, n := range ratios {
		if n > 0 {
			day.GapRatios = append(day.GapRatios, GapRatioCount{Tenth: tenth, Gaps: n})
		}
	}
	for _, a := range arrivals {
		day.Arrivals = append(day.Arrivals, *a)
	}
	slices.SortFunc(day.Arrivals, func(a, b ArrivalMinute) int { return cmp.Compare(a.Minute, b.Minute) })
	return day
}
