-- How long vehicles have taken from one stop to the next, learned from the
-- trails of ended driver trips (internal/arrivals): one row for each pair of
-- stops in a row on a trip, kind of day (0 a weekday, 1 a Saturday, 2 a
-- Sunday) and hour of the day the drive began in, on the agency's clock. Trips
-- that pass the same two stops in a row share a row, whatever their route.
--
-- runs is how many drives the row counts, mean_s the mean seconds they took
-- and scheduled_s the mean seconds the timetable gave them. runs stops at a
-- cap, after which each new drive moves the means by one part in the cap, so a
-- row keeps following the road as it changes. Nothing here needs the location
-- points it was learned from to be kept.
CREATE TABLE segment_times (
    from_stop_id TEXT             NOT NULL,
    to_stop_id   TEXT             NOT NULL,
    day_type     SMALLINT         NOT NULL CHECK (day_type BETWEEN 0 AND 2),
    hour         SMALLINT         NOT NULL CHECK (hour BETWEEN 0 AND 23),
    runs         INTEGER          NOT NULL CHECK (runs > 0),
    mean_s       DOUBLE PRECISION NOT NULL,
    scheduled_s  DOUBLE PRECISION NOT NULL,
    updated_at   TIMESTAMPTZ      NOT NULL DEFAULT now(),
    PRIMARY KEY (from_stop_id, to_stop_id, day_type, hour)
);

-- When a trip's trail was folded into segment_times, in the transaction that
-- folded it, so a trip is learned from once however the server stops. Setting
-- it moves the trip's updated_at with it (set_trips_updated_at), which is read
-- only for a trip still running.
ALTER TABLE trips ADD COLUMN arrivals_learned_at TIMESTAMPTZ;

-- The ended trips still to learn from, in the order they are taken. Without it
-- each pass would read past every trip already learned to find none.
--
-- Not CONCURRENTLY, as in 000023. Migrations run at startup, before the server
-- listens, so nothing writes to trips while the index builds.
CREATE INDEX idx_trips_arrivals_unlearned ON trips (id)
    WHERE status = 'completed' AND arrivals_learned_at IS NULL;
