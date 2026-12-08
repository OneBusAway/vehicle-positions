-- A rider notice is what the agency tells riders about its service: a detour,
-- a closed stop, no service on a route. The notices in force are published as
-- the GTFS-RT Service Alerts feed.
--
-- starts_at and ends_at are when service is affected, with no ends_at for
-- "until further notice". ended_at is set when an admin ends the notice by
-- hand; the planned times are kept. A notice is never deleted.
CREATE TABLE rider_notices (
    id          BIGSERIAL   PRIMARY KEY,
    effect      TEXT        NOT NULL,
    cause       TEXT        NOT NULL,
    header      TEXT        NOT NULL,
    description TEXT        NOT NULL,
    url         TEXT        NOT NULL DEFAULT '',
    starts_at   TIMESTAMPTZ NOT NULL,
    ends_at     TIMESTAMPTZ,
    ended_at    TIMESTAMPTZ,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT rider_notices_period CHECK (ends_at IS NULL OR ends_at > starts_at)
);

-- What a notice covers, in the order the admin chose. route_id and stop_id
-- are GTFS ids, which the schedule holds and the database does not: a route
-- alone, a stop alone, a route at a stop, or neither for the whole network.
CREATE TABLE rider_notice_targets (
    notice_id BIGINT  NOT NULL REFERENCES rider_notices(id),
    position  INTEGER NOT NULL,
    route_id  TEXT    NOT NULL DEFAULT '',
    stop_id   TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (notice_id, position),
    CONSTRAINT rider_notice_targets_once UNIQUE (notice_id, route_id, stop_id)
);
