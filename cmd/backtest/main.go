// Command backtest measures arrival predictions before they are turned on. It
// plays ended runs back in the order they were driven, predicts each one with
// what the days before it taught, and prints how far the predictions missed
// beside how far the timetable and today's feed (the timetable plus the delay
// measured) missed on the same stops.
//
// The runs are the ended driver trips of a server's own database, with the
// schedule the server keeps there:
//
//	DATABASE_URL=postgres://... backtest -database
//
// or a file of stop events, whose columns are in events.go:
//
//	backtest -events events.csv -timezone America/New_York -score-from 2026-10-15
//
// Either way it only reads, and needs no server running.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
	"github.com/OneBusAway/vehicle-positions/internal/config"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "backtest:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("backtest", flag.ContinueOnError)
	database := flags.Bool("database", false, "replay the ended trips of the database DATABASE_URL names, as the server is given it")
	eventsPath := flags.String("events", "", "replay a CSV file of stop events")
	timezone := flags.String("timezone", "", "the agency's timezone, such as Africa/Nairobi, for -events")
	scoreFrom := flags.String("score-from", "", "score runs from this service day (YYYY-MM-DD) on; earlier runs only teach")
	if err := flags.Parse(args); err != nil {
		return err
	}
	switch {
	case *database == (*eventsPath != ""):
		return errors.New("give -database, for the ended trips of a server's database, or -events, a file of stop events")
	case *database:
		return replayDatabase(ctx, out, *scoreFrom)
	default:
		return replayEvents(out, *eventsPath, *timezone, *scoreFrom)
	}
}

func replayEvents(out io.Writer, path, timezone, scoreFrom string) error {
	if timezone == "" {
		return errors.New("-events needs -timezone, the agency's: a stretch is learned for the hour on its clock")
	}
	tz, err := time.LoadLocation(timezone)
	if err != nil {
		return fmt.Errorf("-timezone: %w", err)
	}
	from, err := parseDay(scoreFrom, tz)
	if err != nil {
		return err
	}

	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	ev, err := readEvents(file)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if ev.skipped > 0 {
		fmt.Fprintf(out, "%d rows repeat a stop_sequence of their run and were left out\n", ev.skipped)
	}
	printReport(out, arrivals.Replay(ev.runs(tz), tz, from))
	return nil
}

// replayDatabase replays the database the server's own settings name:
// DATABASE_URL, and RIDER_MAX_SHAPE_DISTANCE for how far off its trip's shape
// a report may be, so a trail is placed here as the server placed it.
func replayDatabase(ctx context.Context, out io.Writer, scoreFrom string) error {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return errors.New("-database reads DATABASE_URL, which is not set")
	}
	st, err := store.NewStore(ctx, url)
	if err != nil {
		return err
	}
	defer st.Close()
	maxShapeDistance := config.EnvPositiveFloatOrDefault("RIDER_MAX_SHAPE_DISTANCE", rider.DefaultThresholds().MaxShapeDistance)
	return replayStore(ctx, out, st, maxShapeDistance, scoreFrom, time.Now())
}

func replayStore(ctx context.Context, out io.Writer, st tripStore, maxShapeDistance float64, scoreFrom string, now time.Time) error {
	ix, err := loadSchedule(ctx, st, now)
	if err != nil {
		return err
	}
	from, err := parseDay(scoreFrom, ix.Timezone())
	if err != nil {
		return err
	}
	ended, err := listEndedRuns(ctx, st, ix, maxShapeDistance, now)
	if err != nil {
		return err
	}
	if first, last := ended.span(); !first.IsZero() {
		fmt.Fprintf(out, "%d ended trips, of service days %s to %s\n", len(ended.runs), first.Format(time.DateOnly), last.Format(time.DateOnly))
	}
	if ended.unscheduled > 0 {
		fmt.Fprintf(out, "%d ended trips are of a trip the schedule no longer has and were left out\n", ended.unscheduled)
	}
	if ended.undated > 0 {
		fmt.Fprintf(out, "%d ended trips started on no day their trip runs and were left out\n", ended.undated)
	}
	report := arrivals.Replay(ended.all(ctx), ix.Timezone(), from)
	if ended.err != nil {
		return ended.err
	}
	printReport(out, report)
	return nil
}
