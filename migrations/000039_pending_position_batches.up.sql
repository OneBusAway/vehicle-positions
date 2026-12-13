-- A rider position batch the server accepted but could not store, kept so a
-- restart before the flush does not lose the rider's points (#1108).
CREATE TABLE pending_position_batches (
    ride_id     TEXT PRIMARY KEY,
    rider_id    TEXT NOT NULL,
    records     BYTEA NOT NULL,
    progress    BYTEA NOT NULL,
    retained_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
