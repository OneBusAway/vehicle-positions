package main

import (
	"cmp"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"iter"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// eventColumns are the columns an events file must have, in any order:
//
//	service_date   the run's service day, YYYY-MM-DD or YYYYMMDD
//	trip_id        the run's trip; with service_date it names the run
//	stop_sequence  the stop's place in the trip, a whole number
//	stop_id        the stop
//	scheduled      when the timetable has the vehicle at the stop, H:MM:SS
//	               from the start of the service day, past 24:00:00 after
//	               midnight
//	actual         when it was there, the same way; blank when not known
//
// A trip's first stop is timed as the vehicle leaves it and every other stop
// as it arrives. The file may leave stops out, timepoints only say: the
// stretches learned are then between the stops it has.
var eventColumns = []string{"service_date", "trip_id", "stop_sequence", "stop_id", "scheduled", "actual"}

// event is one row of an events file. A file of a large agency's months has
// millions, so the ids are numbers into events.ids and the clocks seconds.
type event struct {
	day       int32 // days since 1970-01-01
	trip      uint32
	run       uint32 // optional run_id within a trip and day; zero when absent
	sequence  int32
	stop      uint32
	scheduled int32
	actual    int32 // unknownClock when blank
}

func (a event) sameRun(b event) bool {
	return a.day == b.day && a.trip == b.trip && a.run == b.run
}

const unknownClock = -1

type events struct {
	rows []event
	ids  []string
	// skipped is how many rows had the same trip, day and stop_sequence as a
	// row before them.
	skipped int
}

// readEvents reads an events file. Its rows come back in the order a replay
// wants: by service day, then trip, then stop_sequence.
func readEvents(r io.Reader) (*events, error) {
	in := csv.NewReader(r)
	in.ReuseRecord = true
	header, err := in.Read()
	if err != nil {
		return nil, fmt.Errorf("read the header: %w", err)
	}
	columns := make([]int, len(eventColumns))
	// A file saved from a spreadsheet may start with a byte order mark.
	for i, h := range header {
		header[i] = strings.TrimPrefix(strings.TrimSpace(h), "\ufeff")
	}
	runColumn := slices.Index(header, "run_id")
	for i, name := range eventColumns {
		columns[i] = slices.Index(header, name)
		if columns[i] < 0 {
			return nil, fmt.Errorf("no %s column: the header must name %s", name, strings.Join(eventColumns, ", "))
		}
	}

	ev := &events{}
	seen := map[string]uint32{}
	id := func(s string) uint32 {
		n, ok := seen[s]
		if !ok {
			n = uint32(len(ev.ids))
			s = strings.Clone(s)
			seen[s] = n
			ev.ids = append(ev.ids, s)
		}
		return n
	}
	for line := 2; ; line++ {
		record, err := in.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		field := func(i int) string { return strings.TrimSpace(record[columns[i]]) }
		row, err := parseEvent(field)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", line, err)
		}
		row.trip, row.stop = id(field(1)), id(field(3))
		if runColumn >= 0 {
			if run := strings.TrimSpace(record[runColumn]); run != "" {
				row.run = id(run) + 1
			}
		}
		ev.rows = append(ev.rows, row)
	}

	slices.SortStableFunc(ev.rows, func(a, b event) int {
		return cmp.Or(cmp.Compare(a.day, b.day), cmp.Compare(a.trip, b.trip), cmp.Compare(a.run, b.run), cmp.Compare(a.sequence, b.sequence))
	})
	kept := ev.rows[:0]
	for _, row := range ev.rows {
		if n := len(kept); n > 0 && kept[n-1].sameRun(row) && kept[n-1].sequence == row.sequence {
			ev.skipped++
			continue
		}
		kept = append(kept, row)
	}
	ev.rows = kept
	return ev, nil
}

func parseEvent(field func(int) string) (event, error) {
	var row event
	day, err := parseServiceDate(field(0))
	if err != nil {
		return row, err
	}
	row.day = int32(day.Unix() / 86400)
	if field(1) == "" || field(3) == "" {
		return row, errors.New("a row needs a trip_id and a stop_id")
	}
	sequence, err := strconv.ParseInt(field(2), 10, 32)
	if err != nil {
		return row, fmt.Errorf("stop_sequence %q is not a whole number", field(2))
	}
	row.sequence = int32(sequence)
	if row.scheduled, err = parseClock(field(4)); err != nil {
		return row, fmt.Errorf("scheduled: %w", err)
	}
	row.actual = unknownClock
	if field(5) != "" {
		if row.actual, err = parseClock(field(5)); err != nil {
			return row, fmt.Errorf("actual: %w", err)
		}
	}
	return row, nil
}

// parseServiceDate reads YYYY-MM-DD or YYYYMMDD as that day at 00:00 UTC.
func parseServiceDate(s string) (time.Time, error) {
	for _, layout := range []string{time.DateOnly, model.GtfsDateLayout} {
		if day, err := time.Parse(layout, s); err == nil {
			return day, nil
		}
	}
	return time.Time{}, fmt.Errorf("service_date %q is not YYYY-MM-DD or YYYYMMDD", s)
}

// parseClock reads H:MM:SS, hours past 24 allowed as in stop_times.txt, as
// seconds from the start of the service day.
func parseClock(s string) (int32, error) {
	parts := strings.Split(s, ":")
	if len(parts) != 3 {
		return 0, fmt.Errorf("%q is not H:MM:SS", s)
	}
	var n [3]int
	for i, p := range parts {
		v, err := strconv.Atoi(p)
		if err != nil || v < 0 || (i > 0 && v > 59) || (i == 0 && v > 99) {
			return 0, fmt.Errorf("%q is not H:MM:SS", s)
		}
		n[i] = v
	}
	return int32(n[0]*3600 + n[1]*60 + n[2]), nil
}

// runs is the file's runs, a service day at a time and the earliest first,
// each with a trip made of the stops the file has for it. Service days start
// on tz's clock.
func (ev *events) runs(tz *time.Location) iter.Seq[arrivals.Run] {
	return func(yield func(arrivals.Run) bool) {
		for start := 0; start < len(ev.rows); {
			end := start + 1
			for end < len(ev.rows) && ev.rows[end].sameRun(ev.rows[start]) {
				end++
			}
			if !yield(ev.run(ev.rows[start:end], tz)) {
				return
			}
			start = end
		}
	}
}

func (ev *events) run(rows []event, tz *time.Location) arrivals.Run {
	date := time.Unix(int64(rows[0].day)*86400, 0).UTC().Format(model.GtfsDateLayout)
	// The date was read from the file, so it is one.
	dayStart, _ := rider.ServiceDayStart(date, tz)
	trip := &rider.TripInfo{ID: ev.ids[rows[0].trip], StopTimes: make([]rider.StopTimeInfo, len(rows))}
	reached := make([]time.Time, len(rows))
	for i, row := range rows {
		clock := time.Duration(row.scheduled) * time.Second
		trip.StopTimes[i] = rider.StopTimeInfo{StopID: ev.ids[row.stop], Sequence: int(row.sequence), Arrival: clock, Departure: clock}
		if row.actual != unknownClock {
			reached[i] = dayStart.Add(time.Duration(row.actual) * time.Second)
		}
	}
	return arrivals.Run{Trip: trip, DayStart: dayStart, Reached: reached}
}
