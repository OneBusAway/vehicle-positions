DROP INDEX IF EXISTS idx_trips_arrivals_unlearned;
ALTER TABLE trips DROP COLUMN IF EXISTS arrivals_learned_at;
DROP TABLE IF EXISTS segment_times;
