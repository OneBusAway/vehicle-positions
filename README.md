# vehicle-positions

# Vehicle Tracker: Realtime Vehicle Positioning for Developing Countries

**Google Summer of Code 2026 — Open Transit Software Foundation**

|                        |                                                              |
|------------------------|--------------------------------------------------------------|
|**Difficulty**          |Advanced                                                      |
|**Size**                |Large (350 hours / 12 weeks standard)                         |
|**Primary Technologies**|Go (server), Kotlin/Android (mobile)                          |
|**Mentor**              |Aaron Brethorst, Executive Director, OTSF|

-----

## Getting Started

### Server (Go)

Quick-start instructions for running the server locally with Docker Compose,
plus API sanity checks and troubleshooting, live in
[`docs/development.md`](docs/development.md). Every environment variable the
server reads, with its default and what a bad value does, is in
[`docs/configuration.md`](docs/configuration.md).

For production — Postgres, reverse proxy and TLS, systemd, backups, monitoring
and APK distribution — see [`docs/deployment.md`](docs/deployment.md).

To watch the whole system run on your machine, `make demo` starts it with a
sample agency's schedule and simulated vehicles: see
[`docs/demo.md`](docs/demo.md). How the server held up with 50, 100 and 200
vehicles on one CPU and 1 GB is in [`docs/load-test.md`](docs/load-test.md).
How arrival predictions are made, and how they scored against the measured
delay alone, is in [`docs/arrival-predictions.md`](docs/arrival-predictions.md).

### Admin web UI

The server also ships a server-rendered admin web UI at `/admin` — sign in,
dashboard, live fleet map with per-trip trails, vehicle CRUD (with CSV export
of location history), user CRUD, vehicle assignments, and trip history. It
also has Alerts (vehicles gone quiet, not moving, off their route or bunched
behind the vehicle ahead, and a block's next trip not started), Analytics, feed health, feed API keys, an
Audit log of the changes admins make to vehicles, accounts, trips and API keys
and of admins' and viewers' sign-ins, failed sign-ins and sign-outs, and a
Driver setup page with the setup link and its QR code. A viewer account sees
every page but can't change anything (see **Viewer accounts** below). It's built into the
same binary and enabled by default; set `ADMIN_UI_ENABLED=false` to disable it
entirely (the route returns 404).

Day-to-day instructions for operators — onboarding drivers, managing vehicles,
watching the feed — are in [`docs/operator-manual.md`](docs/operator-manual.md).

**Note for operators upgrading from an earlier version:** the admin UI used to
not exist, so there's nothing to opt into — this is a new default-on surface.
If you don't want it exposed, set `ADMIN_UI_ENABLED=false` before deploying.

Sign in with an existing admin account. To create the first one:

- **Production/staging:** set `ADMIN_BOOTSTRAP_EMAIL` and
  `ADMIN_BOOTSTRAP_PASSWORD` (8+ characters) before the server's first boot.
  It creates that admin account once, only when the `users` table has zero
  admins, and is a no-op on every subsequent boot.
- **Local development:** load [`seed_dev.sql`](seed_dev.sql), which seeds
  `admin@test.com` / `password` (alongside a seed driver).

Signing out of the admin UI revokes that session's token server-side, so the
cookie is dead even if someone copied its value — the same revocation
`POST /api/v1/auth/logout` performs for API clients. If the revocation can't
be recorded, you stay signed in and see "Couldn't sign out. Try again."

Deactivating a user blocks new logins immediately and deletes that user's
refresh tokens, so nothing can be renewed. Changing a user's password (from
the admin UI's edit form, or by sending `password` in
`PUT /api/v1/admin/users/{id}`) does the same — that is what makes a password
reset an effective response to a stolen phone.

Deactivating or deleting a user also ends the access tokens and admin UI
session cookies already issued to them: every authenticated request checks
that the user still exists, is active, and holds the role the token was
issued for. Changing a user's role ends them the same way, so a demoted admin
loses admin access at once; a refresh then issues a token for the new role.
A password change does not end an
access token that has already been issued: it stays valid until it expires or
until that session is logged out, which is up to `ACCESS_TOKEN_TTL` for API
clients and up to 24 hours for the admin UI's session cookie.

Behind a reverse proxy (nginx, an ALB, etc.), set `TRUST_PROXY_HEADERS=true`
so the server reads the real client IP and scheme from `X-Forwarded-For` /
`X-Forwarded-Proto` — this affects the admin login rate limiter's per-IP
bucketing, the address the audit log records for each admin change, sign-in,
failed sign-in and sign-out, and whether the session cookie is marked `Secure`.
Leave it unset (false) when the server is reachable directly, since trusting
those headers from an untrusted client would let it spoof its IP.

### GTFS schedule

The server needs the agency's GTFS static schedule and **refuses to start
without it**: set `GTFS_STATIC_URL` to a GTFS static zip, as an `http(s)://`
URL or a local file path. Drivers pick their route and run from this schedule,
so a server without one could not serve a driver at all. The server exits `1`
before touching the database when the variable is unset. It also exits `1`
when a schedule is set but cannot be loaded at startup and the database holds
no copy of it from an earlier start, so an operator upgrading with a stale
`GTFS_STATIC_URL` must fix it. With a copy of that same schedule, the server
starts on it and logs a warning, so a schedule host that is down for a while
does not keep a restart from coming up.

The schedule is served as the **driver GTFS catalog**: three read-only
endpoints the driver apps use to pick a trip and draw its route. They take a
driver, admin or viewer bearer token (the admin UI's session cookie also works,
as on every `auth.RequireAuth` route), since the admin's map and search read them
too. Only routes with at least one trip that has a shape
appear in the catalog, because the index skips shapeless trips — a route
missing from the picker means its trips have no `shape_id`.

| Method + path | Purpose |
|---|---|
| `GET /api/v1/gtfs/routes` | Routes with at least one trip, in display order. |
| `GET /api/v1/gtfs/routes/{route_id}/trips?date=YYYYMMDD` | The route's trips active on a service date (default: today's, and near midnight each trip's run nearest now), with each trip's service date, absolute start and end times, run number and block id when the feed has them, and whether frequencies.txt runs it. |
| `GET /api/v1/gtfs/trips/{trip_id}?date=YYYYMMDD` | One trip's shape, stops with absolute times, and the adherence thresholds the server applies. |

### Rider mode (crowdsourced positions)

Rider mode lets riders' phones fill the gaps in a feed no driver app covers.
An anonymous rider app reports its location while its owner is aboard a
scheduled trip; the server verifies each point against the GTFS schedule and
shape, and publishes a snapped, route-projected position for trips the agency's
own feed does not already report. It is **off by default** and adds no
behaviour to the driver-reported feed when disabled.

Turn it on by setting `RIDER_MODE_ENABLED=true`. Riders are verified against
the same schedule the driver catalog serves (see [GTFS schedule](#gtfs-schedule)).
When rider mode is off the rider routes are not registered at all (`404`) and
`GET /api/v1/admin/rider/status` answers `{"enabled":false}`.

Configuration (spec §4.1). Durations use Go's `time.ParseDuration` syntax; an
unparseable value logs and falls back to its default.

| Variable | Default | Purpose |
|---|---|---|
| `RIDER_MODE_ENABLED` | `false` | Enable rider routes, engine and feed merge. |
| `GTFS_STATIC_URL` | — (required; exit 1 if missing) | GTFS zip URL or path. Required whether or not rider mode is on — see [GTFS schedule](#gtfs-schedule). |
| `GTFS_STATIC_REFRESH` | `24h` | Check for a new schedule. An unchanged HTTP response keeps the loaded schedule. Failure keeps the old index and logs. After a start on the saved copy, retried every 5 minutes (or this often, if shorter) until it loads. |
| `TRUSTED_GTFS_RT_URLS` | empty | Comma-separated external VehiclePositions feed URLs. The server's own driver-reported positions are always a trusted source when the driver entered the GTFS trip id (matching is by trip id, so a route-only driver report doesn't count); with no external feed, a trip no driver is reporting that way has corroboration `unavailable`. A trip with two or more vehicles on it at once, in a feed or among this server's drivers, as on a route run by headway, also has corroboration `unavailable`: it isn't known which vehicle the rider is on, so the rider is checked against none. The trip still counts as covered, so no rider estimate is published for it. |
| `TRUSTED_FEED_POLL` | `30s` | Poll interval; sends `If-None-Match` / `If-Modified-Since` when the server gave `ETag` / `Last-Modified`. |
| `TRUSTED_FEED_MAX_AGE` | `5m` | Trusted entities older than this are dropped from the snapshot. |
| `RIDER_JWT_TTL` | `8760h` | Rider token lifetime. |
| `RIDER_MAX_SHAPE_DISTANCE` | `60` | Metres from shape (plus reported accuracy) for a point to match. |
| `RIDER_MAX_SPEED` | `35` | Metres per second; implied along-shape speed above this is implausible. |
| `RIDER_SCHEDULE_EARLY` / `RIDER_SCHEDULE_LATE` | `15m` / `90m` | Schedule-adherence window. `RIDER_SCHEDULE_LATE` also sets how late the day before's run may be and still be dated to that day, with rider mode on or off. |
| `RIDER_POINT_MAX_AGE` | `90s` | A ride whose latest *matched* point is older than this stops contributing to the feed, even while its phone keeps sending points that don't match. That matched point is the position published for it. |
| `RIDER_POINT_RETENTION` | `168h` | `ride_points` rows older than this are deleted hourly. |

These settings also appear, alongside every other variable the server reads, in
[`docs/configuration.md`](docs/configuration.md).

Rider mode shares `JWT_SECRET` with the rest of the API, but rider tokens carry
`role: "rider"` and are accepted only on the rider routes — a rider token is
rejected (`403`) on the driver and admin APIs, and a driver, admin or viewer
token is rejected on the rider API.

The API (spec §4.4). Every route except registration requires a rider token in
`Authorization: Bearer …`; bodies are JSON, capped at 64 KiB, and unknown
fields are rejected.

| Method + path | Purpose |
|---|---|
| `POST /api/v1/rider/register` | Issue or re-issue a rider token for an installation id. |
| `POST /api/v1/rider/logout` | Revoke the caller's rider token. |
| `POST /api/v1/rider/rides` | Start a ride on a trip. |
| `POST /api/v1/rider/rides/{id}/positions` | Upload a batch of positions; returns the verdict summary. |
| `POST /api/v1/rider/rides/{id}/end` | End a ride with a reason. |
| `GET /api/v1/rider/trips/{trip_id}/status?start_date=YYYYMMDD` | Whether this trip instance currently has trusted or rider-derived coverage. |

Two admin endpoints report on the subsystem: `GET /api/v1/admin/rider/status`
(schedule snapshot, trusted-feed health, rider tiers, live ride counts — where
`rides.publishable` counts the runs of trips being published, one per
estimate, not rides, so several riders on one bus count once) and
`GET /api/v1/admin/rider/rides?status=active|ended` (recent rides, newest
first). Both take an admin or viewer token, like every other read under
`/api/v1/admin/`.

The published feed carries both halves. `GET /gtfs-rt/vehicle-positions` takes
a `source` parameter — `driver`, `rider`, or `all` (the default) — so a
consumer can take the driver-reported entities alone. Rider entities are
distinguishable by construction: their id — and their `vehicle.id`, so that two
service dates of one trip are two vehicles — is `rider:<trip_id>:<start_date>`,
with `:<start_time>` added for a run of a trip in `frequencies.txt`, which runs
many times a day, and their vehicle label is `Rider-reported`. A rider-reported position is always
snapped to the route shape, never a raw GPS fix, and a trip the trusted feed
already reports is never published from rider data — for the server's own
driver reports, that requires the driver to have entered the GTFS trip id, not
just a route.

The iOS SDK that talks to this API lives in `ios/VehiclePositionsKit`. For the
full design — verification rules, ride state machine, reputation tiers and
aggregation — see
[`docs/superpowers/specs/2026-09-02-rider-mode-design.md`](docs/superpowers/specs/2026-09-02-rider-mode-design.md),
and [`ARCHITECTURE.md`](ARCHITECTURE.md#8-rider-mode) for how the pieces fit
together.

### Android driver app

The companion driver app lives in [`android/`](android/) (Gradle root —
open that directory in Android Studio). It's a Kotlin/Jetpack Compose app
(min SDK 26 / target SDK 36) that drivers use to log in, select their
vehicle and route, and report their location to the server for the duration
of a trip. A new driver gets a three-screen welcome after the first sign-in and
two tips on the real screens. The account button opens Settings, which says whether
the phone can report a trip, and Help there explains each status.

Build the debug APK:

```bash
cd android
./gradlew :app:assembleDebug
```

For a full manual end-to-end walkthrough — server setup with a real
`JWT_SECRET`, seeding a driver/vehicle/assignment, emulator GPS playback,
and the app's behavior under network loss and task removal — see
[`docs/android-smoke-test.md`](docs/android-smoke-test.md). For the full
design (screens, data flow, permissions, error handling), see
[`docs/superpowers/specs/2026-08-04-android-driver-app-design.md`](docs/superpowers/specs/2026-08-04-android-driver-app-design.md).

### iOS driver app (with CarPlay)

The iOS counterpart lives in [`ios/VehicleTracker`](ios/VehicleTracker) (XcodeGen
project; `xcodegen generate` builds the `.xcodeproj`). Drivers sign in, pick a
vehicle and a GTFS run from the server's catalog, and report positions while
the trip runs; the car screen shows the route, the next stop and the schedule
deviation through a CarPlay navigation scene. A new driver gets a three-screen
welcome before the pickers and two tips on the real screens. Adherence is
computed on the phone from the trip geometry the server serves, with the
server's own thresholds. Setup and tests: [`docs/development.md`](docs/development.md#ios-driver-app);
end-to-end walkthrough: [`docs/ios-smoke-test.md`](docs/ios-smoke-test.md);
design: [`docs/superpowers/specs/2026-09-14-ios-driver-app-carplay-design.md`](docs/superpowers/specs/2026-09-14-ios-driver-app-carplay-design.md).
Running in a real car needs Apple's CarPlay navigation entitlement; the
simulator needs only the entitlements file.

-----

## 1. Problem Statement

The OneBusAway server relies on specialized software and hardware — Automatic Vehicle Location (AVL) systems, SIRI feeds, proprietary APIs — to generate the realtime vehicle position data that powers its rider-facing apps. This works well for transit agencies in developed countries that have already invested in this infrastructure, but it creates a significant barrier for transit systems in developing countries that are building out fixed-route transit for the first time.

In many cities across Africa, South Asia, and Latin America, transit agencies are beginning to formalize minibus, matatu, tro-tro, and bus rapid transit routes. They often have GTFS static feeds (route and schedule data) but no way to generate GTFS-Realtime feeds because they lack AVL hardware entirely. Drivers carry Android smartphones, connectivity is intermittent (ranging from strong 4G in city centers to nothing in outlying areas), and budgets for specialized hardware are near zero.

This project fills that gap by creating a lightweight, open-source vehicle tracking system purpose-built for these conditions: a Go server that receives location reports from drivers’ Android phones and produces standard GTFS-RT Vehicle Positions protobuf feeds, plus a companion Android app that drivers use to report their location. Together, these components allow any transit agency with a GTFS static feed and a fleet of Android phones to immediately begin offering realtime vehicle tracking to their riders through OneBusAway or any other GTFS-RT-compatible consumer.

## 2. Goals and Non-Goals

### Goals

- Build a production-ready Go server that ingests vehicle location reports and serves GTFS-RT Vehicle Positions feeds via HTTP
- Build a companion Android app that transit vehicle drivers use to continuously report their location while on a trip
- Implement secure authentication between the Android app and server (driver login, vehicle assignment, API keys)
- Build basic administrative tools for transit operators to manage vehicles, drivers, routes, and active trips
- Produce comprehensive deployment documentation so a transit agency IT team (or a technically inclined operations manager) can set up the system independently

### Non-Goals

- Offline data queuing and sync for the GSoC deliverable (v1 required an active network connection to report locations). Both driver apps have it now; see [v2: Offline Queuing and Sync](#v2-offline-queuing-and-sync)
- Arrival predictions for the GSoC deliverable (the Trip Updates feed carried only the delay measured from each driver vehicle's position against the schedule, so that OneBusAway servers, which build their vehicles from trip updates, can show them). Built since, off by default: the server learns how long vehicles take between stops from its ended trips and predicts the arrival at each stop ahead; see [`docs/arrival-predictions.md`](docs/arrival-predictions.md)
- iOS driver app for the GSoC deliverable (the target user base overwhelmingly uses Android). An iOS driver app with CarPlay was added later by the project owner; see docs/superpowers/specs/2026-09-14-ios-driver-app-carplay-design.md
- Rider-facing features (riders consume the GTFS-RT feed through existing apps like OneBusAway; this project focuses on the data production side)
- Replacing existing AVL systems for agencies that already have them
- Building a general-purpose fleet management platform (the scope is deliberately narrow: location tracking → GTFS-RT feed)

## 3. Technical Approach

The system has two major components — the server and the Android app — plus an administrative interface. They communicate via a simple REST API.

### 3.1 Server (Go)

The server is a standalone Go application, independent from the existing Maglev API server. It is designed to be simple to deploy (single binary + database) and easy to operate for agencies with limited technical resources.

**Core Responsibilities:**

1. **Ingest location reports** from driver apps via a lightweight REST API
1. **Maintain current vehicle state** in memory (latest position, speed, bearing, trip assignment for each active vehicle)
1. **Serve GTFS-RT Vehicle Positions feeds** as protobuf over HTTP, refreshed on each request from the in-memory state
1. **Persist location history** to a database for operational analytics and debugging
1. **Authenticate drivers and API consumers** via token-based auth
1. **Provide an admin API** for managing vehicles, drivers, and route/trip assignments

**GTFS-RT Feed Generation:**

The server produces a standard `FeedMessage` containing `VehiclePosition` entities per the [GTFS-RT specification](https://gtfs.org/documentation/realtime/proto/). This is the entity for a driver's vehicle on a scheduled trip, with occupancy reported:

```protobuf
id: "vehicle-042"
vehicle {
  trip {
    trip_id: "t_5_0830"
    route_id: "5"
    start_date: "20260715"
    schedule_relationship: SCHEDULED
  }
  vehicle {
    id: "vehicle-042"
    label: "Bus 42"
  }
  position {
    latitude: -1.2921
    longitude: 36.8219
    bearing: 180.0
    speed: 8.5
  }
  current_stop_sequence: 7
  stop_id: "s_5_07"
  current_status: IN_TRANSIT_TO
  timestamp: 1784094120
  occupancy_status: MANY_SEATS_AVAILABLE
}
```

`stop_id` and `current_stop_sequence` name the trip's next stop in the loaded GTFS, and `current_status` is `STOPPED_AT` instead when the vehicle is within 30 m of it. The three are left out when the vehicle can't be placed on the trip's shape. `trip` is left out when the driver gave neither a trip nor a route, `schedule_relationship` when the driver gave only a route, `label` when the vehicle has none, and `occupancy_status` when the latest report didn't say how full the vehicle is.

The feed is served at a configurable HTTP endpoint (e.g., `GET /gtfs-rt/vehicle-positions`) and returns the protobuf binary by default, with an optional `?format=json` parameter for debugging. The feed uses `incrementality: FULL_DATASET` and includes all currently-active vehicles.

**API Design:**

|Endpoint                            |Method|Purpose                                             |
|------------------------------------|------|----------------------------------------------------|
|`POST /api/v1/auth/login`           |POST  |Driver login → access token + refresh token         |
|`POST /api/v1/auth/refresh`         |POST  |Exchange a refresh token for a new access token     |
|`POST /api/v1/auth/logout`          |POST  |Revoke the caller's own JWT → 204 No Content        |
|`POST /api/v1/locations`            |POST  |Single location report from driver app              |
|`GET /gtfs-rt/vehicle-positions`    |GET   |GTFS-RT feed (protobuf or JSON) — see Feed API Keys |
|`GET /gtfs-rt/trip-updates`         |GET   |GTFS-RT Trip Updates: measured delays for scheduled trips |
|`GET /gtfs-rt/service-alerts`       |GET   |GTFS-RT Service Alerts: the notices written for riders |
|`GET /api/v1/admin/notices`         |GET   |List rider notices                                  |
|`POST /api/v1/admin/notices`        |POST  |Publish a rider notice                              |
|`GET /api/v1/admin/notices/{id}`    |GET   |Read one rider notice                               |
|`PUT /api/v1/admin/notices/{id}`    |PUT   |Change a rider notice                               |
|`POST /api/v1/admin/notices/{id}/end`|POST |End a rider notice now                              |
|`GET /api/v1/admin/vehicles`        |GET   |List vehicles                                       |
|`POST /api/v1/admin/vehicles`       |POST  |Create/update vehicle                               |
|`GET /api/v1/admin/users`           |GET   |List users                                          |
|`POST /api/v1/admin/users`          |POST  |Create/update user                                  |
|`GET /api/v1/admin/api-keys`        |GET   |List feed API keys                                  |
|`POST /api/v1/admin/api-keys`       |POST  |Create a feed API key (raw key shown once)          |
|`DELETE /api/v1/admin/api-keys/{id}`|DELETE|Revoke a feed API key                               |
|`GET /api/v1/admin/audit`           |GET   |Audit log of admin changes and sign-ins             |
|`POST /api/v1/trips/start`          |POST  |Driver starts a trip (assigns vehicle to route/trip)|
|`POST /api/v1/trips/end`            |POST  |Driver ends a trip; optional `end_time` says when   |
|`POST /api/v1/admin/trips/{id}/end` |POST  |End any driver's active trip (admin)                |
|`GET /api/v1/admin/status`          |GET   |System health, active vehicles, feed stats          |

**Viewer accounts**

An account has one of three roles: `driver`, `admin` or `viewer`. A viewer
signs in to the admin UI and sees every page, and its token reads every
`GET` route under `/api/v1/admin/`, as an admin's does. Every other method is
refused with `403 admin access required`, on the pages and in the API alike:
`auth.RequireAdmin` and the admin UI's `requireAdminPage` let a viewer through for
`GET` and `HEAD` only (`model.AdminGateAllows`), so a route added later
needs nothing of its own. The driver API (`POST /api/v1/locations`,
`/api/v1/locations/history`, `/api/v1/trips/*`, `GET /api/v1/trips`,
`GET /api/v1/vehicles`, `GET /api/v1/map` and `GET /api/v1/agency`) refuses a
viewer with `403`, as it does a rider, so a
viewer can't hold a vehicle either: `POST /api/v1/admin/assignments` refuses
one with `409`, and making an account a viewer unassigns its vehicles in the
same transaction, refused with `409` while it has a trip running. On the Audit
log page a viewer sees who each row is by but not the address it came
from, and `GET /api/v1/admin/audit` leaves `actor_ip` out of a viewer's
entries. `POST /api/v1/auth/password`, with which a driver changes their own
password, is part of the driver API too.

**Paged admin lists**

`GET /api/v1/admin/vehicles` and `GET /api/v1/admin/users` return one page at a
time: 50 rows by default, 200 at most, chosen with `limit` and `offset`. The
page comes wrapped, in the same shape `GET /api/v1/admin/trips` uses. This is
`GET /api/v1/admin/vehicles?limit=1` on a fleet of more than one vehicle:

```json
{
  "count": 1,
  "has_more": true,
  "vehicles": [
    {
      "id": "bus-1",
      "label": "Bus 1",
      "agency_tag": "nairobi",
      "active": true,
      "created_at": "2026-11-13T08:00:00Z",
      "updated_at": "2026-11-13T08:00:00Z"
    }
  ]
}
```

The list is under `vehicles` or `users`, `count` is the number of rows in this
page, and `has_more` is `true` when more rows match than the page returned, so
a full page is never mistaken for the whole list.

**Upgrade note.** These two endpoints used to return a bare JSON array. A
client that read the array directly now has to read the `vehicles` or `users`
key.

`GET /api/v1/admin/vehicles/{vehicleID}/locations` carries the same `has_more`
field in its JSON body. Its CSV export (`?format=csv`) has no field to put it
in, so it sends an `X-Has-More: true` or `X-Has-More: false` response header
instead. A CSV with `X-Has-More: true` was cut off at `limit`: narrow the time
window or raise `limit` (1000 at most) to get the rest.

**Location Report Payload:**

Each location report is a single point sent directly from the Android app as it receives GPS fixes. The payload is deliberately minimal to reduce bandwidth consumption.

```json
{
  "vehicle_id": "vehicle-042",
  "trip_id": "t_5_0830",
  "route_id": "5",
  "start_date": "20260715",
  "latitude": -1.2921,
  "longitude": 36.8219,
  "bearing": 180.0,
  "speed": 8.5,
  "accuracy": 12.0,
  "timestamp": 1784094120,
  "occupancy_status": "MANY_SEATS_AVAILABLE"
}
```

The server updates its in-memory state with the latest position and persists the point to the database. Points older than a configurable staleness threshold (default 5 minutes) are excluded from the GTFS-RT feed.

> `trip_id`, `route_id` and `start_date` are all optional. `trip_id` is the GTFS `trip_id` and must be left empty when the driver only knows the route — never send a route id in `trip_id`. `route_id` is the GTFS `route_id`; when `trip_id` is empty it is the only thing a consumer can match on. `start_date` is the service date, `YYYYMMDD`, and is accepted only alongside `trip_id` or `route_id`. The feed's `TripDescriptor` carries the fields that were sent, plus `schedule_relationship` when `trip_id` is one of them: `UNSCHEDULED` when the schedule runs the trip by headway (`frequencies.txt` with `exact_times` 0 or blank), `SCHEDULED` otherwise. It is omitted entirely when both `trip_id` and `route_id` are empty.

> `occupancy_status` is optional too: how full the vehicle is, as the driver sees it. It is one of the GTFS-RT `OccupancyStatus` names `EMPTY`, `MANY_SEATS_AVAILABLE`, `FEW_SEATS_AVAILABLE`, `STANDING_ROOM_ONLY`, `CRUSHED_STANDING_ROOM_ONLY`, `FULL` or `NOT_ACCEPTING_PASSENGERS`, spelled exactly so; leave it out when the driver has not said. The feed's `occupancy_status` comes from the vehicle's latest report alone, so a driver app sends it with every report while the driver's choice stands, and a report without it clears it from the feed. Rider-reported vehicles never carry one.

**`POST /api/v1/locations` validation and error contract**

The ingest endpoint requires a driver JWT (`Authorization: Bearer <token>`)
and performs strict request validation before writing data:

- `Content-Type` must be `application/json` (charset parameters are allowed).
- The request body must contain exactly one JSON object.
- Unknown JSON fields are rejected.
- Standard payload validation still applies (`vehicle_id`, coordinates, timestamp).
- `trip_id` and `route_id` are capped at 100 characters; `start_date` must be a real `YYYYMMDD` date.
- `occupancy_status`, when sent, must be one of the seven names above.
- Reports are rate limited to one per five seconds per driver.
- The driver must be assigned to `vehicle_id`, the vehicle must be active, and
  the driver must have an active trip on it.
- A fix whose `accuracy` is over 100 metres is ignored: a phone that has lost
  its satellites reports a cell tower's position, hundreds of metres out. The
  vehicle stays where its last good fix put it, and leaves the feed once that
  is older than the staleness threshold. A report without `accuracy` is taken.

Response codes:

- `201 Created` — location accepted and persisted.
- `200 OK` — the report was valid but its fix was too coarse, and was ignored:
  neither persisted nor published. The body is `{"status":"ignored"}`.
- `400 Bad Request` — invalid JSON or payload validation failure.
- `401 Unauthorized` — missing, malformed, or expired bearer token.
- `403 Forbidden` — valid token whose role cannot use the driver API (a rider or viewer token),
  a driver not assigned to `vehicle_id` (including a `vehicle_id` that does not exist),
  or a vehicle an admin has deactivated. The server never creates a vehicle from a report.
- `409 Conflict` — the driver has no active trip on `vehicle_id` (start one with
  `POST /api/v1/trips/start` first), or a `trip_id` or `route_id` the report
  carries differs from the active trip's.
- `413 Content Too Large` — the body is over 1 MiB.
- `415 Unsupported Media Type` — non-JSON `Content-Type`.
- `429 Too Many Requests` — driver exceeded the ingest rate limit. `Retry-After`
  says how many seconds until the next report is taken.
- `500 Internal Server Error` — the location could not be persisted. The
  in-memory tracker is left untouched, so a failed write never reaches the
  GTFS-RT feed.

Examples:

```bash
# Valid request
curl -i -X POST http://localhost:8080/api/v1/locations \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"vehicle_id":"bus-1","route_id":"5","latitude":-1.29,"longitude":36.82,"timestamp":'"$(date +%s)"'}'

# Missing bearer token -> 401
curl -i -X POST http://localhost:8080/api/v1/locations \
  -H "Content-Type: application/json" \
  -d '{"vehicle_id":"bus-1","latitude":-1.29,"longitude":36.82,"timestamp":'"$(date +%s)"'}'

# Invalid content type -> 415
curl -i -X POST http://localhost:8080/api/v1/locations \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: text/plain" \
  -d '{"vehicle_id":"bus-1","latitude":-1.29,"longitude":36.82,"timestamp":'"$(date +%s)"'}'

# Trailing JSON value -> 400
curl -i -X POST http://localhost:8080/api/v1/locations \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"vehicle_id":"bus-1","latitude":-1.29,"longitude":36.82,"timestamp":'"$(date +%s)"'}{"extra":1}'
```

`$TOKEN` is the JWT returned by `POST /api/v1/auth/login`. The examples use
`$(date +%s)` rather than a fixed timestamp because reports more than five
minutes from server time are rejected with `400`.

**Data Retention & Privacy**

`location_points` is the highest-volume table in the system: the server stores one row per vehicle per reporting interval. Fifty vehicles reporting every 10 seconds is 5 rows a second — about 157.7 million rows a year, or roughly 105 million if vehicles only report across a 16-hour service day. That data is also a per-driver GPS trace, which most agencies should not keep indefinitely.

The server can delete location points once they pass a configured age:

|Variable                   |Default|Purpose                                               |
|---------------------------|-------|------------------------------------------------------|
|`LOCATION_RETENTION_PERIOD`|`0`    |How long to keep location points. `0` disables pruning|
|`LOCATION_PRUNE_INTERVAL`  |`1h`   |How often the pruner runs                             |
|`LOCATION_PRUNE_BATCH_SIZE`|`10000`|Maximum rows deleted per statement                    |

These settings also appear, alongside every other variable the server reads, in
[`docs/configuration.md`](docs/configuration.md).

Notes for operators:

- **Retention is off by default.** With `LOCATION_RETENTION_PERIOD` unset (or `0`), history is kept forever, which is the behavior of every release before this feature. Pruning starts only when an agency opts in.
- **Deletion is permanent.** There is no archival or export step; pruned points are gone. Export anything worth keeping before enabling retention.
- **Retention is measured from server receipt time** (`received_at`), not the device-reported `timestamp` in the payload. A driver phone with a wrong clock can therefore neither keep its history past the retention period nor have it deleted early.
- Deletes run in batches of `LOCATION_PRUNE_BATCH_SIZE`, each in its own transaction, so clearing a large backlog does not hold locks long enough to stall location ingest.
- The first pass runs one full interval after startup, not at boot.
- Agencies should pick a retention period consistent with local law and their own driver-privacy policy.

Example — keep 90 days of history, sweeping hourly:

```bash
export LOCATION_RETENTION_PERIOD=2160h
export LOCATION_PRUNE_INTERVAL=1h
```

**Feed API Keys**

The GTFS-RT feeds, `GET /gtfs-rt/vehicle-positions`,
`GET /gtfs-rt/trip-updates` and `GET /gtfs-rt/service-alerts`, are the only
data endpoints the server can serve without authentication. An agency that
doesn't want its live fleet positions on the open internet can require an API
key on all three:

|Variable           |Default|Purpose                                          |
|-------------------|-------|-------------------------------------------------|
|`FEED_AUTH_ENABLED`|`false`|Require an `X-API-Key` header on the GTFS-RT feeds|

**Upgrade note.** Feed auth is off by default, so upgrading changes nothing on
its own. Turning it on is a breaking change for feed consumers: every consumer
that doesn't send a key starts getting `401`. Issue keys first, then flip the
flag.

`FEED_AUTH_ENABLED` accepts only what Go's `strconv.ParseBool` accepts —
`true`/`false`, `1`/`0`, `t`/`f`, and their capitalizations. Anything else
(`yes`, `on`, a typo) stops the server at startup instead of falling back to a
default, so a misspelled flag can't leave the feed public while you believe it
is locked.

Keys are managed through the admin API, which needs an admin JWT:

```bash
# Create a key. The raw key is in this response and nowhere else — only its
# SHA-256 hash is stored, so it can never be recovered or re-displayed.
curl -X POST http://localhost:8080/api/v1/admin/api-keys \
  -H "Authorization: Bearer $ADMIN_JWT" \
  -H "Content-Type: application/json" \
  -d '{"name":"transit-app"}'
# 201 {"id":1,"name":"transit-app","active":true,"last_used_at":null,...,"key":"<raw key>"}

# List keys — metadata only, hashes are never returned
curl http://localhost:8080/api/v1/admin/api-keys \
  -H "Authorization: Bearer $ADMIN_JWT"

# Revoke a key -> 204, or 404 if no key has that id
curl -X DELETE http://localhost:8080/api/v1/admin/api-keys/1 \
  -H "Authorization: Bearer $ADMIN_JWT"

# Read the feed with a key
curl -H "X-API-Key: <raw key>" \
  'http://localhost:8080/gtfs-rt/vehicle-positions?format=json'
```

With `FEED_AUTH_ENABLED=true` the feed returns `401` and a JSON error body for a
missing (`missing API key`), unknown (`invalid API key`), or revoked
(`inactive API key`) key.

Notes for operators:

- **Revoking deactivates, it doesn't delete.** `DELETE` clears the key's active
  flag and keeps the row, so `last_used_at` survives — which is exactly what you
  want to look at when you're revoking a key.
- Keys are 32 random bytes from `crypto/rand`, hex-encoded, and stored only as a
  SHA-256 hash. bcrypt is deliberately not used: its work factor protects
  low-entropy passwords and would add latency to the busiest endpoint in the
  system for no gain against a 256-bit random value.
- `last_used_at` is best-effort and coarse. The server writes it at most once a
  minute per key, so it can trail a key's latest request by up to a minute. If
  that write fails the request is still served and the failure is logged, so an
  audit column can't take the feed down.
- For local development, [`seed_dev.sql`](seed_dev.sql) seeds the key
  `local-dev-feed-key`. It is public in this repository — never use it anywhere
  but a local machine.
- Per-key rate limiting isn't implemented yet; the feed is unthrottled.

**`POST /api/v1/auth/logout` — token revocation**

JWTs are stateless, so until now the only way to end a session early was to
rotate `JWT_SECRET`, which logs out every user at once. Logout records the
token's `jti` claim in a `revoked_tokens` blocklist, and every authenticated
request checks it, so a single token can be retired for the rest of its
lifetime.

- Authenticated (`Authorization: Bearer <token>`), but not admin-only — every
  user can log themselves out.
- Revokes the caller's own token; there is no way to revoke someone else's.
- Also deletes every refresh token belonging to the caller, so a revoked
  access token cannot be traded straight back in for a new one. Refresh tokens
  are not per-device, so this signs the user out everywhere.
- Returns `204 No Content` on success, `401 Unauthorized` without a valid
  token, and `500 Internal Server Error` if the revocation can't be recorded.
- The revocation check fails closed: if the database is unreachable,
  authenticated requests are rejected rather than allowed through.
- The admin UI's `vp_session` cookie carries the same JWT, so logging out
  through the API also ends that browser session (and vice versa).

```bash
# Log in, use the token, then revoke it
TOKEN=$(curl -s -X POST http://localhost:8080/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"email":"admin@test.com","password":"password"}' | jq -r .token)

curl -i -X POST http://localhost:8080/api/v1/auth/logout \
  -H "Authorization: Bearer $TOKEN"          # -> 204 No Content

curl -i http://localhost:8080/api/v1/admin/status \
  -H "Authorization: Bearer $TOKEN"          # -> 401 {"error":"invalid token"}
```

Every token carries a `jti`, and a token without one — staff or rider — is
rejected with `401`, since it could never be revoked; riders sign out with
`POST /api/v1/rider/logout`. On rollout, rider tokens issued before this change
carry no `jti` and receive `401` after the upgrade: `start` and `tripStatus`
calls re-register once automatically on a `401`, while a mid-ride position
upload clears the stored token and ends the ride (re-registering on the next
`start` or `tripStatus`, so the rider must start a new ride to resume
reporting).

Each logout adds a row to `revoked_tokens`. A row is deleted an hour after its
token expired, when that token is refused anyway, by the pass that deletes
expired refresh tokens (`REFRESH_TOKEN_PRUNE_INTERVAL`).

**`POST /api/v1/auth/refresh` — renewable access tokens**

A 24-hour bearer token is 24 hours of damage if a driver's phone is lost, but
an access token short enough to limit that used to mean drivers
re-authenticating mid-shift. Refresh tokens separate the two lifetimes: a
renewable access token plus a long-lived, revocable, hashed-at-rest refresh
token.

`ACCESS_TOKEN_TTL` defaults to **15m**. The Android and iOS driver apps and the
simulator all refresh the access token before it expires, so a short token does
not cut off a driver's reports mid-shift.

Login returns both tokens:

```json
{
  "token": "<deprecated alias for access_token>",
  "access_token": "eyJhbGciOiJIUzI1NiIs...",
  "refresh_token": "3f9a...c1",
  "expires_in": 900
}
```

- `token` is **deprecated** and repeats `access_token` verbatim. New clients
  should read `access_token`, as the Android app, the iOS app and the
  simulator all do. `token` stays in the response permanently, with no
  planned removal, so that clients written against older releases, including
  tools an agency built itself, keep working.
- `expires_in` is the access token's lifetime in seconds.
- `refresh_token` is an opaque 32-byte random value, not a JWT. Only its
  SHA-256 hash is stored, so a database disclosure yields no usable tokens.

When an access token expires, exchange the refresh token for a new pair:

```bash
curl -s -X POST http://localhost:8080/api/v1/auth/refresh \
  -H "Content-Type: application/json" \
  -d '{"refresh_token":"3f9a...c1"}'
```

The response has the same shape as login, so one client-side model parses both.

**Refresh tokens are single-use.** Every refresh consumes the token presented
and returns a replacement; clients must store the new `refresh_token` from each
response. A consumed token stops working, which means a stolen one stops
working as soon as the legitimate client next refreshes. Presenting a consumed
token is rejected, logged, and revokes every refresh token the user holds: the
server cannot tell a client retrying a lost response from a thief replaying a
stolen token, so both have to log in again. An access token already issued
keeps working until it expires.

**Refresh one request at a time.** Because a spent token revokes everything, a
client that sends two refreshes with the same token ends its own user's
sessions: one request wins, the other counts as a replay, and the replacement
the winner was just given is revoked with the rest. Make refresh single-flight.
When a request gets a `401`, start one refresh, and have any request that fails
while it is running wait for its result instead of starting another. A lost
response is different: if the server processed the refresh and the reply never
arrived, the retry presents a spent token and the user has to log in again. Both
driver apps refresh this way, a minute before the access token expires and
again after a `401`.

Response codes:

- `200 OK` — new access and refresh tokens issued.
- `400 Bad Request` — invalid JSON, unknown field, trailing data, or a missing
  `refresh_token`.
- `401 Unauthorized` — the token is unknown, expired, already used, or its
  owner has been deleted or deactivated. All five return an identical
  `{"error":"invalid or expired refresh token"}` body: which one it is would
  tell an attacker something.
- `413 Content Too Large` — the body is over 1 KiB.
- `415 Unsupported Media Type` — non-JSON `Content-Type`.
- `429 Too Many Requests` — per-IP rate limit. The endpoint is unauthenticated,
  so it is limited like login, but on a separate budget of 60 a minute: a
  burst of refreshes from one address never blocks logins from it. `Retry-After`
  says how many seconds to wait.
- `500 Internal Server Error` — the token could not be read or rotated, or
  revoking the user's tokens after a replay failed.

**Upgrading:** the default access token lifetime is now 15 minutes, down from
24 hours. A client that cannot refresh gets a `401` once its access token is 15
minutes old; the deprecated `token` field keeps it compiling and parsing, but
does **not** protect it from the shorter lifetime. Older builds of the driver
apps are such clients: see `ACCESS_TOKEN_TTL` in
[`docs/configuration.md`](docs/configuration.md) before upgrading the server.

Both lifetimes are configurable:

|Variable            |Default|Purpose                                   |
|--------------------|-------|------------------------------------------|
|`ACCESS_TOKEN_TTL`  |`15m`  |How long an API access token stays valid  |
|`REFRESH_TOKEN_TTL` |`168h` |How long a refresh token stays valid (7d) |

The server refuses to start if `ACCESS_TOKEN_TTL` is not positive or
`REFRESH_TOKEN_TTL` is not longer than it — a refresh token that expires before
the access token it renews has nothing to renew.

The admin UI's browser session is unaffected and still lasts 24 hours: the
`vp_session` cookie is the whole session and the browser has no refresh flow.

Every login and every refresh adds a row to `refresh_tokens`. Rows past their
`expires_at` are deleted every `REFRESH_TOKEN_PRUNE_INTERVAL` (default `1h`), so
the table holds the tokens issued within the last `REFRESH_TOKEN_TTL`, plus at
most one interval's worth that have since expired. Consumed tokens are kept
until they expire, so a replay before then is still recognised as reuse rather
than as an unknown token.

**Technology Stack:**

- **Language:** Go (aligns with Maglev and OTSF’s server-side direction)
- **HTTP framework:** Chi or stdlib `net/http` with middleware
- **Database:** SQLite for small deployments, PostgreSQL for larger ones (abstracted behind a repository interface)
- **Protobuf:** `google.golang.org/protobuf` with the official `gtfs-realtime.proto`
- **Authentication:** JWT tokens for driver auth, API keys for feed consumers
- **Deployment:** Single binary, Dockerfile, docker-compose for the full stack

### 3.2 Android Driver App (Kotlin)

The Android app is the primary data collection tool. It must be dead simple for drivers to use (many of whom may have limited smartphone experience) and reliable in sending location data to the server while the driver is on a trip.

The app sends location reports directly to the server as they are captured. If the network is unavailable, the app shows a clear warning to the driver and keeps each report it could not send on the phone, then uploads them in batches to `POST /api/v1/locations/history` once it can. They go to location history only, for trip playback and analytics: the GTFS-RT feed reflects only the *current* position of each vehicle. v1 dropped them; see [v2: Offline Queuing and Sync](#v2-offline-queuing-and-sync).

**Core User Flow:**

```
[Login screen] → Enter email address + password
        ↓
[Select vehicle] → Pick from assigned vehicle list
        ↓
[Select route/trip] → Pick from today's scheduled trips
        ↓
[Tracking active] → Large, clear status indicator
  - Green: "Tracking - Connected"
  - Red: "No connection" or "GPS unavailable"
        ↓
[End trip] → Large button, confirmation dialog
```

**Location Reporting:**

- **Location capture:** Android `FusedLocationProviderClient` running as a foreground service with a persistent notification that names the route, its schedule status and the next stop. Location updates every 10 seconds (configurable).
- **Direct send:** Each location fix is immediately POSTed to the server via Retrofit/OkHttp. One that fails for want of a connection is kept for location history; one the server refuses is logged and dropped, not retried.
- **Connection status:** The app monitors network availability and displays a clear visual indicator to the driver. When the network is unavailable, the app goes on capturing GPS fixes and keeps the ones it cannot send, as above.
- **Battery optimization:** The app must request exemption from battery optimization (Doze mode) during active tracking. The foreground service notification ensures Android doesn’t kill the process. GPS polling interval is configurable to balance accuracy vs. battery drain.

**UI Design Principles (for driver usability):**

- Large touch targets (minimum 48dp, prefer 64dp+ for primary actions)
- High-contrast colors, minimal text
- Status always visible at a glance (green = connected and sending; red = problem)
- Trip start/stop are the only two primary actions
- No complex navigation or settings during active tracking
- Supports right-to-left (RTL) layouts for Arabic, Urdu, etc.
- Localization-ready from day one (English + string extraction for future translations)

**Technology Stack:**

- **Language:** Kotlin
- **UI:** Jetpack Compose (Material 3)
- **Location:** Google Play Services `FusedLocationProviderClient`
- **Networking:** Retrofit + OkHttp (with interceptor for auth token injection)
- **DI:** Hilt
- **Architecture:** MVVM with Repository pattern

### 3.3 Admin Interface

A lightweight web-based admin panel for transit operators to manage the system. This can be a simple server-rendered UI (Go templates) or a minimal React SPA served by the Go server — the contributor should propose an approach during the community bonding period.

**Admin Capabilities:**

- View active vehicles on a map (Leaflet/OpenStreetMap — no Google Maps API key required)
- Create/edit/deactivate vehicles and user accounts
- Assign users to vehicles
- View trip history and location trails
- Monitor feed health (last update time, number of active vehicles, error rates)
- Download location data as CSV for analysis

## 4. Technical Prerequisites

This project requires a contributor comfortable working across both a Go backend and an Android app. Given the GSoC timeline and the project’s advanced rating, the ideal candidate is an undergraduate with prior experience in at least one of these domains and willingness to learn the other quickly.

**Required:**

- Proficiency in at least one of: Go or Kotlin/Android
- Working familiarity with the other (willing to ramp up quickly during community bonding)
- Understanding of REST API design and HTTP
- Experience with relational databases (SQL)
- Git and collaborative open-source development workflows

**Strongly Preferred:**

- Experience with Android foreground services and background processing
- Familiarity with Protocol Buffers
- Understanding of GPS/location services on mobile devices
- Experience with authentication systems (JWT, API keys)

**Nice to Have:**

- Familiarity with GTFS or GTFS-RT data formats
- Experience deploying server applications (Docker, Linux)
- Interest in transit, urban mobility, or international development

## 5. Milestones and Timeline

This timeline follows the GSoC 2026 standard coding period (May 25 – August 24, 2026) at approximately 27 hours/week. The contributor may request an extended timeline (up to 22 weeks) if needed, with mentor approval.

### Community Bonding Period (May 1 – May 24)

- Set up development environments: Go toolchain, Android Studio, protobuf compiler
- Read and understand the GTFS-RT specification, particularly the `VehiclePosition` message
- Review the Maglev codebase (Go) to understand OTSF coding conventions
- Review the OBA Android codebase to understand existing patterns
- Research transit operations in 1–2 target regions (understand how drivers currently operate, what phone models are common, what network conditions are like)
- Propose and agree on: database schema, API contract, admin UI approach, Android architecture
- Set up CI (GitHub Actions) for both the server and Android projects

### Milestone 1: Server Foundation + GTFS-RT Feed (~60 hours, Weeks 1–3)

**Deliverable:** A running Go server that accepts location reports via REST API and serves a valid GTFS-RT Vehicle Positions protobuf feed.

- Initialize Go project with module structure, CI, and linting
- Define and compile `gtfs-realtime.proto` into Go code
- Implement the database schema and repository layer:
  - Vehicles table (id, label, agency_tag, active, created_at, updated_at)
  - Users table (id, name, email, password_hash, role, created_at, updated_at)
  - User vehicles table (user_id, vehicle_id) — join table for many-to-many user/vehicle assignments, composite primary key
  - Trips table (id, user_id, vehicle_id, route_id, gtfs_trip_id, start_time, end_time, status, created_at, updated_at)
  - Location points table (id, user_id, vehicle_id, trip_id, lat, lon, bearing, speed, accuracy, source_type, recorded_at, received_at) — `source_type` is an enum/string column (e.g. `driver_app`, `crowdsourced`, `avl_import`) defaulting to `driver_app`; allows filtering and applying different trust/accuracy thresholds per data source in the future
- Implement `POST /api/v1/locations` — accept a location report, validate, persist, update in-memory state
- Implement `GET /gtfs-rt/vehicle-positions` — build a `FeedMessage` from in-memory state and serialize to protobuf
- Add JSON output option for debugging (`?format=json`)
- Write integration tests: submit locations, fetch feed, verify protobuf contents
- Validate output against a GTFS-RT validator tool

**Exit Criteria:** The server accepts location POSTs and produces a valid GTFS-RT Vehicle Positions feed. The feed can be consumed by the [GTFS-RT Validator](https://github.com/MobilityData/gtfs-realtime-validator) without errors.

### Milestone 2: Authentication + Admin API (~50 hours, Weeks 3–5)

**Deliverable:** The server has secure authentication for drivers and API consumers, plus admin endpoints for managing vehicles and drivers.

- Implement user authentication:
  - `POST /api/v1/auth/login` — email + password → JWT token
  - `POST /api/v1/auth/logout` — revoke the caller's token server-side
  - JWT middleware for all authenticated endpoints
  - `POST /api/v1/auth/refresh` — refresh token flow with rotation
- Implement API key authentication for feed consumers (separate from user auth)
- Implement admin CRUD endpoints:
  - Vehicles: create, read, update, deactivate
  - Users: create, read, update, deactivate
  - User–vehicle assignments: manage many-to-many relationships
  - Trips: start, end, list active, list historical
- Implement basic authorization (admin vs. user roles)
- Implement system status endpoint (`GET /api/v1/admin/status`)
- Write tests for auth flows and admin operations

**Exit Criteria:** Users can log in and submit locations with a valid token. Unauthorized requests are rejected. Admins can manage vehicles and users via the API.

-----

> **⏰ Midterm Evaluation (July 6–10)**
>
> At this point, the contributor should have a functional server that: (1) authenticates drivers, (2) ingests location reports, (3) serves a valid GTFS-RT feed, and (4) has admin management endpoints. The server should be deployable via Docker. The mentor evaluates progress, adjusts scope if needed, and confirms direction for the Android app work.

-----

### Milestone 3: Android App — Core Tracking (~80 hours, Weeks 5–8)

**Deliverable:** A working Android app that captures GPS locations continuously via a foreground service and sends them directly to the server.

- Set up Android project (Kotlin, Jetpack Compose, Hilt)
- Implement login screen (email + password → JWT from server)
- Implement vehicle selection and trip start/end flow
- Implement location tracking foreground service:
  - `FusedLocationProviderClient` with configurable interval (default 10s)
  - Persistent notification showing tracking status
  - Direct POST of each location fix to the server
- Implement connection status monitoring:
  - Visual indicator: green (connected, sending) / red (no connection or GPS unavailable)
  - Graceful handling of failed sends (log and skip, do not crash)
- Implement the main tracking UI:
  - Connection status indicator
  - Trip duration and distance counters
  - Large “End Trip” button
- Handle edge cases:
  - App killed by OS → foreground service restarts, resumes tracking
  - GPS unavailable → show warning, continue attempting to acquire fix
  - Token expired → prompt re-authentication
  - Network unavailable → clear visual warning, continue capturing GPS (send resumes when connection returns)

**Exit Criteria:** The app can track a driver’s location for an extended period (30+ minutes), sending each fix to the server in near-realtime. Location points appear in the GTFS-RT feed within seconds of being sent. The foreground service survives the app being backgrounded.

### Milestone 4: Admin Interface + End-to-End Polish (~80 hours, Weeks 8–10)

**Deliverable:** A functional admin web interface and polished end-to-end user experience.

- Build admin web UI:
  - Dashboard: active vehicles count, feed health, last update times
  - Vehicle map: Leaflet/OSM showing current vehicle positions
  - Vehicle management: CRUD interface
  - User management: CRUD interface, vehicle assignment
  - Trip history: searchable list with location trail visualization
- Polish the Android app:
  - Handle all permission request flows (location, notification, battery optimization)
  - Add onboarding screens explaining permissions
  - Test on low-end Android devices (Android 8.0+, 2GB RAM)
  - Localization setup (English + string extraction for future translations)
  - Dark mode support
- Polish the server:
  - Request rate limiting
  - Configurable staleness threshold for GTFS-RT feed
  - Health check endpoint for monitoring
  - Structured logging (JSON) for production debugging

**Exit Criteria:** Admin can manage the system through a web browser. The Android app handles all permission and lifecycle edge cases gracefully. The system works end-to-end: driver opens app → starts trip → drives → locations appear in GTFS-RT feed → admin sees vehicle on map.

### Milestone 5: Documentation, Testing & Deployment (~80 hours, Weeks 10–12)

**Deliverable:** Production-ready documentation and comprehensive testing.

- Write deployment documentation:
  - Quick-start guide (docker-compose up → working system)
  - Production deployment guide (PostgreSQL, reverse proxy, TLS, systemd)
  - Android APK distribution guide (sideloading for agencies without Play Store access)
  - Operator manual: how to onboard drivers, manage vehicles, monitor feed health
- Write architecture documentation:
  - System architecture diagram
  - API reference ([OpenAPI 3.1 spec](openapi.yaml))
  - Data retention and privacy considerations
- Comprehensive testing:
  - Server: unit tests, integration tests, GTFS-RT feed validation
  - Android: unit tests for location service, UI tests for critical flows
  - End-to-end: simulated multi-vehicle scenario
  - Stress testing: 50+ simultaneous vehicles reporting
- Create a demo environment:
  - Pre-loaded sample GTFS data for a fictional agency
  - Script to simulate multiple vehicles sending location data
  - Connect demo feed to a local OBA server instance to show the full loop

**Exit Criteria:** A transit agency IT person can follow the documentation to deploy the system from scratch. All tests pass. The demo environment works and can be shown to prospective agency partners.

-----

> **📦 Final Submission (August 24)**
>
> **Final Evaluation (August 24 – August 31)**

-----

## 6. Deliverables Summary

|#|Deliverable                                |Format                              |
|-|-------------------------------------------|------------------------------------|
|1|Go server with GTFS-RT feed generation     |Open-source repository, Docker image|
|2|Android driver tracking app                |Open-source repository, signed APK  |
|3|Admin web interface                        |Bundled with server                 |
|4|API documentation (OpenAPI spec)           |Markdown + generated docs           |
|5|Deployment guide (quick-start + production)|Markdown                            |
|6|Operator manual                            |Markdown                            |
|7|Architecture documentation                 |Markdown + diagrams                 |
|8|Demo environment with simulator            |Docker-compose + scripts            |
|9|Blog post / project report                 |Published on OTSF website           |

## 7. Risks and Mitigations

|Risk                                                                                 |Likelihood|Impact|Mitigation                                                                                                                                                                                                                         |
|-------------------------------------------------------------------------------------|----------|------|-----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
|Contributor unfamiliar with Go or Android (one of the two)                           |High      |Medium|Community bonding period includes intensive ramp-up on the weaker skill; project is structured so server (Milestones 1–2) and Android (Milestones 3–4) are sequential, allowing focused learning                                   |
|Android background location tracking is killed by aggressive OEM battery optimization|Medium    |High  |Use foreground service with persistent notification; document per-manufacturer workarounds (Xiaomi, Samsung, Huawei are known offenders); test on [dontkillmyapp.com](https://dontkillmyapp.com) devices                           |
|Scope is too large for 12 weeks                                                      |Medium    |Medium|Milestones are ordered by priority — Milestones 1–3 represent the core MVP. Admin UI (Milestone 4) and docs (Milestone 5) can be simplified if time is tight. The contributor can also request a timeline extension up to 22 weeks.|
|GTFS-RT protobuf generation has subtle spec compliance issues                        |Low       |Medium|Validate feed output against the MobilityData GTFS-RT Validator early and often; study existing feeds from agencies like MBTA and King County Metro as reference implementations                                                   |
|No real transit agency available for testing                                         |Low       |Low   |Build a vehicle simulator that generates realistic GPS traces along GTFS routes; use this for all testing and demos. Real-world testing with a partner agency is a stretch goal.                                                   |
|Network conditions are worse than expected in target regions                         |Medium    |Medium|Both driver apps keep the positions they cannot send and upload them later for location history, so a trip's history fills in after an outage; riders see the vehicle only while it is connected. Clear UX communicates connection status to the driver.|

## 8. How This Connects to OneBusAway

The output of this project is a GTFS-RT Vehicle Positions feed, with a Trip Updates feed beside it. [Maglev](https://github.com/OneBusAway/maglev), the OneBusAway server written in Go, reads the positions feed as-is and shows the vehicles: once a transit agency deploys the Vehicle Tracker server and equips its drivers with the app, the feed can be pointed at a Maglev instance as a realtime data source, with no changes to Maglev. The Java OneBusAway server (the application suite that onebusaway-docker runs, as of 2.7.2) builds vehicle records only from a trip updates feed and uses a vehicle position only to place the vehicle of a trip update, so it needs both. `GET /gtfs-rt/trip-updates` carries the measured delay and `vehicle.id` of one eligible driver vehicle per scheduled trip instance. It keeps that vehicle while its report is eligible. With `ARRIVAL_PREDICTIONS_ENABLED` on, it also carries a predicted arrival at each stop ahead, learned from how long vehicles took between those stops before ([`docs/arrival-predictions.md`](docs/arrival-predictions.md)). An exact departure in `frequencies.txt` is measured against the timetable shifted to its run’s start time. A vehicle whose delay is not known (a trip running by headway alone, a driver who gave only the route, a vehicle off its route or more than 90 minutes off its timetable, or a rider-reported trip) is left out of it rather than published as on time, so the Java server does not show that vehicle at that moment. [docs/deployment.md](docs/deployment.md#11-connecting-the-feed-to-onebusaway) shows how to point each server at the feeds.

A third feed, `GET /gtfs-rt/service-alerts`, carries what the agency tells its riders: a detour, a stop that has moved, no service on a route. An admin writes a notice on the **Rider notices** page of the admin UI, or a script posts it to `/api/v1/admin/notices`, saying what is happening, which routes and stops it covers and until when. The feed sends each notice that has not ended as one GTFS-RT `Alert`, from its next fetch, and Maglev shows it beside the arrivals of those routes and stops once the feed is its `service-alerts-url`. The notice's page also prints a sheet for each stop it reaches, to tape up for riders who have no app. [`docs/operator-manual.md`](docs/operator-manual.md#rider-notices) has the page, and [`docs/deployment.md`](docs/deployment.md#11-connecting-the-feed-to-onebusaway) has what the feed carries.

This makes the Vehicle Tracker a force multiplier for OBA adoption: it removes the single biggest prerequisite (an AVL system) that has historically prevented transit agencies in developing countries from using OneBusAway. A city that has a GTFS static feed and a fleet of Android phones can go from zero realtime data to a working Maglev deployment in a day.

The Vehicle Tracker server is intentionally built as a standalone service (not integrated into Maglev) so that it can be deployed independently by agencies that may not run their own OBA server, and so that the GTFS-RT feed can be consumed by any compliant application, not just OneBusAway.

## 9. Future Work

### v2: Offline Queuing and Sync

Left out of v1 to keep the GSoC scope achievable, and built since in both driver apps, more simply than first planned. A report that fails for want of a connection is kept on the phone, up to 8,640 of them, and uploaded later, up to 80 at a time so that a batch gets through on weak 2G, to `POST /api/v1/locations/history`, which takes up to 500. The server stores those positions in location history only, for trip playback and analytics, never in the GTFS-RT feed, and takes none older than 24 hours. The driver's status card counts them ("12 reports to send when online"). Each phone keeps them under the driver and server they were taken for and never uploads them as another driver's. What drivers see is in [`docs/operator-manual.md`](docs/operator-manual.md).

### Other Future Work

- **Arrival predictions:** Built since, off by default (`ARRIVAL_PREDICTIONS_ENABLED`). The server learns stop-to-stop times from the trails of ended trips, and the Trip Updates feed carries a predicted arrival at each stop ahead. On a large agency's bus times for the second half of October 2026, learned from the weeks before, its mean miss was 114 s, against 160 s for the timetable plus the measured delay. [`docs/arrival-predictions.md`](docs/arrival-predictions.md) has how it works and how to measure it on your own trips first
- **Driver incentives and gamification:** Track on-time performance, route adherence, and other metrics to help agencies improve service quality
- **Passenger counting:** Integrate with Android’s camera or simple tap-counter UI to estimate ridership
- **Multi-agency support:** Add tenant isolation so a single server instance can serve multiple transit agencies
- **Push notifications for operators:** Built since as alerts. The admin UI's Alerts page flags a vehicle gone quiet, not moving, off its route or bunched, and a block's next trip not started, and the server can post each alert to a Slack, Google Chat or Microsoft Teams channel, or an endpoint of your own (`ALERT_WEBHOOK_URL`, see [`docs/configuration.md`](docs/configuration.md#alert-webhook)). There is no app for dispatchers: a phone hears of an alert through the chat app
- **iOS driver app:** Built since, with CarPlay: see [iOS driver app](#ios-driver-app-with-carplay) above
- **Integration with The Transit Clock:** Connect the vehicle positions to The Transit Clock for more sophisticated arrival prediction
- **OBACloud hosted offering:** Offer Vehicle Tracker as a managed service through OBACloud so agencies don’t need to run their own server

## 10. References

- [GTFS-RT Specification](https://gtfs.org/documentation/realtime/proto/)
- [GTFS-RT Vehicle Positions — Google reference](https://developers.google.com/transit/gtfs-realtime)
- [GTFS-RT Validator (MobilityData)](https://github.com/MobilityData/gtfs-realtime-validator)
- [gtfs-realtime-bindings (MobilityData)](https://github.com/MobilityData/gtfs-realtime-bindings) — the upstream bindings; the server links the identical generated types from [`github.com/OneBusAway/go-gtfs/proto`](https://github.com/OneBusAway/go-gtfs) instead, because both register the same protobuf file names and linking both panics the registry
- [Maglev — OneBusAway next-generation server (Go)](https://github.com/OneBusAway/maglev)
- [OneBusAway Android app](https://github.com/OneBusAway/onebusaway-android)
- [OneBusAway REST API documentation](https://developer.onebusaway.org/api/where)
- [Android Foreground Services documentation](https://developer.android.com/develop/background-work/services/foreground-services)
- [Android FusedLocationProviderClient](https://developers.google.com/android/reference/com/google/android/gms/location/FusedLocationProviderClient)
- [Don’t Kill My App — OEM battery optimization reference](https://dontkillmyapp.com)
- [GSoC 2026 Timeline](https://developers.google.com/open-source/gsoc/timeline)
- [GSoC Contributor Time Management Guide](https://google.github.io/gsocguides/student/time-management-for-students)
