-- A forecast is captured once per trip instance, stop and horizon bucket.
-- The trip ID is trips.id, not the reusable GTFS trip_id string.
CREATE TABLE arrival_forecasts (
    trip_id                 BIGINT NOT NULL REFERENCES trips(id) ON DELETE CASCADE,
    stop_id                 TEXT NOT NULL,
    stop_sequence           INTEGER NOT NULL,
    horizon_bucket          SMALLINT NOT NULL CHECK (horizon_bucket BETWEEN 0 AND 4),
    forecasted_at           TIMESTAMPTZ NOT NULL,
    predicted_arrival_at    TIMESTAMPTZ NOT NULL,
    horizon_seconds         INTEGER NOT NULL CHECK (horizon_seconds > 0),
    outcome_status          TEXT NOT NULL DEFAULT 'pending'
        CHECK (outcome_status IN ('pending', 'observed', 'unobserved')),
    actual_arrival_at       TIMESTAMPTZ,
    created_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
    outcome_checked_at      TIMESTAMPTZ,

    PRIMARY KEY (trip_id, stop_sequence, horizon_bucket),
    CHECK (
        (outcome_status = 'pending'
            AND actual_arrival_at IS NULL
            AND outcome_checked_at IS NULL)
        OR
        (outcome_status = 'observed'
            AND actual_arrival_at IS NOT NULL
            AND outcome_checked_at IS NOT NULL)
        OR
        (outcome_status = 'unobserved'
            AND actual_arrival_at IS NULL
            AND outcome_checked_at IS NOT NULL)
    )
);

-- The learner resolves all pending samples for a completed trip together.
CREATE INDEX idx_arrival_forecasts_pending_trip
    ON arrival_forecasts (trip_id, stop_sequence)
    WHERE outcome_status = 'pending';
