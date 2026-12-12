DROP INDEX IF EXISTS idx_ride_points_ride_timestamp;

-- Restore the original non-unique index.
CREATE INDEX IF NOT EXISTS idx_ride_points_ride_ts
    ON ride_points (ride_id, timestamp DESC);
