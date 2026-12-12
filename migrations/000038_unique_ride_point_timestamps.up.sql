-- A ride accepts points in strictly increasing timestamp order. This key
-- makes retrying a batch safe when a transaction committed but its
-- acknowledgement was lost by the server.
CREATE UNIQUE INDEX idx_ride_points_ride_timestamp
    ON ride_points (ride_id, timestamp);
