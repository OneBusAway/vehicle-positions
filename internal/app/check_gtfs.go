package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// runCheckGTFS loads a candidate schedule with the same parser and index
// as the server, before the normal startup opens a database or listener.
func runCheckGTFS(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("check-gtfs", flag.ContinueOnError)
	flags.SetOutput(stderr)
	source := flags.String("source", "", "path or URL of the static GTFS zip (defaults to GTFS_STATIC_URL)")
	date := flags.String("date", "", "require trips on this service date (YYYY-MM-DD)")
	flags.Usage = func() {
		fmt.Fprintln(stderr, "usage: vehicle-positions check-gtfs [-source ZIP] [-date YYYY-MM-DD]")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	var dateKey string
	if *date != "" {
		day, err := time.Parse(time.DateOnly, *date)
		if err != nil || day.Year() < 1 {
			fmt.Fprintln(stderr, "check-gtfs: -date must be in YYYY-MM-DD form")
			return 2
		}
		dateKey = day.Format(model.GtfsDateLayout)
	}
	if *source == "" {
		fromEnv, err := gtfsSourceFromEnv()
		if err != nil {
			fmt.Fprintln(stderr, "check-gtfs:", err)
			return 2
		}
		*source = fromEnv
	}

	ix, err := rider.LoadIndex(context.Background(), *source, nil, time.Now())
	if err != nil {
		fmt.Fprintln(stderr, "check-gtfs:", err)
		return 1
	}
	var activeRoutes, activeTrips int
	if dateKey != "" {
		for _, route := range ix.Routes() {
			if trips := len(ix.TripsOnRoute(route.ID, dateKey)); trips > 0 {
				activeRoutes++
				activeTrips += trips
			}
		}
		if activeTrips == 0 {
			fmt.Fprintf(stderr, "check-gtfs: no usable trips run on %s (%s)\n", *date, ix.Timezone())
			return 1
		}
	}
	stats := ix.Stats()
	fmt.Fprintf(stdout, "Agency: %s (%s)\n", ix.AgencyName(), ix.Timezone())
	fmt.Fprintf(stdout, "Catalog: %d routes, %d stops, %d usable trip templates\n", stats.Routes, len(ix.Stops()), stats.Trips)
	if stats.StopShapes > 0 {
		fmt.Fprintf(stdout, "Trip shapes drawn through stops: %d\n", stats.StopShapes)
	}
	if dateKey != "" {
		fmt.Fprintf(stdout, "Service on %s (trip templates: %d, routes: %d)\n", *date, activeTrips, activeRoutes)
	}
	return 0
}
