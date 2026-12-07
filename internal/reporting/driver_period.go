package reporting

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
)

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
}

func (h DriverHourTotals) counts() driverCounts {
	return driverCounts{
		trips: h.Trips, timetabled: h.Timetabled,
		stops: stopCounts{onTime: h.OnTime, early: h.Early, late: h.Late, unknown: h.Unknown},
		first: stopCounts{onTime: h.FirstOnTime, early: h.FirstEarly, late: h.FirstLate},
	}
}

func (r DriverRouteDayTotals) counts() driverCounts {
	var c driverCounts
	for _, h := range r.Hours {
		c.merge(h.counts())
	}
	return c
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

// NewDriverPeriods adds each driver of days, a period's days oldest first,
// up over them. names is the drivers' names by user id. The drivers are in
// the order of their names, two of one name by user id.
func NewDriverPeriods(days []DayTotals, names map[int64]string) []DriverPeriod {
	type driverSums struct {
		byRoute map[string]*driverCounts
		byDay   []driverCounts
	}
	sums := make(map[int64]*driverSums)
	for i, day := range days {
		for _, d := range day.Drivers {
			s, ok := sums[d.UserID]
			if !ok {
				s = &driverSums{byRoute: make(map[string]*driverCounts), byDay: make([]driverCounts, len(days))}
				sums[d.UserID] = s
			}
			for _, route := range d.Routes {
				c := route.counts()
				if s.byRoute[route.RouteID] == nil {
					s.byRoute[route.RouteID] = &driverCounts{}
				}
				s.byRoute[route.RouteID].merge(c)
				s.byDay[i].merge(c)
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
		driver := DriverPeriod{
			UserID: userID, DriverName: name,
			Routes: make([]DriverRoutePeriod, 0, len(s.byRoute)),
			Days:   make([]DriverDayPeriod, 0, len(days)),
		}
		var all driverCounts
		for _, route := range routes {
			c, ok := s.byRoute[route.id]
			if !ok {
				continue
			}
			all.merge(*c)
			driver.Routes = append(driver.Routes, DriverRoutePeriod{
				RouteID: route.id, ShortName: route.shortName, LongName: route.longName, TripsRun: c.trips,
				StopsOnTime: c.stops.onTime, StopsEarly: c.stops.early, StopsLate: c.stops.late, StopsUnknown: c.stops.unknown,
				FirstStopsOnTime: c.first.onTime, FirstStopsEarly: c.first.early, FirstStopsLate: c.first.late,
				OnTimePercent: c.stops.onTimePercent(),
			})
		}
		for i, c := range s.byDay {
			driver.Days = append(driver.Days, DriverDayPeriod{
				Date: days[i].Date, TripsRun: c.trips,
				StopsOnTime: c.stops.onTime, StopsEarly: c.stops.early, StopsLate: c.stops.late, StopsUnknown: c.stops.unknown,
				OnTimePercent: c.stops.onTimePercent(),
			})
		}
		driver.TripsRun = all.trips
		driver.StopsOnTime, driver.StopsEarly, driver.StopsLate, driver.StopsUnknown = all.stops.onTime, all.stops.early, all.stops.late, all.stops.unknown
		driver.FirstStopsOnTime, driver.FirstStopsEarly, driver.FirstStopsLate = all.first.onTime, all.first.early, all.first.late
		driver.OnTimePercent = all.stops.onTimePercent()
		driver.EarlyPercent = percent(all.stops.early, all.stops.judged())
		driver.LatePercent = percent(all.stops.late, all.stops.judged())
		driver.UnknownPercent = all.stops.unknownPercent()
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
