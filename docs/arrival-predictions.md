# Arrival predictions

Off by default. With `ARRIVAL_PREDICTIONS_ENABLED=true` the server learns how
long vehicles take between stops from its own ended driver trips, and the Trip
Updates feed carries a predicted arrival at each stop ahead of each vehicle.
With the setting off, the feed carries only the measured delay. This page covers
how the predictions are made, how they were measured before any were
published, and how to measure them on your own trips before you turn them on.

## What changes when it is on

- **The feed.** Each vehicle's `TripUpdate` has one `stop_time_update` for each
  stop from the one it is at or heading to through the last stop of its trip.
  Each update has its own arrival `delay` and `time`. The trip's `delay` stays
  the one measured from the vehicle's position. Until anything has been
  learned, each stop's time is its scheduled arrival plus that delay, which is
  what a consumer works out from the single update it gets with the setting
  off. A vehicle whose delay is not known is left out as before. With the
  setting off, the feed is byte for byte what it was, and a test holds it to that.
  [deployment.md](deployment.md#11-connecting-the-feed-to-onebusaway) says what
  Maglev and the Java OneBusAway server do with it.
- **The admin UI.** A running trip's page shows when the vehicle is expected at
  each stop ahead (see the operator manual's
  [A trip's page](operator-manual.md#a-trips-page)).
- **The database.** One table, `segment_times`, has a row for each pair of
  stops, kind of day and hour that vehicles have driven. Each ended trip gets
  `arrivals_learned_at` once it has been learned from. Nothing in
  `segment_times` names a driver or a vehicle or keeps a position, so
  `LOCATION_RETENTION_PERIOD` leaves it alone. An index lists the completed
  trips not yet learned from, so that turning the setting on finds them. While
  the setting is off it lists every completed trip, at 22.5 bytes a trip, as
  much as the `trips` table's own key: about 25 MB a year for 200 vehicles
  driving 15 trips a day each. The trail of a 50-minute trip, a fix every
  10 seconds, takes 95 KB, so the index adds about 0.02% to what a trip's
  trail already takes.

## How it learns

Every 5 minutes the server looks for driver trips that ended at least
5 minutes ago and have not been learned from. That wait is the longest a live
report may still arrive late. A trip whose trail stops short of its end waits
longer. Most often it was driven out of coverage, and the phone uploads the
fixes it kept once it is back, perhaps after it has sent the trip's end. Such a
trip is learned from once its trail has a fix from its last 7 minutes.
Failing that, it is learned from a day and 5 minutes after it ended,
when the server would refuse any later fix of it. The server places each trip's trail on the
schedule the way Analytics does. For each pair of stops in a row that the
vehicle reached, it keeps how long the vehicle took and how long the
timetable gave it. A stretch runs from reaching one stop to reaching the next,
so the wait at the first stop is in it. A trip's first stretch starts when the
vehicle leaves its first stop. Each stretch is kept under the kind of day
(weekday, Saturday or Sunday) and the hour on the agency's clock that it began
in. Trips that pass the same two stops in a row share what is kept, whatever
their route.

A stretch is left out when either end falls in a gap in the reports, when the
timetable has no time for either stop, or when it took more than three times
its scheduled time plus 10 minutes. That last case is a breakdown, a layover or
a vehicle parked with its trip still running. A trip the schedule does not
have teaches nothing, and neither does a trip started with only a route. A
headway run (`exact_times=0`) teaches. An exact frequency run (`exact_times=1`)
also supports predictions against its scheduled departure.

What is kept is a count of drives and two means, not the drives themselves.
Once a stop pair's hour counts 50 drives, each new drive moves its means by
one part in 50. That way the kept times follow a road that gets slower or
faster, and do not average over every drive there has ever been. A server
turned on over months of kept trips works through them 50 trips at a time.

## How it predicts

When a report places a vehicle on its trip, the server measures its delay as
it always has. Then, for each stretch still ahead, it adds the difference
between the stretch's estimate and the time the timetable gives it. On the
stretch the vehicle is on, only the part still ahead counts. With nothing
learned, every stop is its scheduled arrival plus the delay.

The estimate for a stop pair, kind of day and hour starts from the timetable,
moved by how much longer or shorter that stop pair usually is over every day
and hour. It moves toward the mean of that hour's own drives as they add up,
as if five drives at the timetable's pace had come first. So a stop pair
nobody has driven gets the timetable, and an hour with no drives of its own
still knows the road is slower than the timetable says. An hour with many
drives gets their mean.

Arrivals are at least a second apart, since GTFS Realtime wants a trip's stop
times to rise. None is before now, except at a stop the vehicle is at. Only
the arrival is predicted. The prediction is made when a report arrives, not
each time the feed is fetched. It reads the kept times from memory. The
server reads them all at start, and after each learning pass reads the rows
that changed. A second server on the same database therefore predicts with
what the first one learned. Nothing deletes rows from `segment_times`, so a
running server does not look for deleted ones: after clearing the table by
hand, restart the server, or it goes on predicting with the times it read.

On an M1, predicting a 60-stop trip takes 13 microseconds and one allocation.
For the load test's 200 vehicles, each reporting every 10 seconds, that is a
quarter of a millisecond a second. The feed for those 200 vehicles is about
15 KB with one update each. With 30 stops ahead of each vehicle it is about
135 KB, and it takes 2.6 ms to build.

## How it was measured

Before anything was published, `cmd/backtest` replayed two months of the
MBTA's public bus arrival and departure times, September and October 2026,
708,285 runs. That file times only each route's timepoints, so there a stretch
runs from one timepoint to the next. Each service day is predicted with what
the days before it taught, through the same code the feed calls. Every
prediction is scored against when the vehicle got there, alongside two
baselines: the timetable alone, and the timetable plus the measured delay,
which is what the feed carries with the setting off.

Scoring the runs of 15 to 31 October gave 4,434,479 predictions. The table
shows the mean miss in seconds, with the miss that 9 in 10 predictions were
under in brackets:

| Stop ahead by | Predictions | Timetable | Setting off | Learned | Learned against setting off |
|---|---|---|---|---|---|
| under 5 min | 683,103 | 288 (645) | 71 (145) | 46 (95) | 35.0% lower |
| 5 to 10 min | 1,110,784 | 309 (690) | 115 (240) | 74 (150) | 35.3% lower |
| 10 to 20 min | 1,491,765 | 329 (730) | 167 (350) | 117 (240) | 30.4% lower |
| 20 to 40 min | 1,000,391 | 362 (795) | 235 (490) | 177 (370) | 24.5% lower |
| over 40 min | 148,436 | 420 (900) | 345 (725) | 274 (575) | 20.6% lower |
| all | 4,434,479 | 328 (730) | 160 (360) | 114 (260) | 28.9% lower |

The learned prediction was the closer of the two in 65% of predictions. The
setting-off prediction was closer by over a minute in 13%.

A second replay scored all nine weeks, starting from nothing learned. Week 1
was 14.7% lower than with the setting off, week 2 23.9%, and weeks 3 to 9
between 24% and 30%.

Two variants did worse: a plain mean with at least five drives needed, and a
fallback to the stop pair's all-day mean. Three more were left out as not
worth their code: the last vehicle's time over the stretch, the vehicle's own
pace so far, and the route as part of what is kept.

These numbers have limits. Boston's buses have tracking hardware, and its
timetable is often minutes off, so an agency that runs closer to its
timetable will gain less. A slowdown in some hours leaks a little into the
other hours until those hours have drives of their own. And the backtest has
not yet been run on the trails of phones in this server's own trips. That is
what the next section is for.

## Measure it on your own trips

The backtest is not in the Docker image. Run it from a checkout of this
repository with Go installed, pointed at the server's database:

```
DATABASE_URL=postgres://... go run ./cmd/backtest -database
```

It replays every ended driver trip of a scheduled trip whose trail is still
kept, using the schedule the server keeps in the same database. Exact
frequency runs are scored against their scheduled departure. Headway runs
supply observations for learning. The backtest reads directly from the database.
Point it at a replica or a copy to keep the load off the live database. With
`-score-from YYYY-MM-DD`, the runs before that service day only teach, so you
can see how well a month of history predicts the weeks after it.

It prints a table like the one above. Look at the last column, learned
against the setting off. If learned is not lower on your trips, leave the
setting off.

Pass `-format json` to either input mode to save one structured report for
scripts and comparisons. It includes the agency time zone, replay and
exclusion counts, and accuracy overall, by prediction horizon and by replay
week. Each method reports mean and 90th percentile errors in seconds. An
interval's `from_seconds` is inclusive and `before_seconds` is exclusive
and null for the last interval. A group without scored predictions has
null errors for all three methods.

### Another agency's stop events

`-events` replays a CSV file of stop events instead, with these columns in any
order:

- `service_date`: the run's service day, YYYY-MM-DD or YYYYMMDD
- `trip_id`: the run's trip
- `run_id` (optional): an identifier for one run of that trip on the service
  day. Include it when several vehicles or departures share a `trip_id`, and
  repeat it on every row of the same run. Without it, rows for a trip and
  service date describe one run.
- `stop_sequence`: the stop's place in the trip, a whole number
- `stop_id`: the stop
- `scheduled`: when the timetable has the vehicle at the stop, H:MM:SS from
  the start of the service day, past 24:00:00 after midnight
- `actual`: when it was there, in the same form; blank when not known

A trip's first stop is timed as the vehicle leaves it, and every other stop as
it arrives. It also needs `-timezone`, the agency's, because a stretch is kept
under the hour on the agency's clock.

To rerun the numbers above, download
[MBTA Bus Arrival Departure Times 2026](https://www.arcgis.com/home/item.html?id=9d8a8cad277545c984c1b25ed10b7d3c)
(public domain, CC0). It has a half trip for each run and its timepoints for
the stops. Convert two months with this script, saved as `mbta_to_events.py`:

```python
import csv, io, sys, zipfile

def clock(s):
    # "1900-01-01T14:15:00Z": a time of day on a dummy date; the 2nd is past midnight.
    if not s: return ""
    hours = (int(s[8:10]) - 1) * 24 + int(s[11:13])
    return f"{hours}:{s[14:16]}:{s[17:19]}"

out = csv.writer(sys.stdout, lineterminator="\n")
out.writerow(["service_date", "trip_id", "stop_sequence", "stop_id", "scheduled", "actual"])
with zipfile.ZipFile(sys.argv[1]) as z:
    for month in sys.argv[2:]:
        name = f"MBTA_Bus_Arrival_Departure_Times_2026/MBTA-Bus-Arrival-Departure-Times_2026-{month}.csv"
        with z.open(name) as f:
            for r in csv.DictReader(io.TextIOWrapper(f, encoding="utf-8-sig")):
                if r["half_trip_id"] and r["scheduled"]:
                    out.writerow([r["service_date"][:10], r["half_trip_id"], r["time_point_order"], r["stop_id"], clock(r["scheduled"]), clock(r["actual"])])
```

Then:

```
python3 mbta_to_events.py bus2026.zip 09 10 > events.csv
go run ./cmd/backtest -events events.csv -timezone America/New_York -score-from 2026-10-15
```

Leave out `-score-from` to score every week, as in the cold-start figures
above. On an M1 the replay of the two months takes about 8 seconds.
