package reporting

import (
	"cmp"
	"context"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The rules a driver is set beside the other drivers by. They are a
// judgement, not a standard: no source gives a number for transit.
const (
	// DriverCompareMinTrips and DriverCompareMinStops are the least a driver
	// needs before a difference is shown, since one bad trip in five moves
	// a share by 20 points. The other drivers need the stops too.
	DriverCompareMinTrips = 10
	DriverCompareMinStops = 50
	// A driver is marked when DriverMarkBelowPoints or more below the
	// others over DriverMarkMinTrips trips or more, where a difference that
	// size is a little over what chance gives.
	DriverMarkBelowPoints = 10
	DriverMarkMinTrips    = 30
)

// What a DriverComparison found.
const (
	// DriverCompared: the difference is shown.
	DriverCompared = "compared"
	// DriverTooFewTrips: the driver is under the minimum to compare.
	DriverTooFewTrips = "too_few_trips"
	// DriverTooFewOthers: the other drivers are under it.
	DriverTooFewOthers = "too_few_others"
	// DriverNoOthers: no other driver has a judged stop on any route and
	// hour the driver has one on.
	DriverNoOthers = "no_other_driver"
	// DriverNothingJudged: the driver has no stop judged, as one who ran
	// only trips in frequencies.txt has none.
	DriverNothingJudged = "nothing_judged"
)

// DriverComparison sets a driver's on-time share beside the other drivers'
// on the same routes in the same hours of the day over the period. The
// driver is left out of what they are set beside: with them in, one who
// runs half a route's trips is pulled halfway to their own figure, and one
// alone on a route reads as level with it. Only the stops on a route and
// hour where another driver has judged stops too are compared, and the
// others' share is weighted by where the driver's own stops were, so a
// driver on a hard route at a hard hour is set beside others who had the
// same. The direction and the day of the week are not part of it.
type DriverComparison struct {
	Status string `json:"status"`
	// Trips and Stops are the driver's timetabled trips and stops known to
	// be on time, early or late on the routes and hours compared, and
	// OthersStops the other drivers' stops there.
	Trips       int `json:"trips"`
	Stops       int `json:"stops"`
	OthersStops int `json:"others_stops"`
	// The shares are of the stops compared, to one decimal place, and the
	// difference the driver's less the others', in points. All three are
	// nil unless Status is DriverCompared.
	OnTimePercent       *float64 `json:"on_time_percent"`
	OthersOnTimePercent *float64 `json:"others_on_time_percent"`
	DifferencePoints    *float64 `json:"difference_points"`
	// Marked is a driver well below the others over enough trips to say so.
	// A driver above them is never marked.
	Marked bool `json:"marked"`
}

// DriverPeriod is one driver over the days of a period: the trips they ran
// and how their own vehicle kept to the timetable, as a day's DriverReport
// counts them, in all, on each route they drove and on each day.
type DriverPeriod struct {
	UserID int64 `json:"user_id"`
	// DriverName is the name the driver's account has now, or "Driver" and
	// the user id when the account is gone.
	DriverName       string `json:"driver_name"`
	TripsRun         int    `json:"trips_run"`
	StopsOnTime      int    `json:"stops_on_time"`
	StopsEarly       int    `json:"stops_early"`
	StopsLate        int    `json:"stops_late"`
	StopsUnknown     int    `json:"stops_unknown"`
	FirstStopsOnTime int    `json:"first_stops_on_time"`
	FirstStopsEarly  int    `json:"first_stops_early"`
	FirstStopsLate   int    `json:"first_stops_late"`
	// The on-time, early and late percentages are of the stops with a known
	// time and the unknown one of every judged stop, each to one decimal
	// place and nil when there is nothing to take it of.
	OnTimePercent  *float64 `json:"on_time_percent"`
	EarlyPercent   *float64 `json:"early_percent"`
	LatePercent    *float64 `json:"late_percent"`
	UnknownPercent *float64 `json:"unknown_percent"`
	// Comparison is the driver against the other drivers on their routes.
	Comparison DriverComparison `json:"comparison"`
	// Routes is the routes the driver ran a trip of, in the order of the
	// newest day's routes and then those only older days have.
	Routes []DriverRoutePeriod `json:"routes"`
	// Days is every day of the period, oldest first, the driver's or not.
	Days []DriverDayPeriod `json:"days"`
}

// DriverRoutePeriod is a driver's runs on one route over the period, the
// route named as the newest day that has it named it.
type DriverRoutePeriod struct {
	RouteID          string   `json:"route_id"`
	ShortName        string   `json:"short_name"`
	LongName         string   `json:"long_name"`
	TripsRun         int      `json:"trips_run"`
	StopsOnTime      int      `json:"stops_on_time"`
	StopsEarly       int      `json:"stops_early"`
	StopsLate        int      `json:"stops_late"`
	StopsUnknown     int      `json:"stops_unknown"`
	FirstStopsOnTime int      `json:"first_stops_on_time"`
	FirstStopsEarly  int      `json:"first_stops_early"`
	FirstStopsLate   int      `json:"first_stops_late"`
	OnTimePercent    *float64 `json:"on_time_percent"`
	// Comparison is the driver against the other drivers on this route.
	Comparison DriverComparison `json:"comparison"`
}

// DriverDayPeriod is a driver's runs on one day of the period.
type DriverDayPeriod struct {
	// Date is the service date, YYYY-MM-DD.
	Date          string   `json:"date"`
	TripsRun      int      `json:"trips_run"`
	StopsOnTime   int      `json:"stops_on_time"`
	StopsEarly    int      `json:"stops_early"`
	StopsLate     int      `json:"stops_late"`
	StopsUnknown  int      `json:"stops_unknown"`
	OnTimePercent *float64 `json:"on_time_percent"`
	// OthersOnTimePercent is the share the other drivers kept to over the
	// period on the routes and hours the driver's stops were on this day.
	// It is nil on a day with no stop to compare and for a driver whose
	// Comparison shows no difference.
	OthersOnTimePercent *float64 `json:"others_on_time_percent"`
}

func (h DriverHourTotals) counts() driverCounts {
	return driverCounts{
		trips: h.Trips, timetabled: h.Timetabled,
		stops: stopCounts{onTime: h.OnTime, early: h.Early, late: h.Late, unknown: h.Unknown},
		first: stopCounts{onTime: h.FirstOnTime, early: h.FirstEarly, late: h.FirstLate},
	}
}

// judged is the stops known to be on time, early or late.
func (c stopCounts) judged() int { return c.onTime + c.early + c.late }

// periodRoute is a route of a period, named as the newest day that has it
// named it.
type periodRoute struct {
	id, shortName, longName string
}

// periodRoutes lists the routes of days in the newest day's order, then
// those only older days have.
func periodRoutes(days []DayTotals) []periodRoute {
	seen := make(map[string]bool)
	routes := make([]periodRoute, 0)
	for i := len(days) - 1; i >= 0; i-- {
		for _, route := range days[i].Routes {
			if !seen[route.RouteID] {
				seen[route.RouteID] = true
				routes = append(routes, periodRoute{id: route.RouteID, shortName: route.ShortName, longName: route.LongName})
			}
		}
	}
	return routes
}

// driverCell is a route in one hour of the service day.
type driverCell struct {
	routeID string
	hour    int
}

type driverCells map[driverCell]*driverCounts

func (cells driverCells) add(cell driverCell, c driverCounts) {
	if cells[cell] == nil {
		cells[cell] = &driverCounts{}
	}
	cells[cell].merge(c)
}

func (cells driverCells) sum() driverCounts {
	var all driverCounts
	for _, c := range cells {
		all.merge(*c)
	}
	return all
}

// onRoute is the cells of one route.
func (cells driverCells) onRoute(routeID string) driverCells {
	route := make(driverCells)
	for cell, c := range cells {
		if cell.routeID == routeID {
			route[cell] = c
		}
	}
	return route
}

// weighed is a driver's stops set beside the other drivers'.
type weighed struct {
	// judged is every stop of the driver's known to be on time, early or
	// late; the rest are of the routes and hours compared.
	judged                           int
	trips, stops, onTime, otherStops int
	// expected is the on-time stops the driver would have at the others'
	// share on each route and hour.
	expected float64
}

// weigh sets own, a driver's counts by route and hour, beside others, what
// the other drivers count on each over the period. The cells are taken in
// order, so the same days always add up to the same share.
func weigh(own driverCells, others map[driverCell]stopCounts) weighed {
	cells := slices.SortedFunc(maps.Keys(own), func(a, b driverCell) int {
		return cmp.Or(cmp.Compare(a.routeID, b.routeID), cmp.Compare(a.hour, b.hour))
	})
	var w weighed
	for _, cell := range cells {
		mine, theirs := own[cell], others[cell]
		w.judged += mine.stops.judged()
		if mine.stops.judged() == 0 || theirs.judged() == 0 {
			continue
		}
		w.trips += mine.timetabled
		w.stops += mine.stops.judged()
		w.onTime += mine.stops.onTime
		w.otherStops += theirs.judged()
		w.expected += float64(mine.stops.judged()) * float64(theirs.onTime) / float64(theirs.judged())
	}
	return w
}

// othersPercent is the others' share, to one decimal place.
func (w weighed) othersPercent() *float64 {
	if w.stops == 0 {
		return nil
	}
	p := math.Round(1000*w.expected/float64(w.stops)) / 10
	return &p
}

// compareDriver is the comparison of own, a driver's counts by route and
// hour, with others.
func compareDriver(own driverCells, others map[driverCell]stopCounts) DriverComparison {
	w := weigh(own, others)
	c := DriverComparison{Trips: w.trips, Stops: w.stops, OthersStops: w.otherStops}
	switch {
	case w.judged == 0:
		c.Status = DriverNothingJudged
	case w.stops == 0:
		c.Status = DriverNoOthers
	case w.trips < DriverCompareMinTrips || w.stops < DriverCompareMinStops:
		c.Status = DriverTooFewTrips
	case w.otherStops < DriverCompareMinStops:
		c.Status = DriverTooFewOthers
	default:
		c.Status = DriverCompared
		c.OnTimePercent, c.OthersOnTimePercent = percent(w.onTime, w.stops), w.othersPercent()
		// From the shares as shown, so the three figures agree.
		difference := math.Round(10*(*c.OnTimePercent-*c.OthersOnTimePercent)) / 10
		c.DifferencePoints = &difference
		c.Marked = difference <= -DriverMarkBelowPoints && w.trips >= DriverMarkMinTrips
	}
	return c
}

// NewDriverPeriods adds each driver of days, a period's days oldest first,
// up over them, and sets each beside the others. names is the drivers'
// names by user id. The drivers are in the order of their names, two of one
// name by user id.
func NewDriverPeriods(days []DayTotals, names map[int64]string) []DriverPeriod {
	type driverSums struct {
		period driverCells
		byDay  []driverCells
	}
	sums := make(map[int64]*driverSums)
	everyone := make(map[driverCell]stopCounts)
	for i, day := range days {
		for _, d := range day.Drivers {
			s, ok := sums[d.UserID]
			if !ok {
				s = &driverSums{period: make(driverCells), byDay: make([]driverCells, len(days))}
				sums[d.UserID] = s
			}
			if s.byDay[i] == nil {
				s.byDay[i] = make(driverCells)
			}
			for _, route := range d.Routes {
				for _, h := range route.Hours {
					cell, c := driverCell{routeID: route.RouteID, hour: h.Hour}, h.counts()
					s.period.add(cell, c)
					s.byDay[i].add(cell, c)
					all := everyone[cell]
					all.merge(c.stops)
					everyone[cell] = all
				}
			}
		}
	}

	routes := periodRoutes(days)
	drivers := make([]DriverPeriod, 0, len(sums))
	for userID, s := range sums {
		name, ok := names[userID]
		if !ok {
			name = "Driver " + strconv.FormatInt(userID, 10)
		}
		others := make(map[driverCell]stopCounts, len(s.period))
		for cell, own := range s.period {
			rest := everyone[cell]
			rest.onTime -= own.stops.onTime
			rest.early -= own.stops.early
			rest.late -= own.stops.late
			others[cell] = rest
		}
		all := s.period.sum()
		driver := DriverPeriod{
			UserID: userID, DriverName: name, TripsRun: all.trips,
			StopsOnTime: all.stops.onTime, StopsEarly: all.stops.early, StopsLate: all.stops.late, StopsUnknown: all.stops.unknown,
			FirstStopsOnTime: all.first.onTime, FirstStopsEarly: all.first.early, FirstStopsLate: all.first.late,
			OnTimePercent:  all.stops.onTimePercent(),
			EarlyPercent:   percent(all.stops.early, all.stops.judged()),
			LatePercent:    percent(all.stops.late, all.stops.judged()),
			UnknownPercent: all.stops.unknownPercent(),
			Comparison:     compareDriver(s.period, others),
			Routes:         make([]DriverRoutePeriod, 0),
			Days:           make([]DriverDayPeriod, 0, len(days)),
		}
		for _, route := range routes {
			cells := s.period.onRoute(route.id)
			if len(cells) == 0 {
				continue
			}
			c := cells.sum()
			driver.Routes = append(driver.Routes, DriverRoutePeriod{
				RouteID: route.id, ShortName: route.shortName, LongName: route.longName, TripsRun: c.trips,
				StopsOnTime: c.stops.onTime, StopsEarly: c.stops.early, StopsLate: c.stops.late, StopsUnknown: c.stops.unknown,
				FirstStopsOnTime: c.first.onTime, FirstStopsEarly: c.first.early, FirstStopsLate: c.first.late,
				OnTimePercent: c.stops.onTimePercent(),
				Comparison:    compareDriver(cells, others),
			})
		}
		for i, cells := range s.byDay {
			c := cells.sum()
			day := DriverDayPeriod{
				Date: days[i].Date, TripsRun: c.trips,
				StopsOnTime: c.stops.onTime, StopsEarly: c.stops.early, StopsLate: c.stops.late, StopsUnknown: c.stops.unknown,
				OnTimePercent: c.stops.onTimePercent(),
			}
			if driver.Comparison.Status == DriverCompared {
				day.OthersOnTimePercent = weigh(cells, others).othersPercent()
			}
			driver.Days = append(driver.Days, day)
		}
		drivers = append(drivers, driver)
	}
	slices.SortFunc(drivers, func(a, b DriverPeriod) int {
		return cmp.Or(
			cmp.Compare(strings.ToLower(a.DriverName), strings.ToLower(b.DriverName)),
			cmp.Compare(a.UserID, b.UserID),
		)
	})
	return drivers
}

// DriverNames is the name of each driver in days by user id, as their
// accounts have them now. A driver whose account is gone is not in it.
func (r *ServiceReporter) DriverNames(ctx context.Context, days []DayTotals) (map[int64]string, error) {
	ids := make(map[int64]struct{})
	for _, day := range days {
		for _, d := range day.Drivers {
			ids[d.UserID] = struct{}{}
		}
	}
	if len(ids) == 0 {
		return map[int64]string{}, nil
	}
	return r.store.ListUserNames(ctx, slices.Sorted(maps.Keys(ids)))
}

// DriverPeriodReport is the drivers of a period: the Days days that end on
// Date.
type DriverPeriodReport struct {
	// FirstDate and Date are the period's first and last service dates,
	// YYYY-MM-DD.
	FirstDate    string         `json:"first_date"`
	Date         string         `json:"date"`
	Days         int            `json:"days"`
	Timezone     string         `json:"timezone"`
	OnTimeEarlyS int            `json:"on_time_early_s"`
	OnTimeLateS  int            `json:"on_time_late_s"`
	Drivers      []DriverPeriod `json:"drivers"`
}

// DriverReport is the drivers of the days that end on date, YYYY-MM-DD, or
// on yesterday in the agency's timezone when date is empty. days is one day
// or one of AnalyticsPeriods. The days not kept are worked out by report, or
// by the reporter when report is nil.
func (r *ServiceReporter) DriverReport(ctx context.Context, date string, days int, report DayReporter) (*DriverPeriodReport, error) {
	if days != 1 && !slices.Contains(AnalyticsPeriods, days) {
		return nil, ErrBadReportDays
	}
	ix := r.index()
	if ix == nil {
		return nil, ErrNoSchedule
	}
	last, err := r.ReportDay(ix, date)
	if err != nil {
		return nil, err
	}
	totals, err := r.PeriodTotals(ctx, last, days, report)
	if err != nil {
		return nil, err
	}
	names, err := r.DriverNames(ctx, totals)
	if err != nil {
		return nil, err
	}
	return &DriverPeriodReport{
		FirstDate:    last.AddDate(0, 0, 1-days).Format(ReportDateLayout),
		Date:         last.Format(ReportDateLayout),
		Days:         days,
		Timezone:     ix.Timezone().String(),
		OnTimeEarlyS: int(r.settings.OnTimeEarly / time.Second),
		OnTimeLateS:  int(r.settings.OnTimeLate / time.Second),
		Drivers:      NewDriverPeriods(totals, names),
	}, nil
}
