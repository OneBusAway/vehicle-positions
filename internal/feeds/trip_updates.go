package feeds

import (
	"cmp"
	"net/http"
	"sync"
	"time"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"google.golang.org/protobuf/proto"
)

// HandleGetTripUpdates serves the GTFS-RT TripUpdates feed: the delay this
// server measured for each driver vehicle, so a OneBusAway server, which
// builds its vehicles from trip updates, shows them (proposal #491). It reads
// the same tracker as the positions feed, with the same staleness, and is
// mounted behind the same feed auth.
func HandleGetTripUpdates(tracker *tracking.Tracker) http.HandlerFunc {
	var mu sync.Mutex
	winners := make(map[tripInstance]string)
	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		feed := buildTripUpdates(tracker.ActiveVehicles(), winners)
		mu.Unlock()
		writeFeed(w, r, feed)
	}
}

type tripInstance struct{ id, date, startTime string }

// buildTripUpdates reports one TripUpdate per trip instance with a measured
// delay. Keep the last published vehicle while it still has an eligible
// report. Otherwise use the newest receipt, with report time and vehicle
// ID breaking ties. A OneBusAway server reads a TripUpdate without a delay as
// exactly on time and predicts every later stop from it, so a vehicle whose
// delay is not known is left out, not published as on time. A vehicle with
// predicted arrivals has a stop_time_update for each stop ahead
// (predictedUpdates); without them it has the one described below, as it had
// before arrival predictions, byte for byte.
//
// Rider-derived trips are not passed in: their positions are already an
// estimate from riders' reports, and a delay worked out from them would be a
// guess on a guess.
func buildTripUpdates(vehicles []*tracking.VehicleState, winners map[tripInstance]string) *gtfsrt.FeedMessage {
	clock := newFeedClock(time.Now())

	type report struct {
		instance  tripInstance
		vehicle   *tracking.VehicleState
		timestamp uint64
	}
	index := make(map[tripInstance]int, len(vehicles))
	reports := make([]report, 0, len(vehicles))
	for _, v := range vehicles {
		if !measuredTrip(v) {
			continue
		}
		ts, ok := clock.vehicleTimestamp(v)
		if !ok {
			continue
		}
		key := tripInstance{v.TripID, v.ServiceDate(), v.StartTime}
		candidate := report{instance: key, vehicle: v, timestamp: ts}
		if i, found := index[key]; found {
			prev := reports[i].vehicle
			winner := winners[key]
			newer := cmp.Or(v.UpdatedAt.Compare(prev.UpdatedAt), cmp.Compare(v.Timestamp, prev.Timestamp),
				cmp.Compare(v.VehicleID, prev.VehicleID)) > 0
			if v.VehicleID == winner || (prev.VehicleID != winner && newer) {
				reports[i] = candidate
			}
		} else {
			index[key] = len(reports)
			reports = append(reports, candidate)
		}
	}

	clear(winners)
	entities := make([]*gtfsrt.FeedEntity, 0, len(reports))
	for _, selected := range reports {
		v := selected.vehicle
		if winners != nil {
			winners[selected.instance] = v.VehicleID
		}
		// In whole seconds, rounded as the admin live answer rounds it.
		delay := v.ScheduleDeviation.Round(time.Second)
		seconds := proto.Int32(int32(delay / time.Second))
		updates := predictedUpdates(v.PredictedArrivals)
		if updates == nil {
			// The validator requires one stop_time_update (E041). It is the
			// stop the positions feed names, the one the vehicle is at or
			// heading to, and carries the same delay, since a stop's delay
			// takes precedence over the trip's. Its time is the stop's
			// scheduled arrival plus that delay: a delay alone needs a time
			// in stop_times.txt to be added to, and a stop between
			// timepoints often has none there (E046). SCHEDULED is the
			// default, set so the validator does not warn W009.
			updates = []*gtfsrt.TripUpdate_StopTimeUpdate{{
				StopSequence: proto.Uint32(uint32(v.StopSequence)),
				StopId:       proto.String(v.StopID),
				Arrival: &gtfsrt.TripUpdate_StopTimeEvent{
					Delay: seconds,
					Time:  proto.Int64(v.ScheduledArrival.Add(delay).Round(time.Second).Unix()),
				},
				ScheduleRelationship: gtfsrt.TripUpdate_StopTimeUpdate_SCHEDULED.Enum(),
			}}
		}
		entities = append(entities, &gtfsrt.FeedEntity{
			Id: proto.String(v.VehicleID),
			TripUpdate: &gtfsrt.TripUpdate{
				Trip:           driverTrip(v),
				Vehicle:        vehicleDescriptor(v),
				Timestamp:      proto.Uint64(selected.timestamp),
				Delay:          seconds,
				StopTimeUpdate: updates,
			},
		})
	}
	return clock.message(entities)
}

// predictedUpdates is a stop_time_update for each stop a vehicle is expected
// at, from the one it is at or heading to on, and nil for none. Each carries
// its own delay and the time it comes to, for the reasons the single update
// carries both, and their times rise from stop to stop (E022): the predictor
// keeps them at least a second apart. The trip's delay stays the one
// measured, for a consumer that reads only that.
func predictedUpdates(arrivals []tracking.PredictedArrival) []*gtfsrt.TripUpdate_StopTimeUpdate {
	if len(arrivals) == 0 {
		return nil
	}
	updates := make([]*gtfsrt.TripUpdate_StopTimeUpdate, 0, len(arrivals))
	for _, a := range arrivals {
		updates = append(updates, &gtfsrt.TripUpdate_StopTimeUpdate{
			StopSequence: proto.Uint32(uint32(a.StopSequence)),
			StopId:       proto.String(a.StopID),
			Arrival: &gtfsrt.TripUpdate_StopTimeEvent{
				Delay: proto.Int32(int32(a.Delay.Round(time.Second) / time.Second)),
				Time:  proto.Int64(a.Time.Unix()),
			},
			ScheduleRelationship: gtfsrt.TripUpdate_StopTimeUpdate_SCHEDULED.Enum(),
		})
	}
	return updates
}

// measuredTrip reports whether v's delay against its trip's timetable is
// known, and so whether the trip updates feed publishes it: it needs a
// measured ScheduleDeviation, and with it
//   - a trip_id: a route-only report names no trip to be late on;
//   - a scheduled run, including an exact frequency departure: a run by
//     headway alone has no timetable to be late against;
//   - a stop, and when the timetable has the vehicle reach it, to carry the
//     delay and the arrival time in the stop_time_update the validator
//     requires.
//
// The tracker already leaves ScheduleDeviation nil without each of these.
// They are checked here as well because they are the feed's own reasons, which
// a later change to how deviations are measured, for the admin map say, must
// not undo.
func measuredTrip(v *tracking.VehicleState) bool {
	return v.ScheduleDeviation != nil && v.TripID != "" && !v.FrequencyBased && v.StopID != "" && v.ScheduledArrival != nil
}
