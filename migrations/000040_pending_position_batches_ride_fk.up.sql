-- Retained batches hold raw rider fixes and must follow their ride, like
-- every other rider table (#1125). Rows whose ride is already gone could
-- exist — nothing ever enforced the link — so clear them first.
DELETE FROM pending_position_batches
WHERE ride_id NOT IN (SELECT id FROM rides);

ALTER TABLE pending_position_batches
    ADD CONSTRAINT pending_position_batches_ride_id_fkey
    FOREIGN KEY (ride_id) REFERENCES rides(id) ON DELETE CASCADE;
    