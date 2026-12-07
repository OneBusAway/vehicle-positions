package reporting

import (
	"cmp"
	"maps"
	"slices"
	"strings"
)

// DriverReport is one driver's runs of a service day's scheduled trips: how
// many they ran and how their own vehicle kept to the timetable. A driver
// alone on a trip has the trip's figures, and a trip they ended and started
// again is still one trip run. On a trip more than one driver's vehicle was
// placed on, each is judged on their own vehicle's trail, at the stops from
// the first to the last it is known to have passed, so a stop two of them
// passed is judged for both and the drivers of a day can count more stops
// than its routes. A run of a trip in frequencies.txt is a trip run with no
// stop judged, as its trip has none.
type DriverReport struct {
	UserID     int64  `json:"user_id"`
	DriverName string `json:"driver_name"`
	TripsRun   int    `json:"trips_run"`
	// The stop counts are over the timepoints of the driver's runs.
	StopsOnTime  int `json:"stops_on_time"`
	StopsEarly   int `json:"stops_early"`
	StopsLate    int `json:"stops_late"`
	StopsUnknown int `json:"stops_unknown"`
	// The first-stop counts are the runs known to have left their first stop,
	// by how they left it against the on-time window. Leaving early is the
	// one a driver can put right the same day, so it is counted apart.
	FirstStopsOnTime int                 `json:"first_stops_on_time"`
	FirstStopsEarly  int                 `json:"first_stops_early"`
	FirstStopsLate   int                 `json:"first_stops_late"`
	OnTimePercent    *float64            `json:"on_time_percent"`
	UnknownPercent   *float64            `json:"unknown_percent"`
	Routes           []DriverRouteReport `json:"routes"`
}

// DriverRouteReport is a driver's runs on one route, in the report's order
// of routes.
type DriverRouteReport struct {
	RouteID          string `json:"route_id"`
	TripsRun         int    `json:"trips_run"`
	StopsOnTime      int    `json:"stops_on_time"`
	StopsEarly       int    `json:"stops_early"`
	StopsLate        int    `json:"stops_late"`
	StopsUnknown     int    `json:"stops_unknown"`
	FirstStopsOnTime int    `json:"first_stops_on_time"`
	FirstStopsEarly  int    `json:"first_stops_early"`
	FirstStopsLate   int    `json:"first_stops_late"`
}

// driverCounts is what runs count for the driver who ran them.
type driverCounts struct {
	trips int
	// timetabled is the trips that are in the timetable, whose stops are
	// judged; the others are runs of trips in frequencies.txt.
	timetabled int
	stops      stopCounts
	// first tallies the runs by how they left their first stop; a run not
	// known to have left it is in none.
	first stopCounts
}

func (c *driverCounts) merge(o driverCounts) {
	c.trips += o.trips
	c.timetabled += o.timetabled
	c.stops.merge(o.stops)
	c.first.merge(o.first)
}

// runTally is what one run of a timetabled trip counts for its driver:
// nothing when it repeats an earlier run of theirs, which counts the trip.
func runTally(eval RunEvaluation, s ReportSettings) driverCounts {
	if eval.repeat {
		return driverCounts{}
	}
	tally := driverCounts{trips: 1, timetabled: 1, stops: eval.counts}
	if eval.departure != nil {
		tally.first.add(s.Verdict(*eval.departure))
	}
	return tally
}

// newDriverReports adds the runs of routes up by driver. The drivers are in
// the order of their names, two of one name by user id.
func newDriverReports(routes []RouteReport) []DriverReport {
	type key struct {
		userID  int64
		routeID string
	}
	names := make(map[int64]string)
	byRoute := make(map[key]*driverCounts)
	for _, route := range routes {
		for _, trip := range route.Trips {
			for i, tally := range trip.tallies {
				run := trip.Runs[i]
				names[run.UserID] = run.DriverName
				k := key{userID: run.UserID, routeID: route.RouteID}
				if byRoute[k] == nil {
					byRoute[k] = &driverCounts{}
				}
				byRoute[k].merge(tally)
			}
		}
	}

	drivers := make([]DriverReport, 0, len(names))
	for userID, name := range names {
		driver := DriverReport{UserID: userID, DriverName: name, Routes: make([]DriverRouteReport, 0)}
		var all driverCounts
		for _, route := range routes {
			c, ok := byRoute[key{userID: userID, routeID: route.RouteID}]
			if !ok {
				continue
			}
			all.merge(*c)
			driver.Routes = append(driver.Routes, DriverRouteReport{
				RouteID: route.RouteID, TripsRun: c.trips,
				StopsOnTime: c.stops.onTime, StopsEarly: c.stops.early, StopsLate: c.stops.late, StopsUnknown: c.stops.unknown,
				FirstStopsOnTime: c.first.onTime, FirstStopsEarly: c.first.early, FirstStopsLate: c.first.late,
			})
		}
		driver.TripsRun = all.trips
		driver.StopsOnTime, driver.StopsEarly, driver.StopsLate, driver.StopsUnknown = all.stops.onTime, all.stops.early, all.stops.late, all.stops.unknown
		driver.FirstStopsOnTime, driver.FirstStopsEarly, driver.FirstStopsLate = all.first.onTime, all.first.early, all.first.late
		driver.OnTimePercent, driver.UnknownPercent = all.stops.onTimePercent(), all.stops.unknownPercent()
		drivers = append(drivers, driver)
	}
	slices.SortFunc(drivers, func(a, b DriverReport) int {
		return cmp.Or(
			cmp.Compare(strings.ToLower(a.DriverName), strings.ToLower(b.DriverName)),
			cmp.Compare(a.UserID, b.UserID),
		)
	})
	return drivers
}

// newDriverDayTotals adds the runs of rep up by driver, route and hour.
func newDriverDayTotals(rep *ServiceReport) []DriverDayTotals {
	type routeHours map[int]*driverCounts
	byDriver := make(map[int64]map[string]routeHours)
	for _, route := range rep.Routes {
		for _, trip := range route.Trips {
			for i, tally := range trip.tallies {
				at := trip.ScheduledDeparture
				if trip.Frequencies != nil {
					at = trip.starts[i]
				}
				userID := trip.Runs[i].UserID
				if byDriver[userID] == nil {
					byDriver[userID] = make(map[string]routeHours)
				}
				if byDriver[userID][route.RouteID] == nil {
					byDriver[userID][route.RouteID] = make(routeHours)
				}
				hours := byDriver[userID][route.RouteID]
				hour := serviceHour(rep, at)
				if hours[hour] == nil {
					hours[hour] = &driverCounts{}
				}
				hours[hour].merge(tally)
			}
		}
	}

	drivers := make([]DriverDayTotals, 0, len(byDriver))
	for _, userID := range slices.Sorted(maps.Keys(byDriver)) {
		driver := DriverDayTotals{UserID: userID, Routes: make([]DriverRouteDayTotals, 0, len(byDriver[userID]))}
		for _, route := range rep.Routes {
			hours, ok := byDriver[userID][route.RouteID]
			if !ok {
				continue
			}
			totals := DriverRouteDayTotals{RouteID: route.RouteID, Hours: make([]DriverHourTotals, 0, len(hours))}
			for _, hour := range slices.Sorted(maps.Keys(hours)) {
				c := hours[hour]
				totals.Hours = append(totals.Hours, DriverHourTotals{
					Hour: hour, Trips: c.trips, Timetabled: c.timetabled,
					OnTime: c.stops.onTime, Early: c.stops.early, Late: c.stops.late, Unknown: c.stops.unknown,
					FirstOnTime: c.first.onTime, FirstEarly: c.first.early, FirstLate: c.first.late,
				})
			}
			driver.Routes = append(driver.Routes, totals)
		}
		drivers = append(drivers, driver)
	}
	return drivers
}
