-- name: CreateVehicleIfMissing :exec
-- Creates the row of a vehicle reporting for the first time. A vehicle that
-- has one is only read: NOT EXISTS sees the committed row, so no insert is
-- tried, and the report neither rewrites the row nor waits for an admin's
-- uncommitted update of it, as ON CONFLICT DO NOTHING alone would. The
-- ON CONFLICT is for two first reports at once.
INSERT INTO vehicles (id)
SELECT sqlc.arg(id)::text
WHERE NOT EXISTS (SELECT 1 FROM vehicles WHERE id = sqlc.arg(id))
ON CONFLICT (id) DO NOTHING;

-- name: InsertLocationPoint :execrows
-- A fix already stored (the same vehicle, driver and timestamp) is not stored
-- again: a phone retries an upload or report whose reply it never got.
INSERT INTO location_points (vehicle_id, trip_id, route_id, start_date, latitude, longitude, bearing, speed, accuracy, timestamp, driver_id, occupancy_status)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
ON CONFLICT (vehicle_id, driver_id, timestamp) DO NOTHING;

-- name: GetRecentLocations :many
-- route_id and start_date are selected because the feed's TripDescriptor is
-- documented to carry what the driver sent: a seeded vehicle that came back
-- without them would publish a narrower descriptor than it did before the
-- restart, and a route-only vehicle would publish none at all. The vehicle's
-- label is joined in for the same reason: it is the feed's vehicle.label, as
-- the latest report's occupancy_status is the feed's occupancy_status. A
-- deactivated vehicle, or one with no active trip, is left out, so a restart
-- cannot put it back in the feed: the tracker's record of a just-ended trip is
-- in memory only, and seeding would otherwise republish its last report for a
-- full staleness threshold. The latest is by the fix's own timestamp: a
-- backlog a phone uploads after a dead zone (POST /api/v1/locations/history)
-- is received after the live reports, and must not pass for the vehicle's
-- latest position. received_at is selected so a seeded vehicle leaves the feed
-- a staleness threshold after that report reached the server, not after the
-- restart.
SELECT DISTINCT ON (lp.vehicle_id)
    lp.vehicle_id, lp.trip_id, lp.route_id, lp.start_date, lp.latitude, lp.longitude,
    lp.bearing, lp.speed, lp.accuracy, lp.timestamp, lp.driver_id, lp.occupancy_status,
    v.label AS vehicle_label, lp.received_at
FROM location_points lp
JOIN vehicles v ON v.id = lp.vehicle_id AND v.active
WHERE lp.received_at > $1
  AND lp.vehicle_id IN (SELECT vehicle_id FROM trips WHERE status = 'active')
ORDER BY lp.vehicle_id, lp.timestamp DESC, lp.received_at DESC;

-- name: ListUsers :many
-- safety bound; not pagination. Callers that need one page at a time use
-- ListUsersPage. The id tiebreaker makes the order total, so the bound
-- always truncates the same 1000 rows.
SELECT id, name, email, role, active, created_at, updated_at, last_seen_at
FROM users
ORDER BY created_at DESC, id DESC
LIMIT 1000;

-- name: GetUserByID :one
SELECT id, name, email, role, active, created_at, updated_at, last_seen_at
FROM users
WHERE id = $1;

-- name: ListUserNames :many
-- The driver report keeps its drivers by id and names them from here, so a
-- renamed driver has their new name on every day.
SELECT id, name
FROM users
WHERE id = ANY(sqlc.arg(ids)::BIGINT[]);

-- name: GetUserByEmail :one
-- Matches the email in any case, for sign-in and for the CSV import:
-- users_email_lower_key holds lower(email) unique and serves the lookup.
SELECT id, name, email, password_hash, role, active, created_at, updated_at
FROM users
WHERE lower(email) = lower(sqlc.arg(email));

-- name: CreateUser :one
-- Every account is made here, so every stored email is lower-case.
INSERT INTO users (name, email, password_hash, role)
VALUES (sqlc.arg(name), lower(sqlc.arg(email)), sqlc.arg(password_hash), sqlc.arg(role))
RETURNING id, name, email, role, active, created_at, updated_at;

-- name: UpdateUser :one
-- updated_at is maintained by the set_users_updated_at trigger. A role change
-- ends every token issued up to ended_at (sessions_valid_after), unless one
-- already ended later, so giving the old role back later cannot revive them.
-- ended_at is read under GetUserForUpdate's lock from the clock tokens are
-- issued by (Store.now), so a sign-in or refresh it waited for is before it.
-- The role read in the CASE is the row's value before this update. The email
-- is stored lower-case, as CreateUser stores it.
UPDATE users
SET name = sqlc.arg(name), email = lower(sqlc.arg(email)), role = sqlc.arg(role),
    sessions_valid_after = CASE WHEN role <> sqlc.arg(role) THEN GREATEST(sessions_valid_after, sqlc.arg(ended_at)) ELSE sessions_valid_after END
WHERE id = sqlc.arg(id)
RETURNING id, name, email, role, active, created_at, updated_at, last_seen_at;

-- name: DeleteUser :execrows
DELETE FROM users WHERE id = $1;

-- name: SetUserActive :execrows
-- Deactivation ends every token issued up to ended_at (sessions_valid_after),
-- unless one already ended later, so reactivating the user cannot revive them.
-- ended_at as UpdateUser has it.
UPDATE users
SET active = sqlc.arg(active),
    sessions_valid_after = CASE WHEN sqlc.arg(active) THEN sessions_valid_after
        ELSE GREATEST(sessions_valid_after, sqlc.arg(ended_at)) END
WHERE id = sqlc.arg(id);

-- name: UpdateUserPassword :execrows
UPDATE users SET password_hash = $2 WHERE id = $1;

-- name: GetUserCredentials :one
SELECT email, password_hash FROM users WHERE id = $1;

-- name: GetUserPasswordForUpdate :one
-- LockUser's lock, reading the password the change that follows replaces.
SELECT password_hash FROM users WHERE id = $1 FOR UPDATE;

-- name: GetSignInForUpdate :one
-- What a sign-in checked, read under GetUserForUpdate's lock, which waits for
-- every change that ends the account's sign-ins and holds each of them up.
SELECT password_hash, active FROM users WHERE id = $1 FOR NO KEY UPDATE;

-- name: ChangeOwnPassword :exec
-- Ends every token issued up to ended_at (sessions_valid_after), unless one
-- already ended later.
UPDATE users
SET password_hash = sqlc.arg(password_hash),
    sessions_valid_after = GREATEST(sessions_valid_after, sqlc.arg(ended_at))
WHERE id = sqlc.arg(id);

-- name: UpdateUserLastSeen :exec
-- Stamped on every successful sign-in and token refresh. The
-- set_users_updated_at trigger skips a change to last_seen_at alone, so this
-- does not move updated_at. NOW() is the same all through a transaction, so a
-- second stamp in one would change nothing, and the trigger would then fire
-- and move updated_at: the guard leaves that row out instead.
UPDATE users SET last_seen_at = NOW() WHERE id = $1 AND last_seen_at IS DISTINCT FROM NOW();

-- name: LockUser :one
-- Serializes rotation and revocation of one user's refresh tokens. Both take
-- this before reading or writing refresh_tokens, so a revocation cannot run
-- while a rotation is mid-transaction. The users row is the mutex because the
-- row a revoker has to see, the rotation's replacement, does not exist yet. A
-- sign-in takes GetSignInForUpdate's, which waits for this one.
SELECT id FROM users WHERE id = $1 FOR UPDATE;

-- name: LockUserForKeyShare :one
-- StartTrip takes the driver's row before the assignment, the order DeleteUser
-- takes them in (the user, then its cascade into user_vehicles), so a start and
-- a delete queue behind each other instead of deadlocking. KEY SHARE is the
-- lock the trip's foreign key takes on insert anyway.
SELECT id FROM users WHERE id = $1 FOR KEY SHARE;

-- name: CountUsersByRole :one
SELECT COUNT(*) FROM users WHERE role = $1;

-- name: CountActiveUsersByRole :one
SELECT COUNT(*) FROM users WHERE role = $1 AND active = true;

-- name: ListVehicles :many
-- safety bound; not pagination. Callers that need one page at a time use
-- ListVehiclesPage. The id tiebreaker makes the order total, so the bound
-- always truncates the same 1000 rows.
SELECT id, label, agency_tag, active, created_at, updated_at
FROM vehicles
ORDER BY created_at DESC, id DESC
LIMIT 1000;

-- name: ListVehicleIdentities :many
SELECT id, label, agency_tag
FROM vehicles
WHERE id = ANY(sqlc.arg(ids)::TEXT[]);

-- name: GetVehicleByID :one
SELECT id, label, agency_tag, active, created_at, updated_at
FROM vehicles
WHERE id = $1;

-- name: CreateVehicle :execrows
INSERT INTO vehicles (id, label, agency_tag)
VALUES ($1, $2, $3)
ON CONFLICT (id) DO NOTHING;

-- name: UpsertAdminVehicle :one
INSERT INTO vehicles (id, label, agency_tag)
VALUES ($1, $2, $3)
ON CONFLICT (id) DO UPDATE SET label = EXCLUDED.label, agency_tag = EXCLUDED.agency_tag, active = true, updated_at = NOW()
RETURNING id, label, agency_tag, active, created_at, updated_at;

-- name: CheckUserVehicleAssignment :one
SELECT user_id, vehicle_id
FROM user_vehicles
WHERE user_id = $1 AND vehicle_id = $2;

-- name: ListTripSpans :many
-- When a driver ran trips on a vehicle that had not ended before a time.
SELECT start_time, end_time
FROM trips
WHERE user_id = sqlc.arg(user_id) AND vehicle_id = sqlc.arg(vehicle_id)
  AND (end_time IS NULL OR end_time >= sqlc.arg(ended_since));

-- name: ListAssignmentRoster :many
SELECT u.email AS driver_email, u.name AS driver_name, u.active AS driver_active,
       v.id AS vehicle_id, v.label AS vehicle_label, v.agency_tag, v.active AS vehicle_active
FROM user_vehicles uv
JOIN users u ON u.id = uv.user_id
JOIN vehicles v ON v.id = uv.vehicle_id
WHERE u.role IN ('admin', 'driver')
ORDER BY u.email, v.id;

-- name: CheckUserVehicleAssignmentForShare :one
-- FOR SHARE makes an unassign wait until the caller's transaction commits, so
-- the unassign sees a trip the caller starts and refuses, rather than leaving
-- a running trip on a vehicle the driver is no longer assigned to.
SELECT user_id, vehicle_id
FROM user_vehicles
WHERE user_id = $1 AND vehicle_id = $2
FOR SHARE;

-- name: GetLocationAuthorization :one
-- One round trip answers every question the location ingest asks before it
-- accepts a report, and what the feed publishes from it: the vehicle's label
-- and when its trip started. No row means the vehicle does not exist. A
-- driver has at most one active trip (idx_trips_one_active_per_user), so the
-- join adds at most one row.
SELECT
    v.active AS vehicle_active,
    v.label AS vehicle_label,
    EXISTS (
        SELECT 1 FROM user_vehicles uv
        WHERE uv.user_id = sqlc.arg(user_id) AND uv.vehicle_id = v.id
    )::boolean AS assigned,
    (t.id IS NOT NULL)::boolean AS has_active_trip,
    COALESCE(t.id, 0)::bigint AS trip_id,
    COALESCE(t.route_id, '')::text AS trip_route_id,
    COALESCE(t.gtfs_trip_id, '')::text AS trip_gtfs_trip_id,
    t.start_time AS trip_start_time
FROM vehicles v
LEFT JOIN trips t
    ON t.vehicle_id = v.id AND t.user_id = sqlc.arg(user_id) AND t.status = 'active'
WHERE v.id = sqlc.arg(vehicle_id);

-- name: GetVehicleActiveForShare :one
-- FOR SHARE holds off a concurrent deactivation until the caller's
-- transaction commits, so a trip or assignment never lands on a vehicle that
-- was deactivated while it was being checked.
SELECT active FROM vehicles WHERE id = $1 FOR SHARE;

-- name: GetVehicleActiveForNoKeyUpdate :one
-- FOR NO KEY UPDATE serializes StartTrip calls on the same vehicle so trips.id
-- order matches trip lifecycle order, without blocking SaveLocation's KEY SHARE
-- foreign-key check on vehicles.
SELECT active FROM vehicles WHERE id = $1 FOR NO KEY UPDATE;

-- name: GetActiveTripByVehicle :one
SELECT id, user_id FROM trips WHERE vehicle_id = $1 AND status = 'active';

-- name: GetActiveTripByUser :one
SELECT id, user_id, vehicle_id, route_id, gtfs_trip_id, start_time, end_time, status, created_at, updated_at
FROM trips
WHERE user_id = $1 AND status = 'active';

-- name: StartTrip :one
INSERT INTO trips (user_id, vehicle_id, route_id, gtfs_trip_id)
VALUES ($1, $2, $3, $4)
RETURNING id, user_id, vehicle_id, route_id, gtfs_trip_id, start_time, end_time, status, created_at, updated_at;

-- name: EndTrip :one
-- end_time is when the phone says the driver ended the trip, or NULL for now.
-- It is kept between the trip's start and now: the start is the server's clock
-- and the end the phone's, so a short trip on a phone running behind could
-- otherwise end before it began.
UPDATE trips
SET status = 'completed', end_time = GREATEST(start_time, LEAST(sqlc.narg(end_time)::timestamptz, NOW()))
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id) AND status = 'active'
RETURNING vehicle_id;

-- name: EndTripByID :execrows
UPDATE trips
SET status = 'completed', end_time = NOW()
WHERE id = $1 AND status = 'active';

-- name: AssignUserVehicle :one
INSERT INTO user_vehicles (user_id, vehicle_id)
VALUES ($1, $2)
RETURNING user_id, vehicle_id, created_at;

-- name: UnassignUserVehicle :execrows
DELETE FROM user_vehicles
WHERE user_id = $1 AND vehicle_id = $2;

-- name: UnassignAllUserVehicles :many
-- A change to viewer's unassign. No LIMIT: every vehicle goes, and each one
-- it returns gets its own row in the audit log.
WITH dropped AS (
    DELETE FROM user_vehicles
    WHERE user_id = $1
    RETURNING vehicle_id, created_at
)
SELECT vehicle_id FROM dropped
ORDER BY created_at DESC, vehicle_id;

-- name: ListVehiclesByUser :many
-- safety bound; not pagination
SELECT user_id, vehicle_id, created_at
FROM user_vehicles
WHERE user_id = $1
ORDER BY created_at DESC
LIMIT 1000;

-- name: ListUserVehicleIDsAmong :many
-- Which of these vehicles the user is assigned. No LIMIT: the list bounds it.
SELECT vehicle_id
FROM user_vehicles
WHERE user_id = @user_id AND vehicle_id = ANY(@vehicle_ids::TEXT[]);

-- name: ListUsersByVehicle :many
-- safety bound; not pagination
SELECT user_id, vehicle_id, created_at
FROM user_vehicles
WHERE vehicle_id = $1
ORDER BY created_at DESC
LIMIT 1000;

-- name: ListActiveVehiclesByUser :many
-- Driver-facing: active vehicles assigned to a user. LIMIT is a safety bound, not pagination.
SELECT v.id, v.label, v.agency_tag, v.active, v.created_at, v.updated_at
FROM vehicles v
JOIN user_vehicles uv ON uv.vehicle_id = v.id
WHERE uv.user_id = $1 AND v.active = TRUE
ORDER BY v.label, v.id
LIMIT 1000;

-- name: GetLocationHistory :many
SELECT id, latitude, longitude, bearing, speed, accuracy, timestamp, trip_id, received_at
FROM location_points
WHERE vehicle_id = sqlc.arg(vehicle_id)
  AND timestamp >= sqlc.arg(window_start)::bigint
  AND timestamp <= sqlc.arg(window_end)::bigint
  AND (sqlc.arg(before_id)::bigint = 0 OR timestamp < sqlc.arg(window_end) OR id < sqlc.arg(before_id))
ORDER BY timestamp DESC, id DESC
LIMIT sqlc.arg(page_size)::int;

-- name: VehicleExists :one
SELECT EXISTS(SELECT 1 FROM vehicles WHERE id = $1);

-- name: UpdateVehicleInfo :execrows
UPDATE vehicles SET label = $2, agency_tag = $3, updated_at = NOW() WHERE id = $1;

-- name: SetVehicleActive :execrows
UPDATE vehicles SET active = $2, updated_at = NOW() WHERE id = $1;

-- name: CountActiveVehicles :one
SELECT COUNT(*) FROM vehicles WHERE active = true;

-- name: CountActiveTrips :one
SELECT COUNT(*) FROM trips WHERE status = 'active';

-- name: GetTripSummary :one
SELECT t.id, t.vehicle_id, v.label AS vehicle_label, t.user_id, u.name AS driver_name,
       t.route_id, t.gtfs_trip_id, t.start_time, t.end_time, t.status
FROM trips t
JOIN users u ON u.id = t.user_id
JOIN vehicles v ON v.id = t.vehicle_id
WHERE t.id = $1;

-- name: ListTrails :many
-- The trails of the trips with these ids, in id order, each in the order
-- driven and capped at 10000 points of its own. This bounded batch query is
-- used by Analytics and ClaimTripsToLearn, and by the trip-detail page for a
-- trip with more than one page of reports; the page's replay uses the paginated
-- ListTripLocationPage query below. ClaimTripsToLearn repeats the
-- window below to tell whether a trail reaches its trip's end. Keep eligibility
-- in sync with ClaimTripsToLearn, ListTripLocationPage,
-- ListTripLocationTimestampCounts and ListTripLocationExport.
-- Trail derivation per spec §4.5: location_points.trip_id is a client string,
-- not trips.id, so trail points are matched by vehicle + driver + time window.
-- A live point is in the window when it was recorded after the trip started
-- and either received during the trip or recorded before the second it ended
-- in, so a fix from the trip before, uploaded within five minutes once this
-- trip has begun, lands in that trip and not in this one. A fix stamped with
-- the second the trip ended in may be from after the end, so it counts only if
-- it was received before the end. A backlog point, one
-- received more than five minutes after the phone recorded it
-- (model.MaxTimestampSkew: a live report that late is refused, so only
-- POST /api/v1/locations/history stores one), is placed only by when it was
-- recorded, so a dead zone uploaded later, even during the next trip, lands in
-- the trail where it was driven and in no other. The start is floored
-- because timestamp is whole seconds and a fix from the trip's first second
-- must still count. The upper bound is five minutes past the second the trip
-- ended in, or now for a trip still running: a report dated more than
-- model.MaxTimestampSkew ahead of the server's clock is refused, and received_at is
-- stamped after that check, so a live point received by the end is dated no
-- later unless the database's clock runs behind the server's, and a fix dated
-- later was not driven on this trip either way. Both bounds stand outside the
-- OR, and are bigint like timestamp, so that
-- idx_location_points_vehicle_driver_timestamp reads only the trip's window
-- and not every point the vehicle and driver ever stored.
SELECT t.id AS trip_record_id, p.id AS location_point_id,
       p.latitude, p.longitude, p.bearing, p.speed, p.accuracy,
       p.timestamp, p.trip_id, p.received_at
FROM trips t
CROSS JOIN LATERAL (
    SELECT lp.id, lp.latitude, lp.longitude, lp.bearing, lp.speed, lp.accuracy,
           lp.timestamp, lp.trip_id, lp.received_at
    FROM location_points lp
    WHERE lp.vehicle_id = t.vehicle_id
      AND lp.driver_id = t.user_id::text
      AND lp.timestamp >= FLOOR(EXTRACT(EPOCH FROM t.start_time))::bigint
      AND lp.timestamp <= FLOOR(EXTRACT(EPOCH FROM COALESCE(t.end_time, NOW())))::bigint + 300
      AND (
        (lp.received_at >= t.start_time
            AND (lp.received_at <= COALESCE(t.end_time, NOW())
                OR lp.timestamp < FLOOR(EXTRACT(EPOCH FROM t.end_time)))
            AND lp.received_at <= to_timestamp(lp.timestamp) + interval '5 minutes')
        OR (lp.received_at > to_timestamp(lp.timestamp) + interval '5 minutes'
            AND lp.timestamp <= EXTRACT(EPOCH FROM COALESCE(t.end_time, NOW())))
      )
    ORDER BY lp.timestamp ASC, lp.received_at ASC, lp.id ASC
    LIMIT 10000
) p
WHERE t.id = ANY(sqlc.arg('trip_ids')::bigint[])
ORDER BY t.id, p.timestamp, p.received_at, p.id;

-- name: ListTripLocationPage :many
-- One bounded page of a single trip's eligible location reports. Keep the
-- eligibility predicates in sync with ListTrails, ListTripLocationExport and
-- ListTripLocationTimestampCounts.
SELECT lp.id, lp.latitude, lp.longitude, lp.bearing, lp.speed, lp.accuracy,
       lp.timestamp, lp.trip_id, lp.received_at
FROM trips t
JOIN location_points lp
  ON lp.vehicle_id = t.vehicle_id
 AND lp.driver_id = t.user_id::text
 AND lp.timestamp >= FLOOR(EXTRACT(EPOCH FROM t.start_time))::bigint
 AND lp.timestamp <= FLOOR(EXTRACT(EPOCH FROM COALESCE(t.end_time, NOW())))::bigint + 300
 AND (
   (lp.received_at >= t.start_time
       AND (lp.received_at <= COALESCE(t.end_time, NOW())
           OR lp.timestamp < FLOOR(EXTRACT(EPOCH FROM t.end_time)))
       AND lp.received_at <= to_timestamp(lp.timestamp) + interval '5 minutes')
   OR (lp.received_at > to_timestamp(lp.timestamp) + interval '5 minutes'
       AND lp.timestamp <= EXTRACT(EPOCH FROM COALESCE(t.end_time, NOW())))
 )
WHERE t.id = sqlc.arg('trip_id')
  AND ROW(lp.timestamp, lp.received_at, lp.id) >
      ROW(sqlc.arg('after_timestamp')::bigint,
          sqlc.arg('after_received_at')::timestamptz,
          sqlc.arg('after_id')::bigint)
ORDER BY lp.timestamp ASC, lp.received_at ASC, lp.id ASC
LIMIT sqlc.arg('page_limit');

-- name: ListTripLocationExport :many
-- A bounded CSV export of a single trip, newest reports first. Use the same
-- vehicle, driver and live/backlog time window as ListTripLocationPage.
SELECT lp.latitude, lp.longitude, lp.bearing, lp.speed, lp.accuracy,
       lp.timestamp, lp.trip_id, lp.received_at
FROM trips t
JOIN location_points lp
  ON lp.vehicle_id = t.vehicle_id
 AND lp.driver_id = t.user_id::text
 AND lp.timestamp >= FLOOR(EXTRACT(EPOCH FROM t.start_time))::bigint
 AND lp.timestamp <= FLOOR(EXTRACT(EPOCH FROM COALESCE(t.end_time, NOW())))::bigint + 300
 AND (
   (lp.received_at >= t.start_time
       AND (lp.received_at <= COALESCE(t.end_time, NOW())
           OR lp.timestamp < FLOOR(EXTRACT(EPOCH FROM t.end_time)))
       AND lp.received_at <= to_timestamp(lp.timestamp) + interval '5 minutes')
   OR (lp.received_at > to_timestamp(lp.timestamp) + interval '5 minutes'
       AND lp.timestamp <= EXTRACT(EPOCH FROM COALESCE(t.end_time, NOW())))
 )
WHERE t.id = sqlc.arg('trip_id')
  AND lp.timestamp BETWEEN sqlc.arg('from_timestamp')::bigint AND sqlc.arg('to_timestamp')::bigint
ORDER BY lp.timestamp DESC, lp.received_at DESC, lp.id DESC
LIMIT sqlc.arg('page_limit');

-- name: ListTripLocationTimestampCounts :many
-- Counts eligible location reports per timestamp second for a single trip,
-- ordered chronologically, so long trips can be partitioned into bounded CSV
-- windows without loading every full location row into memory. Keep the
-- eligibility predicates in sync with ListTrails, ListTripLocationPage and
-- ListTripLocationExport.
SELECT lp.timestamp, COUNT(*)::bigint AS report_count
FROM trips t
JOIN location_points lp
  ON lp.vehicle_id = t.vehicle_id
 AND lp.driver_id = t.user_id::text
 AND lp.timestamp >= FLOOR(EXTRACT(EPOCH FROM t.start_time))::bigint
 AND lp.timestamp <= FLOOR(EXTRACT(EPOCH FROM COALESCE(t.end_time, NOW())))::bigint + 300
 AND (
   (lp.received_at >= t.start_time
       AND (lp.received_at <= COALESCE(t.end_time, NOW())
           OR lp.timestamp < FLOOR(EXTRACT(EPOCH FROM t.end_time)))
       AND lp.received_at <= to_timestamp(lp.timestamp) + interval '5 minutes')
   OR (lp.received_at > to_timestamp(lp.timestamp) + interval '5 minutes'
       AND lp.timestamp <= EXTRACT(EPOCH FROM COALESCE(t.end_time, NOW())))
 )
WHERE t.id = sqlc.arg('trip_id')
GROUP BY lp.timestamp
ORDER BY lp.timestamp ASC;

-- name: ListTripLocationUpdates :many
-- Recent points for an active trip, ordered by database insertion identity.
-- The browser sends the last successful refresh time minus a 15-minute overlap,
-- starts each refresh at after_id=0, and deduplicates by point ID. The overlap
-- catches delayed uploads with old report timestamps and rows from concurrently
-- committing history batches whose BIGSERIAL IDs may have been allocated before
-- a later committed row. Keeping the cutoff client-relative also catches up
-- after a tab has been hidden for longer than the overlap window.
SELECT lp.id, lp.latitude, lp.longitude, lp.bearing, lp.speed, lp.accuracy,
       lp.timestamp, lp.trip_id, lp.received_at
FROM trips t
JOIN location_points lp
  ON lp.vehicle_id = t.vehicle_id
 AND lp.driver_id = t.user_id::text
 AND lp.timestamp >= FLOOR(EXTRACT(EPOCH FROM t.start_time))::bigint
 AND lp.timestamp <= FLOOR(EXTRACT(EPOCH FROM COALESCE(t.end_time, NOW())))::bigint + 300
 AND (
   (lp.received_at >= t.start_time
       AND (lp.received_at <= COALESCE(t.end_time, NOW())
           OR lp.timestamp < FLOOR(EXTRACT(EPOCH FROM t.end_time)))
       AND lp.received_at <= to_timestamp(lp.timestamp) + interval '5 minutes')
   OR (lp.received_at > to_timestamp(lp.timestamp) + interval '5 minutes'
       AND lp.timestamp <= EXTRACT(EPOCH FROM COALESCE(t.end_time, NOW())))
 )
WHERE t.id = sqlc.arg('trip_id')
  AND lp.received_at >= sqlc.arg('received_after')::timestamptz - interval '15 minutes'
  AND lp.id > sqlc.arg('after_id')
ORDER BY lp.id ASC
LIMIT sqlc.arg('page_limit');

-- name: ListActiveTripsByVehicle :many
-- idx_trips_one_active_per_vehicle allows one active trip per vehicle; the
-- DISTINCT ON keeps the answer to one row per vehicle regardless.
SELECT DISTINCT ON (t.vehicle_id)
       t.vehicle_id, t.id, t.route_id, t.gtfs_trip_id, t.user_id, t.start_time, u.name AS driver_name
FROM trips t
JOIN users u ON u.id = t.user_id
WHERE t.status = 'active'
ORDER BY t.vehicle_id, t.start_time DESC;

-- name: DeleteLocationPointsBefore :execrows
-- Batched retention delete. The ctid subquery bounds each statement so a large
-- backlog is removed over many small transactions instead of one long lock.
DELETE FROM location_points
WHERE ctid IN (
    SELECT expired.ctid FROM location_points AS expired
    WHERE expired.received_at < sqlc.arg('cutoff')
    ORDER BY expired.received_at
    LIMIT sqlc.arg('batch_size')
);

-- name: UpsertRider :one
INSERT INTO riders (id, installation_id, platform, app_id, app_version)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (installation_id) DO UPDATE
  SET last_seen_at = NOW(), app_version = EXCLUDED.app_version, platform = EXCLUDED.platform, app_id = EXCLUDED.app_id
RETURNING sqlc.embed(riders), (xmax = 0) AS created;

-- name: GetRider :one
SELECT * FROM riders WHERE id = $1;

-- name: TouchRider :exec
UPDATE riders SET last_seen_at = NOW() WHERE id = $1;

-- name: ApplyRideOutcome :one
UPDATE riders SET
  score = LEAST(10, GREATEST(-10, score + $2)),
  rides_total = rides_total + 1,
  rides_corroborated = rides_corroborated + $3,
  rides_rejected = rides_rejected + $4,
  last_seen_at = NOW()
WHERE id = $1
RETURNING *;

-- name: SetRiderTier :exec
UPDATE riders SET tier = $2 WHERE id = $1;

-- name: CountRidersByTier :many
SELECT tier, COUNT(*) AS count FROM riders GROUP BY tier;

-- name: InsertRide :one
INSERT INTO rides (id, rider_id, trip_id, start_date, route_id, vehicle_id, boarding_stop_id, destination_stop_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;

-- name: GetRide :one
SELECT * FROM rides WHERE id = $1;

-- Returns the affected-row count so a batch that lands after the ride ended
-- rolls back rather than committing points the InsertRidePoint guard already
-- dropped, leaving the counters describing a ride nobody can add to.
-- name: UpdateRideProgress :execrows
UPDATE rides SET state = $2, corroborated = $3, points_total = $4, points_matched = $5,
  points_corroborated = $6, points_contradicted = $7, updated_at = NOW()
WHERE id = $1 AND status = 'active';

-- Used by startup recovery when writing retained points for a ride that may
-- have already been closed by EndAllActiveRides on a previous start (#1125).
-- name: UpdateRecoveredRideProgress :execrows
UPDATE rides SET state = $2, corroborated = $3, points_total = $4, points_matched = $5,
  points_corroborated = $6, points_contradicted = $7, updated_at = NOW()
WHERE id = $1;

-- Returning the rider is what makes ending a ride one round trip: no row came
-- back means the ride was not active, and the id is the one whose reputation
-- the outcome is applied to.
-- name: EndRide :one
UPDATE rides SET status = 'ended', ended_at = NOW(), end_reason = $2, state = $3, corroborated = $4,
  points_total = $5, points_matched = $6, points_corroborated = $7, points_contradicted = $8, updated_at = NOW()
WHERE id = $1 AND status = 'active'
RETURNING rider_id;

-- name: EndAllActiveRides :execrows
UPDATE rides SET status = 'ended', ended_at = NOW(), end_reason = $1, updated_at = NOW() WHERE status = 'active';

-- started_at alone is not a total order, so two rides sharing one can swap
-- between pages and be listed twice or not at all; id breaks the tie.
-- name: ListRides :many
SELECT * FROM rides WHERE status = $1 ORDER BY started_at DESC, id DESC LIMIT $2 OFFSET $3;

-- name: ListRidesOfAnyStatus :many
SELECT * FROM rides ORDER BY started_at DESC, id DESC LIMIT $1 OFFSET $2;

-- name: SearchRideHistory :many
SELECT * FROM rides
WHERE (sqlc.arg(status)::text = '' OR status = sqlc.arg(status))
  AND (sqlc.arg(route_id)::text = '' OR route_id = sqlc.arg(route_id))
  AND (sqlc.arg(end_reason)::text = '' OR end_reason = sqlc.arg(end_reason))
ORDER BY started_at DESC, id DESC
LIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);

-- A day's trips are its distinct trip_ids: two riders on one trip cover it
-- once. Ranged on start_date, so idx_rides_start_date reads only the period.
-- name: CountRidesByServiceDay :many
SELECT start_date,
       COUNT(*)::int AS rides,
       COUNT(DISTINCT trip_id)::int AS trips,
       SUM(points_matched)::bigint AS points_matched,
       SUM(points_total)::bigint AS points_total
FROM rides
WHERE start_date BETWEEN sqlc.arg('first_date') AND sqlc.arg('last_date')
GROUP BY start_date
ORDER BY start_date;

-- Points are appended in one pgx batch per request. The EXISTS guard keeps a
-- late batch from appending points to a ride that has already ended, matching
-- the "status = 'active'" guard on UpdateRideProgress.
-- name: InsertRidePoint :batchexec
INSERT INTO ride_points (ride_id, latitude, longitude, accuracy, speed, bearing, timestamp, outcome, corroboration,
  along_shape, distance_to_shape, schedule_deviation_seconds)
SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12
WHERE EXISTS (SELECT 1 FROM rides WHERE id = $1 AND status = 'active')
ON CONFLICT (ride_id, timestamp) DO NOTHING;

-- Retained batches recovered after a restart may belong to a ride that
-- EndAllActiveRides has already closed. Inserting points for an existing ride
-- (active or ended) ensures those points are not lost when recovery retries (#1125).
-- name: InsertRecoveredRidePoint :batchexec
INSERT INTO ride_points (ride_id, latitude, longitude, accuracy, speed, bearing, timestamp, outcome, corroboration,
  along_shape, distance_to_shape, schedule_deviation_seconds)
SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12
WHERE EXISTS (SELECT 1 FROM rides WHERE id = $1)
ON CONFLICT (ride_id, timestamp) DO NOTHING;

-- name: CountRidePointsForRide :one
SELECT COUNT(*) FROM ride_points WHERE ride_id = $1;

-- name: DeleteRidePointsBefore :execrows
DELETE FROM ride_points WHERE received_at < $1;

-- name: GetAPIKeyByHash :one
-- Inactive keys are returned too: the middleware distinguishes a revoked key
-- from an unknown one.
SELECT id, name, key_hash, active, last_used_at, created_at, updated_at
FROM api_keys
WHERE key_hash = $1;

-- name: UpdateAPIKeyLastUsed :exec
UPDATE api_keys
SET last_used_at = NOW()
WHERE id = $1;

-- name: CreateAPIKey :one
INSERT INTO api_keys (name, key_hash)
VALUES ($1, $2)
RETURNING id, name, key_hash, active, last_used_at, created_at, updated_at;

-- name: ListAPIKeysPage :many
-- One page of keys, newest first, for the admin page and the admin API. The id
-- tiebreaker makes the order total, so a key created in the same instant as
-- another cannot be on two pages or none.
SELECT id, name, key_hash, active, last_used_at, created_at, updated_at
FROM api_keys
ORDER BY created_at DESC, id DESC
LIMIT $1 OFFSET $2;

-- name: DeactivateAPIKey :execrows
UPDATE api_keys
SET active = false, updated_at = NOW()
WHERE id = $1;

-- name: CountActiveAPIKeys :one
SELECT COUNT(*) FROM api_keys WHERE active = true;

-- name: RevokeToken :execrows
-- Idempotent: logging out twice must not error, and the second adds no row,
-- which is how the audit log records one sign-out.
INSERT INTO revoked_tokens (jti, user_id, expires_at)
VALUES ($1, $2, $3)
ON CONFLICT (jti) DO NOTHING;

-- name: IsTokenRevoked :one
SELECT EXISTS(SELECT 1 FROM revoked_tokens WHERE jti = $1);

-- name: DeleteExpiredRevocations :execrows
-- idx_revoked_tokens_expires_at serves it. The caller's cutoff is a while after
-- the tokens expired (revocationGrace).
DELETE FROM revoked_tokens WHERE expires_at < sqlc.arg(cutoff);

-- name: CreateRefreshToken :exec
INSERT INTO refresh_tokens (token_hash, user_id, expires_at)
VALUES ($1, $2, $3);

-- name: GetRefreshTokenByHash :one
SELECT id, token_hash, user_id, expires_at, used_at, created_at
FROM refresh_tokens
WHERE token_hash = $1;

-- name: MarkRefreshTokenUsed :execrows
-- The used_at IS NULL guard makes consumption a compare-and-set: two
-- concurrent refreshes with the same token both read an unused row, but only
-- one updates it. Zero rows affected means this caller lost that race.
UPDATE refresh_tokens
SET used_at = NOW()
WHERE id = $1 AND used_at IS NULL;

-- name: DeleteRefreshTokensForUser :exec
DELETE FROM refresh_tokens WHERE user_id = $1;

-- name: DeleteOtherRefreshTokensForUser :exec
DELETE FROM refresh_tokens WHERE user_id = $1 AND token_hash <> $2;

-- name: DeleteExpiredRefreshTokens :execrows
-- Garbage collection, not retention policy: the refresh handler rejects a
-- token past expires_at whether or not its row exists, so deleting it cannot
-- make any token usable or unusable. Used rows need no rule of their own: a
-- consumed row is worth keeping only so a replay reads as reuse rather than
-- as unknown, and this predicate already keeps it until expires_at.
DELETE FROM refresh_tokens WHERE expires_at < sqlc.arg('cutoff');

-- name: GetGTFSFeedCache :one
SELECT source, body, fetched_at FROM gtfs_feed_cache WHERE id = 1;

-- name: GetGTFSFeedCacheDigest :one
SELECT source, sha256 FROM gtfs_feed_cache WHERE id = 1;

-- name: UpsertGTFSFeedCache :exec
INSERT INTO gtfs_feed_cache (id, source, body, sha256, fetched_at)
VALUES (1, $1, $2, $3, NOW())
ON CONFLICT (id) DO UPDATE
SET source = EXCLUDED.source, body = EXCLUDED.body, sha256 = EXCLUDED.sha256, fetched_at = NOW();

-- name: IsUserActiveInRole :one
-- A token's role claim is fixed when it is issued, so a user whose role has
-- changed since no longer holds the role the token claims. A token issued
-- before sessions_valid_after was ended by a deactivation, a role change or the
-- user's own password change, and stays ended, whatever the user's active flag
-- and role are now.
SELECT EXISTS (
    SELECT 1 FROM users
    WHERE id = sqlc.arg(id) AND active AND role = sqlc.arg(role)
      AND (sessions_valid_after IS NULL OR sessions_valid_after < sqlc.arg(issued_at))
);

-- name: RecordImportConfirmation :execrows
-- No row is inserted for a signature already recorded: that preview was
-- imported.
INSERT INTO import_confirmations (signature, expires_at)
VALUES (sqlc.arg(signature), sqlc.arg(expires_at))
ON CONFLICT (signature) DO NOTHING;

-- name: DeleteImportConfirmationsBefore :exec
DELETE FROM import_confirmations WHERE expires_at < sqlc.arg(cutoff);

-- name: RaiseAlert :one
-- An alert already open, one the server was watching when it restarted,
-- keeps its row and the time it was raised. The update changes nothing: it is
-- there so RETURNING gives that row's id.
INSERT INTO alert_history (kind, vehicle_id, trip_id, gtfs_trip_id, route_id, raised_at)
VALUES (sqlc.arg(kind), sqlc.arg(vehicle_id), sqlc.arg(trip_id), sqlc.arg(gtfs_trip_id), sqlc.arg(route_id), sqlc.arg(raised_at))
ON CONFLICT (trip_id, kind, gtfs_trip_id) WHERE cleared_at IS NULL
DO UPDATE SET raised_at = alert_history.raised_at
RETURNING id;

-- name: ClearAlert :exec
UPDATE alert_history SET cleared_at = sqlc.arg(cleared_at)
WHERE id = sqlc.arg(id) AND cleared_at IS NULL;

-- name: ClearAlertsLeftOpen :execrows
-- Clears every open alert but the ones in keep: after a restart, the alerts
-- the server was watching that have not come back.
UPDATE alert_history SET cleared_at = sqlc.arg(cleared_at)
WHERE cleared_at IS NULL AND NOT (id = ANY(sqlc.arg(keep)::BIGINT[]));

-- name: DeleteClearedAlertsBefore :execrows
-- An open alert is kept, however old: the server is still watching it.
DELETE FROM alert_history WHERE cleared_at < sqlc.arg(cutoff);

-- name: ListTripAlerts :many
-- A not_started alert names the vehicle's preceding trip even though it
-- concerns the next scheduled trip.
SELECT kind, route_id, raised_at, cleared_at
FROM alert_history
WHERE trip_id = sqlc.arg(trip_id)
  AND raised_at BETWEEN sqlc.arg(started_at) AND sqlc.arg(ended_at)
  AND kind <> 'not_started'
ORDER BY raised_at, id;

-- name: ListServiceDayTotals :many
SELECT service_date, on_time_early_s, on_time_late_s, totals
FROM service_day_totals
WHERE service_date BETWEEN sqlc.arg(first_date) AND sqlc.arg(last_date)
ORDER BY service_date;

-- name: SaveServiceDayTotals :exec
-- A day worked out again, under another on-time window, replaces its row.
INSERT INTO service_day_totals (service_date, on_time_early_s, on_time_late_s, totals)
VALUES (sqlc.arg(service_date), sqlc.arg(on_time_early_s), sqlc.arg(on_time_late_s), sqlc.arg(totals))
ON CONFLICT (service_date) DO UPDATE
SET on_time_early_s = EXCLUDED.on_time_early_s, on_time_late_s = EXCLUDED.on_time_late_s,
    totals = EXCLUDED.totals, written_at = now();

-- name: DeleteServiceDayTotalsBefore :execrows
DELETE FROM service_day_totals WHERE service_date < sqlc.arg(cutoff);

-- name: ListFeedHealthHours :many
SELECT hour, reports_accepted, reports_ignored, reports_invalid, reports_unauthorized, reports_rate_limited,
       reports_server_error, feed_served, feed_refused, feed_invalid, feed_server_error, vehicles
FROM feed_health_hours
WHERE hour BETWEEN sqlc.arg(first_hour) AND sqlc.arg(last_hour)
ORDER BY hour;

-- name: SaveFeedHealthHour :exec
-- An hour saved again replaces its row: a server started in an hour already
-- saved carries on from the row's counts, so its own include them.
INSERT INTO feed_health_hours (hour, reports_accepted, reports_ignored, reports_invalid, reports_unauthorized,
    reports_rate_limited, reports_server_error, feed_served, feed_refused, feed_invalid,
    feed_server_error, vehicles)
VALUES (sqlc.arg(hour), sqlc.arg(reports_accepted), sqlc.arg(reports_ignored), sqlc.arg(reports_invalid),
    sqlc.arg(reports_unauthorized), sqlc.arg(reports_rate_limited), sqlc.arg(reports_server_error),
    sqlc.arg(feed_served), sqlc.arg(feed_refused), sqlc.arg(feed_invalid), sqlc.arg(feed_server_error),
    sqlc.arg(vehicles))
ON CONFLICT (hour) DO UPDATE
SET reports_accepted = EXCLUDED.reports_accepted, reports_ignored = EXCLUDED.reports_ignored,
    reports_invalid = EXCLUDED.reports_invalid,
    reports_unauthorized = EXCLUDED.reports_unauthorized, reports_rate_limited = EXCLUDED.reports_rate_limited,
    reports_server_error = EXCLUDED.reports_server_error, feed_served = EXCLUDED.feed_served,
    feed_refused = EXCLUDED.feed_refused, feed_invalid = EXCLUDED.feed_invalid,
    feed_server_error = EXCLUDED.feed_server_error, vehicles = EXCLUDED.vehicles;

-- name: DeleteFeedHealthHoursBefore :execrows
DELETE FROM feed_health_hours WHERE hour < sqlc.arg(cutoff);

-- name: GetVehicleForUpdate :one
-- Locks the vehicle for the rest of the transaction, so the fields read here
-- are the ones the change that follows replaces. NO KEY UPDATE holds off any
-- other change to the row as FOR UPDATE would, but lets through the KEY SHARE
-- lock a foreign key check takes, so inserting a row that points at the
-- vehicle does not wait for the admin's change to commit. None of the changes
-- that follow rewrites the id.
SELECT label, agency_tag, active FROM vehicles WHERE id = $1 FOR NO KEY UPDATE;

-- name: GetUserForUpdate :one
-- Locks the user for the rest of the transaction, against LockUser too, and
-- reads the fields the change that follows replaces. NO KEY UPDATE for the
-- reason GetVehicleForUpdate gives: a trip or assignment for the user does not
-- wait. DeleteUser's DELETE takes the full lock when it runs.
SELECT name, email, role, active FROM users WHERE id = $1 FOR NO KEY UPDATE;

-- name: GetAPIKeyForUpdate :one
SELECT name, active FROM api_keys WHERE id = $1 FOR NO KEY UPDATE;

-- name: InsertAuditEntry :exec
-- actor_email is the admin's email when the change is made. The one the
-- session carries is the one they signed in with, which an email change does
-- not end, so it stands in only for an account that is gone.
INSERT INTO audit_log (actor_id, actor_email, actor_ip, object_type, object_id, action, before, after)
VALUES (sqlc.narg(actor_id),
    COALESCE((SELECT email FROM users WHERE id = sqlc.narg(actor_id)), sqlc.arg(actor_email)::TEXT),
    sqlc.arg(actor_ip), sqlc.arg(object_type),
    sqlc.arg(object_id), sqlc.arg(action), sqlc.narg(before), sqlc.narg(after));

-- name: ListAuditEntries :many
-- One page of the audit log, newest first, narrowed to one kind of object, one
-- object of that kind, what one account did, or inclusive dates.
-- account_name is the name the account a row is about, or the session it
-- records, has now: '' for a row about something else, or about an account
-- since deleted.
SELECT a.id, a.at, a.actor_id, a.actor_email, a.actor_ip, a.object_type, a.object_id, a.action,
       a.before, a.after, COALESCE(u.name, '')::TEXT AS account_name
FROM audit_log a
LEFT JOIN users u ON a.object_type IN ('user', 'session') AND u.id::TEXT = a.object_id
WHERE (sqlc.narg(object_type)::TEXT IS NULL OR a.object_type = sqlc.narg(object_type))
  AND (sqlc.narg(object_id)::TEXT IS NULL OR a.object_id = sqlc.narg(object_id))
  AND (sqlc.narg(actor_id)::BIGINT IS NULL OR a.actor_id = sqlc.narg(actor_id))
  AND (sqlc.narg(from_date)::DATE IS NULL OR (a.at AT TIME ZONE sqlc.arg(timezone)::TEXT)::DATE >= sqlc.narg(from_date))
  AND (sqlc.narg(through_date)::DATE IS NULL OR (a.at AT TIME ZONE sqlc.arg(timezone)::TEXT)::DATE <= sqlc.narg(through_date))
ORDER BY a.id DESC
LIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);

-- name: DeleteAuditEntriesBefore :execrows
-- AUDIT_LOG_RETENTION_PERIOD's sweep. The table's trigger refuses UPDATE
-- only, so a row is never rewritten but can be deleted once it is old enough.
DELETE FROM audit_log WHERE at < sqlc.arg(cutoff);

-- name: CreateRiderNotice :one
INSERT INTO rider_notices (effect, cause, header, description, url, starts_at, ends_at, language, translations)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING id, effect, cause, header, description, url, starts_at, ends_at, ended_at, created_at, updated_at, language, translations;

-- name: AddRiderNoticeTarget :exec
INSERT INTO rider_notice_targets (notice_id, position, route_id, stop_id)
VALUES ($1, $2, $3, $4);

-- name: DeleteRiderNoticeTargets :exec
DELETE FROM rider_notice_targets WHERE notice_id = $1;

-- name: GetRiderNoticeForUpdate :one
-- Locks the notice for the rest of the transaction, so two changes to it
-- cannot cross and each one's audit row has the fields it really replaced.
SELECT id, effect, cause, header, description, url, starts_at, ends_at, ended_at, created_at, updated_at, language, translations
FROM rider_notices
WHERE id = $1
FOR UPDATE;

-- name: UpdateRiderNotice :one
UPDATE rider_notices
SET effect = $2, cause = $3, header = $4, description = $5, url = $6, starts_at = $7, ends_at = $8,
    updated_at = NOW(), language = $9, translations = $10
WHERE id = $1
RETURNING id, effect, cause, header, description, url, starts_at, ends_at, ended_at, created_at, updated_at, language, translations;

-- name: EndRiderNotice :one
UPDATE rider_notices
SET ended_at = sqlc.arg(ended_at), updated_at = NOW()
WHERE id = $1
RETURNING id, effect, cause, header, description, url, starts_at, ends_at, ended_at, created_at, updated_at, language, translations;

-- name: ListOpenRiderNotices :many
-- The notices not ended by hand whose end has not passed: the ones the board
-- is seeded with.
SELECT id, effect, cause, header, description, url, starts_at, ends_at, ended_at, created_at, updated_at, language, translations
FROM rider_notices
WHERE ended_at IS NULL AND (ends_at IS NULL OR ends_at > sqlc.arg(now))
ORDER BY starts_at, id;

-- name: ListRiderNoticeTargets :many
SELECT notice_id, route_id, stop_id
FROM rider_notice_targets
WHERE notice_id = ANY(sqlc.arg(notice_ids)::BIGINT[])
ORDER BY notice_id, position;

-- name: GetRiderNotice :one
SELECT id, effect, cause, header, description, url, starts_at, ends_at, ended_at, created_at, updated_at, language, translations
FROM rider_notices
WHERE id = $1;

-- name: ListEndedRiderNotices :many
-- One page of the notices that have ended, by hand or because their end has
-- passed, the latest to end first. A notice ended by hand ended then, whatever
-- its planned end. The id tiebreaker makes the order total.
SELECT id, effect, cause, header, description, url, starts_at, ends_at, ended_at, created_at, updated_at, language, translations
FROM rider_notices
WHERE (ended_at IS NOT NULL OR ends_at <= sqlc.arg(now))
  AND (sqlc.arg(search)::text = ''
       OR strpos(lower(header), lower(sqlc.arg(search)::text)) > 0
       OR strpos(lower(description), lower(sqlc.arg(search)::text)) > 0)
ORDER BY COALESCE(ended_at, ends_at) DESC, id DESC
LIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);

-- name: ClaimTripsToLearn :many
-- Ended trips not yet learned from, the oldest first, locked until the
-- transaction that learns from them ends. A trip another server has locked is
-- passed over, so no two learn from the same trip. A trip counts as ended once
-- end_time is before ended_before: the caller keeps it a little in the past,
-- so the trail is whole when it is read. A running trip has no end_time, so
-- the status adds nothing to that test: it is there because
-- idx_trips_arrivals_unlearned is only used by a query that repeats its
-- condition.
--
-- A trip is taken once its trail reaches its end, a fix in it recorded
-- early_seconds or less before end_time (the arrivals.Store contract says
-- why), or once its end is before uploads_closed_before and no fix of it can
-- still be uploaded. The fix is looked for in ListTrails' window, repeated
-- here, so that it is one the trail then handed over holds: the same
-- driver's fixes on the same vehicle from before the trip started, or from
-- the next trip, do not count. Like ListTrails it reads
-- idx_location_points_vehicle_driver_timestamp.
SELECT t.id, t.gtfs_trip_id
FROM trips t
WHERE t.status = 'completed' AND t.arrivals_learned_at IS NULL AND t.end_time < sqlc.arg(ended_before)
  AND (t.end_time < sqlc.arg(uploads_closed_before)
       OR EXISTS (
           SELECT 1
           FROM location_points lp
           WHERE lp.vehicle_id = t.vehicle_id
             AND lp.driver_id = t.user_id::text
             AND lp.timestamp >= FLOOR(EXTRACT(EPOCH FROM t.start_time))::bigint
             AND lp.timestamp >= FLOOR(EXTRACT(EPOCH FROM t.end_time))::bigint - sqlc.arg(early_seconds)::bigint
             AND lp.timestamp <= FLOOR(EXTRACT(EPOCH FROM t.end_time))::bigint + 300
             AND (
               (lp.received_at >= t.start_time
                   AND (lp.received_at <= t.end_time
                       OR lp.timestamp < FLOOR(EXTRACT(EPOCH FROM t.end_time)))
                   AND lp.received_at <= to_timestamp(lp.timestamp) + interval '5 minutes')
               OR (lp.received_at > to_timestamp(lp.timestamp) + interval '5 minutes'
                   AND lp.timestamp <= EXTRACT(EPOCH FROM t.end_time))
             )))
ORDER BY t.id
LIMIT sqlc.arg(batch_size)
FOR UPDATE SKIP LOCKED;

-- name: MarkTripsLearned :exec
UPDATE trips SET arrivals_learned_at = now() WHERE id = ANY(sqlc.arg(ids)::bigint[]);

-- name: FoldSegmentTime :exec
-- Adds one drive to its row. A row's means are those of its last max_runs
-- drives, more or less: once runs is at the cap a drive moves each by one part
-- in the cap.
INSERT INTO segment_times (from_stop_id, to_stop_id, day_type, hour, runs, mean_s, scheduled_s)
VALUES (sqlc.arg(from_stop_id), sqlc.arg(to_stop_id), sqlc.arg(day_type), sqlc.arg(hour), 1,
        sqlc.arg(took_s), sqlc.arg(scheduled_s))
ON CONFLICT (from_stop_id, to_stop_id, day_type, hour) DO UPDATE
SET runs = LEAST(segment_times.runs + 1, sqlc.arg(max_runs)::int),
    mean_s = segment_times.mean_s
        + (EXCLUDED.mean_s - segment_times.mean_s) / LEAST(segment_times.runs + 1, sqlc.arg(max_runs)::int),
    scheduled_s = segment_times.scheduled_s
        + (EXCLUDED.scheduled_s - segment_times.scheduled_s) / LEAST(segment_times.runs + 1, sqlc.arg(max_runs)::int),
    updated_at = now();

-- name: ListSegmentTimesSince :many
-- The kept times that changed after since, and when each did: every one for a
-- since before any. The server holds them all in memory to predict from,
-- reads them all at start and after each pass what changed;
-- idx_segment_times_updated_at answers that.
SELECT from_stop_id, to_stop_id, day_type, hour, runs, mean_s, scheduled_s, updated_at
FROM segment_times
WHERE updated_at > sqlc.arg(since);

-- name: SavePendingRideBatch :exec
-- A batch retained after a failed point write is kept here as well as in
-- memory, so a restart before the flush does not lose the rider's points
-- (#1108). The upsert replaces a retention of the same ride with its latest
-- payload; retained_at moves so recovery flushes the oldest ride first.
INSERT INTO pending_position_batches (ride_id, rider_id, records, progress)
VALUES ($1, $2, $3, $4)
ON CONFLICT (ride_id) DO UPDATE
SET rider_id = EXCLUDED.rider_id,
    records = EXCLUDED.records,
    progress = EXCLUDED.progress,
    retained_at = NOW();

-- name: ClearPendingRideBatch :exec
-- Dropped once the batch is stored, or once the ride it belonged to is gone.
DELETE FROM pending_position_batches WHERE ride_id = $1;

-- name: ListPendingRideBatches :many
SELECT ride_id, rider_id, records, progress, retained_at
FROM pending_position_batches
ORDER BY retained_at, ride_id;

-- name: ListOpenAlertHistory :many
SELECT ah.id, ah.kind, ah.vehicle_id, ah.trip_id, ah.gtfs_trip_id, ah.route_id, ah.raised_at,
       COALESCE(v.label, awo.payload->>'vehicle_label', '')::text AS vehicle_label,
       (awo.id IS NOT NULL)::boolean AS has_outbox
FROM alert_history ah
LEFT JOIN vehicles v ON v.id = ah.vehicle_id
LEFT JOIN LATERAL (
    SELECT id, payload, created_at
    FROM alert_webhook_outbox
    WHERE event_type = 'raised'
      AND status != 'failed'
      AND (
          alert_history_id = ah.id
          OR (
              alert_history_id IS NULL
              AND payload->>'kind' = ah.kind
              AND (payload->>'trip_id')::bigint = ah.trip_id
              AND payload->>'gtfs_trip_id' = ah.gtfs_trip_id
              AND date_trunc('microsecond', (payload->>'since')::timestamptz) = date_trunc('microsecond', ah.raised_at)
          )
      )
    ORDER BY created_at DESC, id DESC
    LIMIT 1
) awo ON true
WHERE ah.cleared_at IS NULL
  AND NOT EXISTS (
      SELECT 1
      FROM alert_webhook_outbox c
      WHERE c.event_type = 'cleared'
        AND (
            (
                c.alert_history_id = ah.id
                AND (
                    awo.id IS NULL
                    OR (c.created_at, c.id) > (awo.created_at, awo.id)
                )
            )
            OR (
                c.alert_history_id IS NULL
                AND awo.id IS NOT NULL
                AND (c.created_at, c.id) > (awo.created_at, awo.id)
                AND c.payload->>'kind' = ah.kind
                AND (c.payload->>'trip_id')::bigint = ah.trip_id
                AND c.payload->>'gtfs_trip_id' = ah.gtfs_trip_id
            )
        )
  )
ORDER BY ah.id;

-- name: ListUnsentClearedAlertHistory :many
-- Finds alerts that were cleared in alert_history but whose cleared webhook
-- event was never queued in alert_webhook_outbox (e.g. due to a crash between
-- AlertRecorder.ClearAlert and alertWebhook.enqueue).
-- The cleared post is looked for by history id and by payload in two separate
-- NOT EXISTS: joined by an OR they can't be hashed, and Postgres then compares
-- every cleared alert with every cleared post.
SELECT ah.id, ah.kind, ah.vehicle_id, ah.trip_id, ah.gtfs_trip_id, ah.route_id,
       ah.raised_at, ah.cleared_at,
       awo.created_at AS raised_event_created_at,
       COALESCE(v.label, awo.payload->>'vehicle_label', '')::text AS vehicle_label
FROM alert_history ah
LEFT JOIN vehicles v ON v.id = ah.vehicle_id
JOIN LATERAL (
    SELECT id, payload, created_at
    FROM alert_webhook_outbox
    WHERE event_type = 'raised'
      AND status != 'failed'
      AND (
          alert_history_id = ah.id
          OR (
              alert_history_id IS NULL
              AND payload->>'kind' = ah.kind
              AND (payload->>'trip_id')::bigint = ah.trip_id
              AND payload->>'gtfs_trip_id' = ah.gtfs_trip_id
              AND date_trunc('microsecond', (payload->>'since')::timestamptz) = date_trunc('microsecond', ah.raised_at)
          )
      )
    ORDER BY created_at DESC, id DESC
    LIMIT 1
) awo ON true
WHERE ah.cleared_at IS NOT NULL
  AND NOT EXISTS (
      SELECT 1
      FROM alert_webhook_outbox c
      WHERE c.event_type = 'cleared'
        AND (c.created_at, c.id) > (awo.created_at, awo.id)
        AND c.alert_history_id = ah.id
  )
  AND NOT EXISTS (
      SELECT 1
      FROM alert_webhook_outbox c
      WHERE c.event_type = 'cleared'
        AND (c.created_at, c.id) > (awo.created_at, awo.id)
        AND c.alert_history_id IS NULL
        AND c.payload->>'kind' = ah.kind
        AND (c.payload->>'trip_id')::bigint = ah.trip_id
        AND c.payload->>'gtfs_trip_id' = ah.gtfs_trip_id
  )
  AND NOT EXISTS (
      SELECT 1 FROM alert_webhook_outbox later
      WHERE later.event_type = 'raised'
        AND (later.created_at, later.id) > (awo.created_at, awo.id)
        AND later.payload->>'kind' = ah.kind
        AND (later.payload->>'trip_id')::bigint = ah.trip_id
        AND later.payload->>'gtfs_trip_id' = ah.gtfs_trip_id
  )
ORDER BY ah.cleared_at;

-- name: EnqueueAlertWebhook :one
INSERT INTO alert_webhook_outbox (
    event_id, alert_history_id, event_type, payload, status, attempts, next_attempt_at, created_at
) VALUES (
    sqlc.arg(event_id),
    COALESCE(
        sqlc.narg(alert_history_id),
        (
            SELECT id FROM alert_history
            WHERE kind = (sqlc.arg(payload)::jsonb)->>'kind'
              AND trip_id = ((sqlc.arg(payload)::jsonb)->>'trip_id')::bigint
              AND gtfs_trip_id = (sqlc.arg(payload)::jsonb)->>'gtfs_trip_id'
              AND date_trunc('microsecond', raised_at) =
                  date_trunc('microsecond', ((sqlc.arg(payload)::jsonb)->>'since')::timestamptz)
              AND cleared_at IS NULL
            ORDER BY id DESC
            LIMIT 1
        )
    ),
    sqlc.arg(event_type),
    sqlc.arg(payload),
    'pending',
    0,
    sqlc.arg(next_attempt_at),
    sqlc.arg(created_at)
)
ON CONFLICT (event_id) DO NOTHING
RETURNING id;

-- name: ClaimPendingAlertWebhooks :many
-- claimed_until holds the claim lease separately from next_attempt_at so a
-- claim lease is never confused with a scheduled Retry-After deadline in
-- ListScheduledAlertWebhookRetries.
UPDATE alert_webhook_outbox
SET claimed_until = sqlc.arg(claimed_until)
WHERE id IN (
    SELECT pending.id
    FROM alert_webhook_outbox pending
    WHERE pending.status = 'pending'
      AND pending.next_attempt_at <= sqlc.arg(now)
      AND (pending.claimed_until IS NULL OR pending.claimed_until <= sqlc.arg(now))
      AND NOT EXISTS (
          SELECT 1
          FROM alert_webhook_outbox r
          WHERE r.status = 'pending'
            AND (r.created_at, r.id) < (pending.created_at, pending.id)
            AND r.payload->>'kind' = pending.payload->>'kind'
            AND (r.payload->>'trip_id')::bigint = (pending.payload->>'trip_id')::bigint
            AND r.payload->>'gtfs_trip_id' = pending.payload->>'gtfs_trip_id'
      )
    ORDER BY pending.created_at, pending.id
    LIMIT sqlc.arg(limit_count)
    FOR UPDATE SKIP LOCKED
)
RETURNING id, event_id, alert_history_id, event_type, payload, status, attempts, next_attempt_at, last_error, created_at, delivered_at;

-- name: MarkAlertWebhookDelivered :exec
UPDATE alert_webhook_outbox
SET status = 'delivered',
    delivered_at = sqlc.arg(delivered_at),
    attempts = sqlc.arg(attempts),
    claimed_until = NULL
WHERE id = sqlc.arg(id);

-- name: FailAlertWebhookAttempt :exec
UPDATE alert_webhook_outbox
SET attempts = sqlc.arg(attempts),
    next_attempt_at = sqlc.arg(next_attempt_at),
    claimed_until = NULL,
    status = CASE WHEN sqlc.arg(attempts)::int >= sqlc.arg(max_attempts)::int THEN 'failed' ELSE 'pending' END,
    last_error = sqlc.arg(last_error)
WHERE id = sqlc.arg(id);

-- name: PruneDeliveredAlertWebhooks :execrows
DELETE FROM alert_webhook_outbox
WHERE status IN ('delivered', 'failed')
  AND created_at < sqlc.arg(cutoff)
  AND NOT (
      event_type = 'raised'
      AND EXISTS (
          SELECT 1
          FROM alert_history ah
          WHERE ah.cleared_at IS NULL
            AND (ah.id = alert_webhook_outbox.alert_history_id
                 OR (ah.kind = alert_webhook_outbox.payload->>'kind'
                     AND ah.trip_id = (alert_webhook_outbox.payload->>'trip_id')::bigint
                     AND ah.gtfs_trip_id = alert_webhook_outbox.payload->>'gtfs_trip_id'
                     AND date_trunc('microsecond', ah.raised_at) = date_trunc('microsecond', (alert_webhook_outbox.payload->>'since')::timestamptz)))
      )
  );

-- name: ReleaseClaimedAlertWebhooks :exec
UPDATE alert_webhook_outbox
SET claimed_until = NULL
WHERE id = ANY(sqlc.arg(ids)::BIGINT[]) AND status = 'pending';

-- name: CountPendingAlertWebhooks :one
SELECT COUNT(*)::int
FROM alert_webhook_outbox
WHERE status = 'pending';


-- name: CountFailedAlertWebhooks :one
SELECT COUNT(*)::int
FROM alert_webhook_outbox
WHERE status = 'failed';

-- name: CountRetryableAlertWebhooks :one
-- The posts RetryAllFailedAlertWebhooks would send again: keep the two WHERE
-- clauses the same.
SELECT COUNT(*)::int
FROM alert_webhook_outbox
WHERE alert_webhook_outbox.status = 'failed'
  AND NOT EXISTS (
      SELECT 1 FROM alert_webhook_outbox later
      WHERE (later.created_at, later.id) >
      (alert_webhook_outbox.created_at, alert_webhook_outbox.id)
        AND later.payload->>'kind' = alert_webhook_outbox.payload->>'kind'
        AND (later.payload->>'trip_id')::bigint = (alert_webhook_outbox.payload->>'trip_id')::bigint
        AND later.payload->>'gtfs_trip_id' = alert_webhook_outbox.payload->>'gtfs_trip_id'
  )
  AND NOT EXISTS (
      SELECT 1 FROM alert_history ended
      WHERE alert_webhook_outbox.event_type = 'raised'
        AND ended.id = alert_webhook_outbox.alert_history_id
        AND ended.cleared_at IS NOT NULL
  );

-- name: ListFailedAlertWebhooks :many
SELECT id, event_id, alert_history_id, event_type, payload, attempts, last_error, created_at,
  EXISTS (
      SELECT 1 FROM alert_history ended
      WHERE alert_webhook_outbox.event_type = 'raised'
        AND ended.id = alert_webhook_outbox.alert_history_id
        AND ended.cleared_at IS NOT NULL
  ) AS alert_over,
  EXISTS (
      SELECT 1 FROM alert_webhook_outbox later
      WHERE (later.created_at, later.id) >
      (alert_webhook_outbox.created_at, alert_webhook_outbox.id)
        AND later.payload->>'kind' = alert_webhook_outbox.payload->>'kind'
        AND (later.payload->>'trip_id')::bigint = (alert_webhook_outbox.payload->>'trip_id')::bigint
        AND later.payload->>'gtfs_trip_id' = alert_webhook_outbox.payload->>'gtfs_trip_id'
  ) AS superseded
FROM alert_webhook_outbox
WHERE status = 'failed'
ORDER BY id DESC
LIMIT sqlc.arg(limit_count) OFFSET sqlc.arg(offset_count);

-- name: ListRecentAlertWebhooks :many
-- Keep the WHERE predicate identical to CountRecentAlertWebhooks.
SELECT id, event_id, alert_history_id, event_type, payload, status, attempts,
  next_attempt_at, last_error, created_at, delivered_at,
  EXISTS (
      SELECT 1 FROM alert_history ended
      WHERE alert_webhook_outbox.event_type = 'raised'
        AND ended.id = alert_webhook_outbox.alert_history_id
        AND ended.cleared_at IS NOT NULL
  ) AS alert_over,
  EXISTS (
      SELECT 1 FROM alert_webhook_outbox later
      WHERE (later.created_at, later.id) >
      (alert_webhook_outbox.created_at, alert_webhook_outbox.id)
        AND later.payload->>'kind' = alert_webhook_outbox.payload->>'kind'
        AND (later.payload->>'trip_id')::bigint = (alert_webhook_outbox.payload->>'trip_id')::bigint
        AND later.payload->>'gtfs_trip_id' = alert_webhook_outbox.payload->>'gtfs_trip_id'
  ) AS superseded
FROM alert_webhook_outbox
WHERE (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status)::text)
  AND (sqlc.narg(kind)::text IS NULL OR payload->>'kind' = sqlc.narg(kind)::text)
  AND (
      sqlc.narg(gtfs_trip_id)::text IS NULL
      OR payload->>'gtfs_trip_id' = sqlc.narg(gtfs_trip_id)::text
      OR (sqlc.narg(trip_id)::bigint IS NOT NULL AND (payload->>'trip_id')::bigint = sqlc.narg(trip_id)::bigint)
  )
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(limit_count) OFFSET sqlc.arg(offset_count);

-- name: CountRecentAlertWebhooks :one
-- Keep the WHERE predicate identical to ListRecentAlertWebhooks; counting
-- stops at cap_count (alerting.WebhookDeliveryCountCap).
SELECT COUNT(*)::int
FROM (
    SELECT 1
    FROM alert_webhook_outbox
    WHERE (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status)::text)
      AND (sqlc.narg(kind)::text IS NULL OR payload->>'kind' = sqlc.narg(kind)::text)
      AND (
          sqlc.narg(gtfs_trip_id)::text IS NULL
          OR payload->>'gtfs_trip_id' = sqlc.narg(gtfs_trip_id)::text
          OR (sqlc.narg(trip_id)::bigint IS NOT NULL AND (payload->>'trip_id')::bigint = sqlc.narg(trip_id)::bigint)
      )
    LIMIT sqlc.arg(cap_count)
) AS matching;

-- name: RetryFailedAlertWebhook :execrows
-- A raised post is left failed once its alert is over with no cleared post to
-- follow it: the server restarted in between, and the receiver would show the
-- alert as active until the next restart.
-- A post whose history row was pruned can still be retried, which is rare.
UPDATE alert_webhook_outbox
SET status = 'pending',
    attempts = 0,
    next_attempt_at = $1,
    claimed_until = NULL,
    last_error = ''
WHERE alert_webhook_outbox.id = $2
  AND alert_webhook_outbox.status = 'failed'
  AND NOT EXISTS (
      SELECT 1 FROM alert_webhook_outbox later
      WHERE (later.created_at, later.id) >
      (alert_webhook_outbox.created_at, alert_webhook_outbox.id)
        AND later.payload->>'kind' = alert_webhook_outbox.payload->>'kind'
        AND (later.payload->>'trip_id')::bigint = (alert_webhook_outbox.payload->>'trip_id')::bigint
        AND later.payload->>'gtfs_trip_id' = alert_webhook_outbox.payload->>'gtfs_trip_id'
  )
  AND NOT EXISTS (
      SELECT 1 FROM alert_history ended
      WHERE alert_webhook_outbox.event_type = 'raised'
        AND ended.id = alert_webhook_outbox.alert_history_id
        AND ended.cleared_at IS NOT NULL
  );

-- name: RetryAllFailedAlertWebhooks :execrows
-- Leaves the same posts failed as RetryFailedAlertWebhook.
UPDATE alert_webhook_outbox
SET status = 'pending',
    attempts = 0,
    next_attempt_at = $1,
    claimed_until = NULL,
    last_error = ''
WHERE alert_webhook_outbox.status = 'failed'
  AND NOT EXISTS (
      SELECT 1 FROM alert_webhook_outbox later
      WHERE (later.created_at, later.id) >
      (alert_webhook_outbox.created_at, alert_webhook_outbox.id)
        AND later.payload->>'kind' = alert_webhook_outbox.payload->>'kind'
        AND (later.payload->>'trip_id')::bigint = (alert_webhook_outbox.payload->>'trip_id')::bigint
        AND later.payload->>'gtfs_trip_id' = alert_webhook_outbox.payload->>'gtfs_trip_id'
  )
  AND NOT EXISTS (
      SELECT 1 FROM alert_history ended
      WHERE alert_webhook_outbox.event_type = 'raised'
        AND ended.id = alert_webhook_outbox.alert_history_id
        AND ended.cleared_at IS NOT NULL
  );

-- name: StartAlertWebhookAttempt :one
INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at)
VALUES (sqlc.arg(attempt_key), sqlc.arg(outbox_id), sqlc.arg(started_at))
ON CONFLICT (attempt_key) DO NOTHING
RETURNING id, attempt_key, outbox_id, started_at, completed_at, duration_ms,
          http_status, outcome, failure_reason, retry_after_ms, retry_after_clamped,
          retry_decision, next_attempt_at;

-- name: GetAlertWebhookAttemptByKey :one
SELECT id, attempt_key, outbox_id, started_at, completed_at, duration_ms,
       http_status, outcome, failure_reason, retry_after_ms, retry_after_clamped,
       retry_decision, next_attempt_at
FROM alert_webhook_attempts
WHERE attempt_key = sqlc.arg(attempt_key);

-- name: CompleteAlertWebhookAttempt :one
UPDATE alert_webhook_attempts
SET completed_at        = sqlc.arg(completed_at),
    duration_ms         = sqlc.arg(duration_ms),
    http_status         = sqlc.narg(http_status),
    outcome             = sqlc.arg(outcome),
    failure_reason      = sqlc.narg(failure_reason),
    retry_after_ms      = sqlc.narg(retry_after_ms),
    retry_after_clamped = sqlc.arg(retry_after_clamped),
    retry_decision      = sqlc.narg(retry_decision),
    next_attempt_at     = sqlc.narg(next_attempt_at)
WHERE attempt_key = sqlc.arg(attempt_key)
  AND outcome = 'in_progress'
RETURNING id, attempt_key, outbox_id, started_at, completed_at, duration_ms,
          http_status, outcome, failure_reason, retry_after_ms, retry_after_clamped,
          retry_decision, next_attempt_at;

-- name: RecordAlertWebhookAttemptRetryDecision :one
UPDATE alert_webhook_attempts
SET retry_decision  = sqlc.arg(retry_decision),
    next_attempt_at = sqlc.narg(next_attempt_at)
WHERE attempt_key = sqlc.arg(attempt_key)
  AND outcome <> 'in_progress'
  AND retry_decision IS NULL
RETURNING id, attempt_key, outbox_id, started_at, completed_at, duration_ms,
          http_status, outcome, failure_reason, retry_after_ms, retry_after_clamped,
          retry_decision, next_attempt_at;

-- name: GetAlertWebhookOutboxAttemptMeta :one
SELECT id, attempts_pruned_at
FROM alert_webhook_outbox
WHERE id = sqlc.arg(outbox_id);

-- name: GetAlertWebhookOutbox :one
SELECT id, event_id, alert_history_id, event_type, payload, status, attempts,
  next_attempt_at, created_at, delivered_at,
  EXISTS (
      SELECT 1 FROM alert_history ended
      WHERE alert_webhook_outbox.event_type = 'raised'
        AND ended.id = alert_webhook_outbox.alert_history_id
        AND ended.cleared_at IS NOT NULL
  ) AS alert_over,
  EXISTS (
      SELECT 1 FROM alert_webhook_outbox later
      WHERE (later.created_at, later.id) >
      (alert_webhook_outbox.created_at, alert_webhook_outbox.id)
        AND later.payload->>'kind' = alert_webhook_outbox.payload->>'kind'
        AND (later.payload->>'trip_id')::bigint = (alert_webhook_outbox.payload->>'trip_id')::bigint
        AND later.payload->>'gtfs_trip_id' = alert_webhook_outbox.payload->>'gtfs_trip_id'
  ) AS superseded
FROM alert_webhook_outbox
WHERE alert_webhook_outbox.id = sqlc.arg(id);

-- name: ListAlertWebhookAttempts :many
SELECT id, attempt_key, outbox_id, started_at, completed_at, duration_ms,
       http_status, outcome, failure_reason, retry_after_ms, retry_after_clamped,
       retry_decision, next_attempt_at
FROM alert_webhook_attempts
WHERE outbox_id = sqlc.arg(outbox_id)
ORDER BY started_at DESC, id DESC
LIMIT sqlc.arg(limit_count) OFFSET sqlc.arg(offset_count);

-- name: AcquireAlertWebhookPruneLock :exec
SELECT pg_advisory_xact_lock(sqlc.arg(lock_key)::bigint);

-- name: PruneAlertWebhookAttempts :many
DELETE FROM alert_webhook_attempts
WHERE started_at < sqlc.arg(cutoff)
RETURNING outbox_id;

-- name: MarkAlertWebhookOutboxAttemptsPruned :exec
UPDATE alert_webhook_outbox
SET attempts_pruned_at = GREATEST(attempts_pruned_at, sqlc.arg(pruned_at))
WHERE id = ANY(sqlc.arg(ids)::bigint[]);
