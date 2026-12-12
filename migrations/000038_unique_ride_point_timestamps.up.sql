-- Remove existing duplicates, keeping the first received point.
-- Follow the deduplication approach used in migration 000019.
DELETE FROM ride_points a
USING ride_points b
WHERE a.ride_id = b.ride_id
  AND a.timestamp = b.timestamp
  AND a.id > b.id;

-- The unique index replaces the existing non-unique index.
DROP INDEX IF EXISTS idx_ride_points_ride_ts;

CREATE UNIQUE INDEX idx_ride_points_ride_timestamp
    ON ride_points (ride_id, timestamp);
