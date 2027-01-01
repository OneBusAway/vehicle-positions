# Architecture

This document describes the architecture of **vehicle-positions**, a service that ingests real-time vehicle location reports and generates a GTFS-Realtime Vehicle Positions feed.

It outlines the system's core components, module structure, data flow, and how the service processes location reports to produce the live feed consumed by transit applications.

---

## Table of Contents

1. [Design Goals](#1-design-goals)
2. [Core Concepts](#2-core-concepts)
3. [System Overview](#3-system-overview)
4. [Component Architecture](#4-component-architecture)
5. [Data Flow](#5-data-flow)
6. [Interfaces & Modules](#6-interfaces--modules)
7. [Extending the System](#7-extending-the-system)
8. [Rider Mode](#8-rider-mode)
9. [iOS Driver App and CarPlay](#9-ios-driver-app-and-carplay)

---

## 1. Design Goals

### 1.1 Problem Statement

Transit agencies and GTFS-Realtime consumers require a reliable, low-latency source of vehicle location data. Driver applications periodically submit GPS location reports via an HTTP API, and the system must validate and persist these reports while making the latest vehicle positions available to feed consumers with minimal latency.

### 1.2 Scope

This document describes the current server architecture: authenticated driver location ingestion, PostgreSQL-backed operational data, in-memory vehicle tracking, GTFS-Realtime feeds, a browser-based admin application, and supporting services for schedule-aware tracking, rider-reported positions, reporting, alerts, and operational monitoring. Optional capabilities, such as rider mode and feed API-key authentication, are enabled through configuration.

### 1.3 High-Level Requirements

The server provides the following capabilities:

- Authenticate drivers and accept validated vehicle location reports, including report history uploads.
- Persist operational data in PostgreSQL, including vehicles, users, assignments, trips, location history, API keys, and rider-mode records.
- Maintain an in-memory tracker of current driver vehicle positions and generate GTFS-Realtime VehiclePositions and TripUpdates feeds; also expose service alerts.
- Load and refresh a GTFS static schedule for the driver trip catalog and schedule-aware processing, with a cached-feed fallback.
- Provide driver trip and vehicle APIs, account login/refresh/logout flows, and an optional rider registration and reporting API.
- Provide a browser-based admin UI and protected admin APIs for managing users, vehicles, assignments, trips, API keys, alerts, reports, notices, and audit history.
- Exclude stale vehicle positions from feeds and restore recent driver vehicle state from PostgreSQL at startup.
- Expose liveness (`/health`), readiness (`/ready`), admin health information, and optional token-protected Prometheus metrics (`/metrics`).
- Run configured retention and background processing tasks, and shut down gracefully on `SIGINT` / `SIGTERM`.

---

## 2. Core Concepts

### 2.1 Architectural Style

The service is a single Go server binary with a layered, package-oriented architecture. `internal/app` composes the application: it reads configuration, initializes shared runtimes, registers routes and middleware, and manages startup and shutdown. The standard library `net/http` `ServeMux` is used for routing; authentication, authorization, rate limiting, request accounting, and other cross-cutting behavior are applied through handler wrappers.

The main responsibilities are separated across packages:

- **Application wiring** (`internal/app/`) — configuration, dependency construction, route registration, background runtimes, and lifecycle management.
- **HTTP and admin surfaces** (`internal/api/`, `internal/admin/`, `internal/httpx/`) — driver, rider, and admin APIs; the embedded browser-based admin UI; shared HTTP helpers and request logging.
- **Authentication and authorization** (`internal/auth/`) — login and refresh-token flows, JWT validation, role checks, feed API keys, and rate limiters.
- **Persistence** (`internal/store/`) — PostgreSQL access through `pgxpool`, embedded migrations, and sqlc-generated queries.
- **Domain and runtime packages** (`internal/tracking/`, `internal/rider/`, `internal/feeds/`, `internal/reporting/`, `internal/alerting/`, and others) — vehicle state, schedule-aware processing, feed generation, reports, alerts, and health accounting.

The package boundaries and permitted imports are enforced by `TestPackageLayout` (see §4.3).

### 2.2 Key Architectural Principles

- **Feed generation from memory, not the database.** The GTFS-RT feed is built entirely from the in-memory Tracker on every request. This keeps feed latency low and independent of database load.
- **Server-side freshness clock.** `VehicleState.UpdatedAt` records server time (`time.Now()`) when the report is stored in memory, not the vehicle-reported epoch timestamp. Feed filtering and active_vehicles calculations use this server-side freshness clock, and last_update reports the most recent in-memory update time.
- **Startup seeding for continuity.** On startup, the tracker is seeded from PostgreSQL using GetRecentLocations() with a recent cutoff so recently active vehicle state is preserved across server restarts. If seeding fails, startup continues and a warning is logged.
- **Staleness enforced at two points.** `ActiveVehicles()` filters stale vehicles at read time, and a background goroutine also evicts stale entries on a ticker interval, preventing unbounded memory growth.

---

## 3. System Overview

### 3.1 Technology Stack

| Attribute | Value |
|-----------|-------|
| Language | Go 1.27.5 |
| HTTP Server | Go stdlib `net/http` with `ServeMux` |
| Database | PostgreSQL 19, accessed via `github.com/jackc/pgx/v5` and `pgxpool` |
| Query Layer | sqlc-generated typed query package (`internal/store/db/`) |
| Migrations | `github.com/golang-migrate/migrate/v4` with embedded SQL migration files |
| Feed Format | GTFS-Realtime 2.0 protobuf, with optional JSON serialization for debugging |
| GTFS-Realtime Bindings | `github.com/OneBusAway/go-gtfs/proto` v1.1.1 (the same generated bindings, re-exported by the GTFS library the rider engine already uses; MobilityData's `gtfs-realtime-bindings` registers the same protobuf file names, so linking both panics the protobuf registry at init) |
| Containerization | Multi-stage Docker build (`golang:1.27.5-alpine` -> `alpine:3.25`) plus Docker Compose with `postgres:19-alpine` |

### 3.2 System Actors

| Actor | Interaction |
|-------|-------------|
| Driver Application | Authenticates through `/api/v1/auth/*`, uses the GTFS route/trip catalog, obtains its assigned vehicles, starts and ends trips, and submits live or historical location reports. |
| Rider Application | Optionally registers and reports trip and position data through `/api/v1/rider/*` when rider mode is enabled (§8). |
| GTFS-RT Consumer | Polls the VehiclePositions, TripUpdates, and ServiceAlerts feeds. When feed authentication is enabled, it supplies an API key. |
| Operator / Administrator | Uses the browser-based admin UI at `/admin` and its protected APIs to manage users, vehicles, assignments, trips, API keys, alerts, reports, notices, and audit records. |
| Infrastructure / Monitor | Uses `/health` and `/ready` for process liveness and database readiness, and may scrape `/metrics` when Prometheus metrics are explicitly enabled. |

### 3.3 Database Schema

The schema has grown beyond the original `vehicles` and `location_points` tables. The main operational relationships include users and their vehicle assignments, driver trips, location history, API credentials, refresh/revocation records, the cached GTFS schedule, and rider-mode records. Supporting tables also back alerts, audit history, feed-health history, notices, imports, service-day summaries, and learned segment times.

The following diagram shows the principal identity, driver, schedule-cache, and rider-mode relationships; it is not an exhaustive diagram of every supporting table. The schema is defined by the ordered SQL migrations in `migrations/`.

```mermaid
erDiagram
  users {
    BIGSERIAL id PK
    TEXT name
    TEXT email UK
    TEXT password_hash
    TEXT role
    TIMESTAMPTZ created_at
    TIMESTAMPTZ updated_at
  }
  vehicles {
    TEXT id PK
    TEXT label
    TEXT agency_tag
    BOOLEAN active
    TIMESTAMPTZ created_at
    TIMESTAMPTZ updated_at
  }
  user_vehicles {
    BIGINT user_id FK
    TEXT vehicle_id FK
  }
  trips {
    BIGSERIAL id PK
    BIGINT user_id FK
    TEXT vehicle_id FK
    TEXT route_id
    TEXT gtfs_trip_id
    TIMESTAMPTZ start_time
    TIMESTAMPTZ end_time
    TEXT status
  }
  location_points {
    BIGSERIAL id PK
    TEXT vehicle_id FK
    TEXT driver_id
    TEXT trip_id
    TEXT route_id
    TEXT start_date
    FLOAT8 latitude
    FLOAT8 longitude
    FLOAT8 bearing
    FLOAT8 speed
    FLOAT8 accuracy
    BIGINT timestamp
    TEXT occupancy_status
    TIMESTAMPTZ received_at
  }
  api_keys {
    BIGSERIAL id PK
    TEXT name
    TEXT key_hash UK
    BOOLEAN active
    TIMESTAMPTZ last_used_at
  }
  refresh_tokens {
    BIGSERIAL id PK
    TEXT token_hash UK
    BIGINT user_id FK
    TIMESTAMPTZ expires_at
    TIMESTAMPTZ used_at
  }
  revoked_tokens {
    TEXT jti PK
    BIGINT user_id FK
    TIMESTAMPTZ expires_at
  }
  gtfs_feed_cache {
    SMALLINT id PK
    TEXT source
    BYTEA body
    BYTEA sha256
    TIMESTAMPTZ fetched_at
  }
  riders {
    TEXT id PK
    TEXT installation_id UK
    TEXT tier
  }
  rides {
    TEXT id PK
    TEXT rider_id FK
    TEXT trip_id
    TEXT start_date
    TEXT status
  }
  ride_points {
    BIGSERIAL id PK
    TEXT ride_id FK
    FLOAT8 latitude
    FLOAT8 longitude
    BIGINT timestamp
    TEXT outcome
  }
  users ||--o{ user_vehicles : assigned
  vehicles ||--o{ user_vehicles : assigned
  users ||--o{ trips : operates
  vehicles ||--o{ trips : serves
  vehicles ||--o{ location_points : records
  users ||--o{ refresh_tokens : owns
  users ||--o{ revoked_tokens : revokes
  riders ||--o{ rides : reports
  rides ||--o{ ride_points : records
```

`vehicles` also carries `agency_tag` and `active` (migration `000005`).
`location_points` includes `driver_id` (migration `000003`), `route_id` and
`start_date` (migration `000016`), and `occupancy_status` (migration `000021`)
in addition to the original location fields. `api_keys` are stored as hashes;
raw API keys are not persisted. Refresh tokens are likewise stored as hashes,
and revoked access-token identifiers are recorded separately.

Rider mode (§8) adds `riders`, `rides`, and `ride_points` in
`migrations/000012_riders.up.sql`. The migration always runs, so the tables
exist whether or not `RIDER_MODE_ENABLED` is set; they simply stay empty when
it is not. A `rides` row belongs to one `riders` row and owns the `ride_points`
behind it, both with `ON DELETE CASCADE`.

```mermaid
erDiagram
  riders {
    TEXT id PK
    TEXT installation_id UK
    TEXT platform
    TEXT app_id
    TEXT app_version
    BOOLEAN attested
    INTEGER score
    TEXT tier
    INTEGER rides_total
    INTEGER rides_corroborated
    INTEGER rides_rejected
    TIMESTAMPTZ created_at
    TIMESTAMPTZ last_seen_at
  }
  rides {
    TEXT id PK
    TEXT rider_id FK
    TEXT trip_id
    TEXT start_date
    TEXT route_id
    TEXT vehicle_id
    TEXT boarding_stop_id
    TEXT destination_stop_id
    TEXT status
    TEXT state
    BOOLEAN corroborated
    TEXT end_reason
    INTEGER points_total
    INTEGER points_matched
    INTEGER points_corroborated
    INTEGER points_contradicted
    TIMESTAMPTZ started_at
    TIMESTAMPTZ ended_at
    TIMESTAMPTZ updated_at
  }
  ride_points {
    BIGSERIAL id PK
    TEXT ride_id FK
    FLOAT8 latitude
    FLOAT8 longitude
    FLOAT8 accuracy
    FLOAT8 speed
    FLOAT8 bearing
    BIGINT timestamp
    TEXT outcome
    TEXT corroboration
    FLOAT8 along_shape
    FLOAT8 distance_to_shape
    INTEGER schedule_deviation_seconds
    TIMESTAMPTZ received_at
  }
  riders ||--o{ rides : reports
  rides ||--o{ ride_points : records
```

`riders` holds no directly identifying data — no name, account or contact — but
it is pseudonymous rather than anonymous: the installation id generated on the
device is stable for as long as the app keeps its keychain item, and every
`rides` row is linked to it. So the rows are a per-device travel history, and
should be treated as personal data even though no field names a person.

Only `ride_points`, where the raw rider fixes live, expires: those rows are
deleted after `RIDER_POINT_RETENTION` (default seven days) by an hourly sweep.
`riders` and `rides` are kept indefinitely — `rides` keeps the trip, route and
boarding stop of every ride that device has reported. Both are readable through
the admin API, so an operator holding admin or viewer credentials can read any
device's ride history; deleting a rider's data means deleting those rows directly.

---

## 4. Component Architecture

### 4.1 Component Architecture Diagram

```mermaid
graph TD
  DA[Driver Application] -->|Auth, trips, locations| API[HTTP API]
  RA[Rider Application] -->|Optional rider API| API
  GC[GTFS-RT Consumer] -->|Positions, TripUpdates, ServiceAlerts| API
  OP[Operator] -->|Browser| UI[Admin Web UI]
  UI -->|Admin APIs| API
  MON[Infrastructure / Prometheus] -->|Health, readiness, metrics| API

  API -->|Persist and query| DB[(PostgreSQL)]
  API -->|Update and read| T[In-Memory Tracker]
  GTFS[GTFS Static Feed] -->|Load and refresh| IDX[GTFS Schedule Index]
  DB -.->|Cached GTFS fallback| IDX
  IDX --> API
  API -->|Driver and rider entities| GC
  DB -.->|Recent-location seed at startup| T
  T --> API
  RIDER[Rider Verification Runtime] <--> DB
  RIDER -->|Publishable estimates| API
  ALERTS[Alerts / Reporting / Feed Health] <--> DB
  ALERTS --> API
```

> **Note:** The diagram is a high-level view of the current server. Rider reporting is optional; feed API-key authentication and Prometheus metrics are configuration-controlled. The Tracker is seeded from recent database locations on startup; if seeding fails, startup continues and a warning is logged.

### 4.2 Core System Components

Each component below says which package it is in. §4.3 is the whole layout: what each package holds, what it may import, the rules that keep it so and where the tests are.

#### 4.2.1 `internal/app/` — Entry Point & Application Wiring

`cmd/server` delegates to `app.Main`. The `internal/app` package reads configuration, opens PostgreSQL and runs migrations, loads the GTFS static schedule (using the cached copy when the upstream feed is unavailable), initializes the tracker and optional rider runtime, and constructs the reporting, alerting, health, and retention components. It registers the HTTP routes and their authentication, authorization, API-key, rate-limit, and request-accounting wrappers on the standard-library `ServeMux`. It also owns background runtime lifecycles and graceful shutdown on `SIGINT` / `SIGTERM`.

#### 4.2.2 `internal/api/`, `internal/admin/`, and `internal/httpx/` — HTTP Surfaces

`internal/api/` contains the JSON APIs for location ingestion and history, trips, vehicles, the GTFS catalog, admin operations, rider mode, and Prometheus metrics. Driver authentication handlers and middleware live in `internal/auth/`. GTFS-Realtime feed handlers live in `internal/feeds/`. `internal/admin/` serves the browser-based admin application and its static assets, embedded into the server binary. `internal/httpx/` provides shared HTTP behavior such as JSON decoding and responses, paging, client-address handling, compression, and request logging. Route registration and middleware composition are centralized in `internal/app/`.

#### 4.2.3 `internal/store/` — PostgreSQL Persistence

The `store` package. `store.go` has the pool, the migrations and the location writes described here, and each other file has the queries of one area: `store_trips.go`, `user_store.go`, `store_vehicles.go`, `assignment_store.go`, `rider_store.go` and so on. It implements the small store interfaces the other packages declare, such as `reporting.ServiceReportStore`, and never imports `internal/app`.

Wraps a `pgxpool` connection pool. `Migrate()` runs embedded SQL migrations through `golang-migrate`'s `iofs` source and treats `migrate.ErrNoChange` as success. `SaveLocation()` inserts the vehicle's row when it has none, then the point on `location_points`, inside a single transaction with deferred rollback on failure. A vehicle that has a row is only read, never rewritten by a report. `GetRecentLocations()` queries the latest position per vehicle since a given cutoff timestamp using `DISTINCT ON (vehicle_id)` ordered by `received_at DESC`.

#### 4.2.4 `internal/tracking/tracker.go` — In-Memory Vehicle State

The `tracking` package holds the tracker and what places a report on its trip: `trip_locator.go` (`TripLocator`, the stop it is at or heading to), `schedule_deviation.go` (how far from its timetable it runs) and `service_date.go` (the service day a run belongs to). It imports only `model` and `rider`.

A `map[string]*VehicleState` guarded by `sync.RWMutex`. A background goroutine ticks at `maxAge` intervals to evict entries older than the staleness threshold, preventing unbounded memory growth. `Stop()` uses `sync.Once` so it is safe to call multiple times.

#### 4.2.5 `internal/store/db/` — sqlc-Generated Layer

The directory contains the SQL query definitions and sqlc configuration, alongside generated Go code for the database interface, models, batch support, and typed query methods. `sqlc.yml` configures PostgreSQL and the `pgx/v5` output package. Run `sqlc generate` from this directory after changing `query.sql` or `sqlc.yml`; do not edit generated files by hand.


### 4.3 Package Layout

The server is one binary, built from `cmd/server`. Its code is in packages under `internal/`, one for each concern, and `internal/app` is the wiring that builds the server from them.

```text
cmd/
  server/                 main.go only: calls app.Main
  simulator/ ridersim/ l10n/ backtest/
internal/
  app/                    the wiring
  admin/  api/  auth/  retention/
  store/                  with db/, the sqlc code
  alerting/  reporting/  arrivals/  feeds/  notices/  tracking/  feedhealth/  audit/
  rider/  httpx/  model/  config/
migrations/  web/         embedded in the binary
```

| Package | Holds | Imports from the module |
|---|---|---|
| `app` | Configuration, routes, background jobs, start-up and shutdown | Every package |
| `admin` | The admin website: its pages and sign-in session, charts, import, map file | `api`, `alerting`, `audit`, `auth`, `config`, `feedhealth`, `httpx`, `model`, `notices`, `reporting`, `rider`, `store`, `tracking`, `web` |
| `api` | The JSON API: the driver apps' endpoints, the admin API, the rider API, the driver catalog of the schedule, `/metrics` | `alerting`, `audit`, `auth`, `config`, `feedhealth`, `feeds`, `httpx`, `model`, `notices`, `reporting`, `rider`, `store`, `tracking` |
| `auth` | Sign-in, refresh and sign-out, session tokens and their middleware, API keys, rider tokens, rate limiters, failed sign-ins | `audit`, `httpx`, `model`, `store` |
| `retention` | The pruners of location points, the audit log and tokens | `audit`, `config`, `store` |
| `store` | PostgreSQL: every query and transaction | `alerting`, `arrivals`, `audit`, `feedhealth`, `model`, `notices`, `reporting`, `rider`, `store/db`, `migrations` |
| `alerting` | The alert rules and watcher, alert history and the webhook | `config`, `model`, `reporting`, `rider`, `tracking` |
| `reporting` | Service reports, gaps and headways, each driver's runs beside the other drivers', the reporter and its warmer | `model`, `rider`, `tracking` |
| `arrivals` | Stop-to-stop travel times learned from ended trips and their learner, the arrivals predicted from them, and the replay that scores those | `model`, `reporting`, `rider`, `tracking` |
| `feeds` | The GTFS-RT VehiclePositions, TripUpdates and ServiceAlerts feeds | `httpx`, `model`, `notices`, `rider`, `tracking` |
| `notices` | Rider notices: their validation, the in-memory board the ServiceAlerts feed is served from, and what each notice reaches in the schedule | `model`, `rider` |
| `tracking` | Live vehicle state, the trip locator, schedule deviation | `model`, `rider` |
| `feedhealth` | The feeds' request counters and hourly totals | `httpx` |
| `audit` | The audit log's vocabulary and the acting user | `httpx`, `model` |
| `rider` | The GTFS index and the rider-mode verification engine | Nothing |
| `httpx` | HTTP plumbing: JSON replies, paging, the caller's address, gzip, the request log | `config`, `model` |
| `model` | The records the packages share: location report, users and roles, trips, API keys | Nothing |
| `config` | Reading settings from the environment | Nothing |

The packages keep to five rules, set out in #835:

1. `cmd/server` is one file that calls `app.Main`, and nothing else imports `internal/app`: `app` is the only package that knows every other.
2. A domain package owns its types and never imports `store`. It declares the small interface it needs, such as `reporting.ServiceReportStore`, and `store` implements it. Only `app`, `api`, `admin`, `auth` and `retention`, and their test helpers, import `store`, and `cmd/backtest`, a command that opens it to read.
3. Only `store` uses the generated code in `internal/store/db`.
4. `model` and `config` import nothing from the module.
5. `admin` may import `api`, never the reverse.

`TestPackageLayout` (`internal/app/layout_test.go`) reads every package's imports with `go/build` and fails on each import that breaks a rule, naming the package, the import and the rule. It checks tests' imports too. It also checks that nothing imports a command, and that a test helper (below) is imported only by tests and other test helpers, so the server binary links none. A failure is fixed by moving the code to the package the rule allows, or by declaring an interface where the importing package needs one.

Tests live with the code they test, as settled in #856. A package's tests are in its directory, as `package x`, or as the external `package x_test` where they use a helper package that imports `x`; then an `export_test.go` hands them the few internals they read. Fixtures that the tests of more than one package share are in a `<package>test` package beside it, as `net/http/httptest` is: `ridertest`, `trackingtest`, `feedstest`, `feedhealthtest`, `reportingtest`, `reportertest`, `alertingtest`, `storetest`, `authtest`, `apitest` and `admintest`. A test that goes through the server's routes or wiring stays in `internal/app`. Nothing is exported for tests alone, apart from a few methods whose comments say tests call them, such as `SetClock`.

Database tests reach PostgreSQL through `storetest.New`, which skips the test when `DATABASE_URL` is unset, and fails it on CI. The tests of several packages share one test database, and `go test ./...` runs packages at the same time, so a test binary's first database test takes a Postgres advisory lock that it holds until it exits, and the other binaries' database tests wait for it.

---

## 5. Data Flow

### 5.1 Location Ingestion

When a driver application reports a vehicle position, the following sequence occurs:

1. Driver app sends `POST /api/v1/locations` with JSON body.
2. Handler validates `Content-Type` with `httpx.RequireJSON`, which parses the media type and requires `application/json` (so `application/json; charset=utf-8` is accepted).
3. `httpx.DecodeJSONBody` caps the body at 1 MiB with `http.MaxBytesReader`, answering 413 for a body past it, trailing bytes included.
4. It decodes with `DisallowUnknownFields()`, rejects malformed JSON, and performs a second decode to ensure there is exactly one JSON object and no trailing data other than whitespace. Every JSON endpoint reads its body through these two helpers. History upload calls the decoder as `httpx.DecodeJSONBodyWithTooLargeStatus`, to answer 400 instead of 413 for a body past its cap.
5. `LocationReport.validate()` checks: non-empty `vehicle_id`, coordinates not both zero, latitude in `[-90, 90]`, longitude in `[-180, 180]`, positive timestamp.
6. `store.SaveLocation()` opens a PostgreSQL transaction: `CreateVehicleIfMissing` (`INSERT ... WHERE NOT EXISTS ... ON CONFLICT DO NOTHING`) then `InsertLocationPoint`.
7. On successful commit, `tracker.Update()` writes the new state to the in-memory map and records a fresh server-side `UpdatedAt` timestamp.
8. The handler responds with `201 Created` and the JSON body `{"status":"ok"}`. If the database write fails, the in-memory tracker is not updated and the handler returns `500 Internal Server Error`.

### 5.2 GTFS Feed Generation

1. Consumer sends `GET /gtfs-rt/vehicle-positions` (optionally `?format=json`).
2. Handler calls `tracker.ActiveVehicles()`, which reads the in-memory map and returns only vehicles whose `UpdatedAt` is newer than `time.Now().Add(-maxAge)`.
3. `buildFeed()` in the `feeds` package constructs a `gtfs.FeedMessage` with a `FULL_DATASET` header and one `VehiclePosition` entity per active vehicle. `TripDescriptor` carries `trip_id`, `route_id` and `start_date` as sent, and is omitted when both `trip_id` and `route_id` are empty.
4. Response is serialized with `proto.Marshal` (protobuf, default) or `protojson.Marshal` (`?format=json`) and written with the appropriate `Content-Type`.

### 5.3 Sequence Diagrams

#### 5.3.1 Location Ingestion

```mermaid
sequenceDiagram
  participant DA as Driver App
  participant H  as HTTP Handler
  participant S  as Store (PostgreSQL)
  participant T  as Tracker (in-memory)

  DA->>H: POST /api/v1/locations (JSON)
  H->>H: Validate Content-Type
  H->>H: Decode JSON (DisallowUnknownFields)
  H->>H: Ensure single JSON object (no trailing data)
  H->>H: LocationReport.validate()

  alt request is invalid
    H-->>DA: 4xx JSON error response
  else request is valid
    H->>S: SaveLocation(ctx, &loc)
    S->>S: BEGIN TRANSACTION
    S->>S: CreateVehicleIfMissing(vehicle_id)
    S->>S: InsertLocationPoint(...)
    S->>S: COMMIT

    alt DB write fails
      H-->>DA: 500 Internal Server Error
    else DB write succeeds
      H->>T: tracker.Update(&loc)
      H-->>DA: 201 Created {"status":"ok"}
    end
  end
```

#### 5.3.2 GTFS-RT Feed Request

```mermaid
sequenceDiagram
  participant C  as Consumer
  participant H  as Handler
  participant T  as Tracker (in-memory)

  C->>H: GET /gtfs-rt/vehicle-positions[?format=json]
  H->>T: tracker.ActiveVehicles()
  T-->>H: []*VehicleState (non-stale only)
  H->>H: buildFeed(vehicles)
  alt format=json
    H->>H: protojson.Marshal(feed)
    H-->>C: 200 OK JSON feed
  else default
    H->>H: proto.Marshal(feed)
    H-->>C: 200 OK protobuf feed
  end
```

---

## 6. Interfaces & Modules

### 6.1 API Endpoints

| Method | Path | Response | Purpose |
|--------|------|----------|---------|
| `POST` | `/api/v1/auth/login`, `/api/v1/auth/refresh` | `200` JSON / `4xx` JSON | Authenticate a user and rotate or refresh access credentials. |
| `POST` | `/api/v1/auth/logout` | `204` / `4xx` / `5xx` JSON | Sign out: revoke the presented access token and delete all of the user's refresh tokens. |
| `POST` | `/api/v1/auth/password` | `204` / `4xx` / `5xx` JSON | Change the caller's own password, given the current one, and end every other sign-in. |
| `POST` | `/api/v1/locations` | `201` / `4xx` / `5xx` JSON | Ingest an authenticated driver's live vehicle location report. |
| `POST` | `/api/v1/locations/history` | `201` JSON / `4xx` JSON | Upload a driver's historical location batch. |
| `GET` | `/api/v1/gtfs/routes`, `/api/v1/gtfs/routes/{route_id}/trips`, `/api/v1/gtfs/trips/{trip_id}` | `200` JSON | Serve the configured GTFS schedule catalog to authenticated drivers. |
| `GET` | `/gtfs-rt/vehicle-positions` | `200` protobuf or JSON | Return the merged driver and (when enabled) rider VehiclePositions feed. |
| `GET` | `/gtfs-rt/trip-updates` | `200` protobuf or JSON | Return GTFS-RT trip updates for driver vehicles whose measured delay is known. |
| `GET` | `/gtfs-rt/service-alerts` | `200` protobuf or JSON | Return the configured service-alert feed. |
| `GET` | `/api/v1/admin/status` | `200` JSON | Return server uptime, active vehicle count, total tracked vehicle count, and last update time. |
| `GET` | `/api/v1/admin/health` | `200` JSON | Return feed-health counters and recent reporting totals for the admin UI. |
| varies | `/api/v1/rider/*` | JSON | Optional rider registration, ride lifecycle, position batches, and trip status (§8). |
| `GET` | `/health` | `200` JSON | Liveness probe; returns 200 while the process is running. |
| `GET` | `/ready` | `200` / `503` JSON | Database-readiness probe; returns 503 when readiness checks fail. |
| `GET` | `/metrics` | Prometheus text / `401` JSON | Available only when `METRICS_ENABLED=true`; requires a valid `METRICS_TOKEN`. |
| `GET` | `/admin/*` | HTML / static assets | Browser-based admin application (when the admin UI is enabled). |

Authentication is per endpoint, not global:

| Surface | Requirement |
|---------|-------------|
| `/health`, `/ready` | None. |
| `GET /gtfs-rt/vehicle-positions`, `GET /gtfs-rt/trip-updates`, `GET /gtfs-rt/service-alerts` | None, unless `FEED_AUTH_ENABLED` puts all three feeds behind an `X-API-Key`. |
| `POST /api/v1/auth/login` | None, but rate limited per client address and per email. |
| `POST /api/v1/auth/refresh` | No JWT; the refresh token in the body is the credential. Rate limited per client address, on a budget separate from login's. |
| `POST /api/v1/auth/logout` | A JWT of any staff role, viewers included (`authMiddleware`). |
| `POST /api/v1/auth/password` | A driver's or an admin's JWT, never a viewer's (`driverMiddleware`). Also needs the current password and the caller's refresh token; wrong guesses use up the login rate limit. |
| `GET /metrics` | The `METRICS_TOKEN` bearer token. Registered only when `METRICS_ENABLED` is `true`. |
| `POST /api/v1/locations`, `/api/v1/trips/*`, `GET /api/v1/vehicles`, `GET /api/v1/map` | A driver's or an admin's JWT, never a viewer's (`driverMiddleware`, `auth.RequireDriverAPI`). |
| `/api/v1/admin/*` — including `/api/v1/admin/rider/status` | A JWT whose user is an admin, or a viewer for `GET` and `HEAD` (`authMiddleware` + `adminMiddleware`, whose rule `model.AdminGateAllows` the admin UI's `requireAdminPage` shares). |
| `/api/v1/rider/*` | A rider JWT, issued by `POST /api/v1/rider/register`; see §8. |

### 6.2 Location Report Payload

`POST /api/v1/locations` requires a `Content-Type` whose parsed media type is `application/json`. Unknown fields and trailing data are rejected, and the request body is capped at 1 MiB.

```json
{
  "vehicle_id":  "bus-42",
  "trip_id":     "t_5_0830",
  "route_id":    "5",
  "start_date":  "20260715",
  "latitude":    -1.2921,
  "longitude":   36.8219,
  "bearing":     90.0,
  "speed":       12.5,
  "accuracy":    5.0,
  "timestamp":   1784094120
}
```

| Field | Required | Description |
|-------|----------|-------------|
| `vehicle_id` | ✅ | Non-empty string identifier for the vehicle. |
| `trip_id` | ❌ | GTFS `trip_id`. Empty when the driver only knows the route; never a route id. Max 100 characters. |
| `route_id` | ❌ | GTFS `route_id`. Max 100 characters. |
| `start_date` | ❌ | Service date `YYYYMMDD`; accepted only with `trip_id` or `route_id`. |
| `latitude` | ✅ | Decimal degrees, range `-90` to `90`. Cannot be `0` when `longitude` is also `0`. |
| `longitude` | ✅ | Decimal degrees, range `-180` to `180`. |
| `bearing` | ❌ | Direction of travel in degrees. |
| `speed` | ❌ | Speed in metres per second. |
| `accuracy` | ❌ | GPS accuracy in metres. Stored in PostgreSQL, but not emitted in the GTFS-RT feed. A fix with an accuracy over 100 m (`model.MaxAccuracy`) is ignored. |
| `timestamp` | ✅ | Positive Unix epoch timestamp in seconds. |
| `occupancy_status` | ❌ | How full the vehicle is, as the driver sees it: one of the GTFS-RT `OccupancyStatus` names `EMPTY`, `MANY_SEATS_AVAILABLE`, `FEW_SEATS_AVAILABLE`, `STANDING_ROOM_ONLY`, `CRUSHED_STANDING_ROOM_ONLY`, `FULL` or `NOT_ACCEPTING_PASSENGERS`. Left out when the driver has not said. |

**Validation rules:**

- `vehicle_id` must be a non-empty string. Error: `vehicle_id is required`.
- `vehicle_id` is capped at 50 characters. Error: `vehicle_id must be at most 50 characters`.
- `vehicle_id` may contain only ASCII letters, digits, `.`, `_` and `-`. Error: `vehicle_id must contain only alphanumeric characters, dots, hyphens, and underscores`.
- `latitude` and `longitude` cannot both be zero. Error: `latitude and longitude cannot both be zero (likely GPS error)`.
- `latitude` must be in the range `-90` to `90`. Error: `latitude must be between -90 and 90`.
- `longitude` must be in the range `-180` to `180`. Error: `longitude must be between -180 and 180`.
- `timestamp` must be positive. Error: `timestamp must be positive`.
- `timestamp` must be within 5 minutes of server time, ahead or behind. Error: `timestamp must be within 5 minutes of server time`.
- `bearing`, when sent, must be from `0` to `360` inclusive. Error: `bearing must be between 0 and 360 (inclusive)`.
- `speed`, when sent, must not be negative. Error: `speed must be non-negative`.
- `trip_id` is capped at 100 characters. Error: `trip_id must be at most 100 characters`.
- `route_id` is capped at 100 characters. Error: `route_id must be at most 100 characters`.
- `start_date` must match `YYYYMMDD`. Error: `start_date must be YYYYMMDD`.
- `start_date` must be a real calendar date. Error: `start_date must be a valid YYYYMMDD date`.
- `start_date` requires `trip_id` or `route_id` to be non-empty. Error: `start_date requires trip_id or route_id`.
- `occupancy_status`, when sent, must be one of the seven names above, spelled exactly so. Error: `occupancy_status must be one of EMPTY, MANY_SEATS_AVAILABLE, FEW_SEATS_AVAILABLE, STANDING_ROOM_ONLY, CRUSHED_STANDING_ROOM_ONLY, FULL, NOT_ACCEPTING_PASSENGERS`.

**Decoding behavior:**

- Invalid or malformed JSON returns `400` with `{"error":"invalid JSON: ..."}`.
- A body over 1 MiB returns `413` with `{"error":"request body too large"}`.
- Unknown JSON properties are rejected because the decoder uses `DisallowUnknownFields()`.
- A second JSON object or other non-whitespace trailing data is rejected with `invalid JSON: request body must contain a single JSON object and no trailing data`.
- A valid, authorized report whose `accuracy` is over `model.MaxAccuracy` (100 m, the rider engine's limit) returns `200` with `{"status":"ignored"}` and is neither stored nor handed to the tracker: the trip locator allows a fix its own accuracy, so a cell tower's position would be placed on the shape. `POST /api/v1/locations/history` skips such a fix and counts it in `ignored`.
- `bearing`, `speed`, `accuracy` and `occupancy_status` are pointer fields, so one left out (or sent as `null`) stays absent: it is stored as `NULL` and the feed leaves it out, while `bearing: 0`, due north, is kept and published as `0`.

### 6.3 GTFS-Realtime Feed Generation

The feed is generated on every request entirely from memory: the Tracker's driver vehicles and, with rider mode on, the rider aggregator's trip estimates (§8.5). The database is **not** read during feed generation. This keeps feed latency low and independent of database load.

`buildFeed()` uses `github.com/OneBusAway/go-gtfs/proto` types together with `google.golang.org/protobuf/proto` and `protojson` to construct a `FeedMessage` with:

(Those are the same generated GTFS-RT bindings as MobilityData's `gtfs-realtime-bindings`; only one of the two may be linked into the binary, because both register the same protobuf file names and the second registration panics at init. The rider engine already depends on `go-gtfs` for static GTFS, so that copy is the one the server uses.)

- **Header:** GTFS-Realtime version `2.0`, incrementality `FULL_DATASET`, and a timestamp that is the newest of the current time and every entity's timestamp, so no entity is newer than the feed (E012).
- One `FeedEntity` per active driver vehicle (`id = vehicle_id`), then one per rider-reported trip (§8.5).

A driver vehicle's `VehiclePosition` carries:

- `trip`, a `TripDescriptor`, only when the report sent `trip_id` or `route_id`. `trip_id`, `route_id` and `start_date` are the report's, each set only when non-empty, except that a run with a `start_time` (below) whose report gave no `start_date` gets the service date its `start_time` counts from: of that day and the day before, one the trip runs on whose `frequencies.txt` window holds the time the trip started (so a run at 00:30 in a window to 26:00 is the day before's), or else the one the schedule runs the trip on nearest that time. A run whose date found this way is one the trip does not run on gets neither field. `schedule_relationship` is set when `trip_id` is: `UNSCHEDULED` when the vehicle's run is one the loaded schedule runs by headway, and `SCHEDULED` otherwise. A run of a trip in `frequencies.txt` belongs to the row whose window, from its `start_time` up to its `end_time`, holds the time the driver started the trip (`trips.start_time`, read with each report), or else to the nearest row. In a row with `exact_times` 0 or blank it is a headway run, and its `start_time` is that time; in an `exact_times=1` row it is `SCHEDULED`, and its `start_time` is the row's departure nearest that time. A trip run by timetable has no `start_time`. A vehicle seeded at startup has no `start_time` until it next reports, and is `UNSCHEDULED` meanwhile when any of its trip's rows runs by headway. The trip id is checked against the GTFS schedule when the trip starts, a report's `trip_id` must be its active trip's, and the run is worked out when each report is accepted. A route-only report names no trip instance, so it carries no `schedule_relationship`.
- `vehicle`, a `VehicleDescriptor`: `id` is the `vehicle_id`, and `label` is the vehicle's label from the `vehicles` table, left out when that is empty or only whitespace. The label is read with each accepted report, so an admin's rename reaches the feed with the vehicle's next report.
- `position`: `latitude` and `longitude`, and `bearing` and `speed` when the report sent them. `accuracy` is never published.
- `stop_id`, `current_stop_sequence` and `current_status`: the stop of its trip the vehicle is at or heading to. `tracking.TripLocator` (`internal/tracking/trip_locator.go`) works it out once, when the report is accepted, by projecting the fix onto the trip's shape, so a feed request does no projection. `current_status` is `STOPPED_AT` when the vehicle is within 30 m of the stop along the shape, before or after it, and `IN_TRANSIT_TO` otherwise. All three are left out when the report has no `trip_id`, the trip is not in the loaded schedule, the trip's shape was drawn through its stops, the fix is further from the shape than `RIDER_MAX_SHAPE_DISTANCE` plus its accuracy, or the vehicle is more than 30 m past its last stop. A vehicle seeded at startup has none until it next reports.
- `timestamp`: the report's `timestamp`, capped at 60 seconds after the feed's own time (E050), because a report may be up to 5 minutes ahead of server time.
- `occupancy_status`: the latest report's `occupancy_status`, left out when that report sent none.

A rider-reported entity differs: its `id` and `vehicle.id` are both `rider:<trip_id>:<start_date>`, with `:<start_time>` added for a run of a trip in `frequencies.txt`, and `vehicle.label` is always `Rider-reported`; `trip` is always there, with `trip_id`, `start_date`, `schedule_relationship` and `start_time` by the same rules and the trip's `route_id` from the schedule, the run's start being when the schedule has it leave its first stop (its departure there) to be where its riders put it, or the estimate's own time when they put it at the first stop. Every run of a trip in `frequencies.txt` on a service day shares its `trip_id` and `start_date`, so the riders of such a trip are split into runs along the shape, a new run wherever the next rider is more than 200 m on, twice the trim's 100 m, with each rider carried on at their point's speed to the newest rider's point so an older point does not read as distance, and each run is its own entity; a trip run by timetable has one run a day and its riders stay one group. A run's start is kept while each estimate of it is where the last one's vehicle could be, no more than 150 m back along the shape and no further ahead than 150 m plus `RIDER_MAX_SPEED` for the time between them; of the kept runs an estimate could be, it takes the one whose start is nearest its own, an estimate that takes none is a new run with its own start, and a run no estimate has placed for 15 minutes, or whose trip's last ride is removed, is let go. Two runs that come out at the same `start_time` are published once, the one with more riders; `bearing` is always set, from the shape, and `speed` when the riders' phones reported one; the stop fields name the next stop along the shape, with `current_status` always `IN_TRANSIT_TO`, never `STOPPED_AT`; and it has no `occupancy_status`.

Consumers can request JSON encoding by appending `?format=json` to the URL. The default response is binary protobuf (`application/x-protobuf`). Any other `format` value falls back to protobuf because only the exact string `json` is checked.

`GET /gtfs-rt/trip-updates` (`internal/feeds/trip_updates.go`) is a second feed from the same Tracker, with the same staleness, header, timestamp cap, `?format=json` and feed auth (`writeFeed`, `feedClock`). The Java OneBusAway server builds its vehicles only from trip updates, so it needs this feed beside the positions feed. `buildTripUpdates()` publishes one `TripUpdate` per scheduled trip instance (`trip_id`, service date, and `start_time`) whose `ScheduleDeviation` is known: when more than one driver vehicle reports for the same instance, it keeps the last published vehicle while it still has an eligible report, and otherwise selects by newest server receipt time (`UpdatedAt`), breaking ties by device `Timestamp` and `vehicle_id`. Because a OneBusAway server builds its vehicles from trip updates, a second vehicle on the same run instance will not appear there. `tracking.TripLocator` measures the deviation as each report is accepted (`scheduleDeviation`, `internal/tracking/schedule_deviation.go`), as the vehicle's place along its trip's shape against the timetable's time for that point, interpolated between the stops either side. The entity `id` is the `vehicle_id`, and it carries `trip` and `vehicle` exactly as the vehicle's `VehiclePosition` has them (`driverTrip`, `vehicleDescriptor`), the capped `timestamp`, `delay` in whole seconds (positive late), and its `stop_time_update`s. When the vehicle has predicted arrivals (`ARRIVAL_PREDICTIONS_ENABLED`, off by default), there is one for each stop from the one it is at or heading to through the last one the timetable has a time for, each with its own `arrival.delay` and `arrival.time` (`predictedUpdates`). Otherwise there is a single one for the stop the positions feed names, with `stop_sequence`, `stop_id`, the same delay as `arrival.delay` and `arrival.time`, the stop's scheduled arrival (`VehicleState.ScheduledArrival`) plus the delay. The time is there because a stop between timepoints often has blank times in `stop_times.txt`, which leave a delay alone nothing to be added to (validator E046); the GTFS parser fills such a stop's time in between the timed stops either side. A vehicle is left out, not published as on time, when the delay is not known or the vehicle has no `trip_id`, is on a trip `frequencies.txt` runs by headway alone (`FrequencyBased`; an `exact_times=1` departure is measured and published), or has no stop; rider-reported trips are never in this feed. `scheduleDeviation` leaves the delay unknown beyond `maxScheduleDeviation`, 90 minutes either way, the lateness the rest of the server allows a run: a vehicle that far off is on another run than the one it names, usually from a phone that sent another day's `start_date`. The admin live map reads the same deviation, so the two agree.

### 6.4 Staleness & In-Memory Lifecycle

The Tracker is initialised with a configurable `maxAge` (`STALENESS_THRESHOLD`, default `5m`). A background goroutine ticks at that same interval and evicts any `VehicleState` whose `UpdatedAt` is older than the threshold. `ActiveVehicles()` also filters on the same threshold at read time, so stale vehicles are excluded from the feed immediately — even before the next cleanup tick runs.

On startup, the tracker is seeded from PostgreSQL using `GetRecentLocations()` with a cutoff of `time.Now().Add(-maxAge)`. The SQL query filters by `received_at > cutoff` and returns the most recent row per vehicle using `DISTINCT ON`, so seeding is based on when the server stored the point, not the device-reported epoch timestamp. Each seeded row is then inserted into the tracker via `tracker.Update()`, which gives it a fresh in-memory `UpdatedAt` at startup time.

The admin status endpoint uses the same tracker state and returns:

- `active_vehicles`: number of non-stale vehicles at read time.
- `total_vehicles_tracked`: current map size, which may temporarily include stale entries until cleanup runs.
- `last_update`: latest in-memory `UpdatedAt`, omitted when no vehicles have ever been tracked.
- `uptime_seconds`: whole seconds since `startTime` was recorded during startup.

### 6.5 Implementation Notes

A few implementation details matter:

- Vehicle labels and metadata are managed through the admin API; a vehicle label is included in the feed when it is non-empty.
- Recent-location seeding is based on database `received_at`, not the client-supplied `timestamp`.
- Optional report fields such as `bearing`, `speed`, `accuracy`, and `occupancy_status` preserve whether the driver supplied a value; omitted fields remain absent rather than being forced to zero.

### 6.6 Deployment & Configuration

The repository includes a two-stage `Dockerfile` configured to build with `CGO_ENABLED=0` in a `golang:1.27.5-alpine` stage and copy the resulting binary into a final `alpine:3.25` image with `ca-certificates` installed. The final image exposes port `8080` and uses `ENTRYPOINT ["vehicle-positions"]`.

Docker Compose provides a local development environment:

- **`db` service:** `postgres:19-alpine`, healthcheck via `pg_isready -U postgres`, data persisted in a named volume.
- **`server` service:** builds from the repository root, maps `8080:8080`, sets `PORT`, `DATABASE_URL`, and `STALENESS_THRESHOLD`, and waits for the database healthcheck before starting.

**Core environment variables:**

| Variable | Default | Description |
|----------|---------|-------------|
| `PORT` | `8080` | HTTP listen port. |
| `DATABASE_URL` | `postgres://postgres:postgres@localhost:5432/vehicle_positions?sslmode=disable` | PostgreSQL connection string. |
| `JWT_SECRET` | required (at least 32 bytes) | Secret used to sign and verify JWTs. |
| `STALENESS_THRESHOLD` | `5m` | Max age for a driver vehicle to be considered active. |
| `READ_TIMEOUT` | `15s` | HTTP server read timeout. |
| `WRITE_TIMEOUT` | `15s` | HTTP server write timeout. |
| `IDLE_TIMEOUT` | `60s` | HTTP server idle connection timeout. |
| `GTFS_STATIC_URL` | required | URL of the GTFS static feed used by the driver catalog and schedule-aware processing. |
| `FEED_AUTH_ENABLED` | `false` | Require API keys for GTFS-Realtime feed endpoints. |
| `METRICS_ENABLED` | `false` | Register `/metrics` when true; requests also require a valid `METRICS_TOKEN`. |
| `METRICS_TOKEN` | unset | Bearer token required by `/metrics` when metrics are enabled. |
| `RIDER_MODE_ENABLED` | `false` | Enable rider registration, verification, and rider-derived feed entities. |

This is a summary of the principal server settings, not an exhaustive configuration reference. Rider-mode thresholds, trusted-feed polling, retention, proxy handling, admin bootstrap, and other settings are documented in `docs/configuration.md`. Duration environment variables are parsed with `time.ParseDuration`; invalid values are logged and the relevant built-in defaults are used.

`Makefile` provides convenience targets for local development and maintenance:

- `make generate` → run `sqlc generate` in `internal/store/db/`
- `make fmt` → run `go fmt ./...`
- `make vet` → run `go vet ./...`
- `make test` → run `go test ./...` (skips PostgreSQL integration tests when `DATABASE_URL` is unset)

### 6.7 Testing Strategy

Tests are organized alongside the packages they exercise. The suite includes package-level unit tests for validation, authentication, tracking, feed generation, rider verification, reporting, alerting, and related domain behavior. `internal/app` tests exercise route registration, middleware composition, and end-to-end request flows; `internal/admin` includes browser-oriented tests for the admin UI.

PostgreSQL integration tests use the shared helpers in `internal/store/storetest`. They require `DATABASE_URL`; locally they skip when it is unset, while CI configures a PostgreSQL service for the database-backed test suite. Run the repository's primary test suite with `go test ./...`.
---

## 7. Extending the System

| Area | Possible Enhancement |
|------|---------------------|
| Input Model | Consider further refinements to optional location metadata and validation as client requirements evolve. |
| Feed Consumers | Serve incremental GTFS-RT feeds (`DIFFERENTIAL` incrementality) if consumer needs and GTFS-RT semantics justify the added state management. |
| Observability | Add distributed tracing and deeper request/handler and database-operation latency instrumentation. The existing opt-in, bearer-token-protected `/metrics` endpoint already exposes operational counters and gauges; see `docs/deployment.md`. |
| Operations | Expand dashboards and alerting around the metrics already exposed, and document deployment-specific scrape and retention practices. |

---

## 8. Rider Mode

Rider mode is an optional second source of vehicle positions: riders' phones,
reporting from aboard a scheduled trip, for trips no driver app covers. It is
off unless `RIDER_MODE_ENABLED=true`, and when off nothing below is
constructed, no rider route is registered, and the feed carries exactly the
driver entities it always did — `feeds.HandleGetFeed` takes the same path it
took before rider mode existed. The tests assert that on the decoded feed rather
than on its bytes: protobuf does not promise a stable encoding across library
versions, and this tree has since moved to a different binding. The design
spec is
`docs/superpowers/specs/2026-09-02-rider-mode-design.md`.

### 8.1 Components

The verification engine lives in its own package, `internal/rider/`, which imports no
HTTP handler and no database driver: it is a pure function of a GTFS schedule
and a stream of points. The rider API in `internal/api` and the store in
`internal/store` own everything that touches the network or the database.

| Piece | Where | Responsibility |
|---|---|---|
| `rider.Index` | `internal/rider/index.go` | Immutable snapshot of a GTFS static feed: trips, stop times, shapes, timezone, service-day calendar. |
| `rider.ShapeGeom` | `internal/rider/shape.go` | Projects a fix onto a route shape (local-minimum aware, so loops behave), and interpolates position and bearing back off it. |
| `rider.Verify` | `internal/rider/verify.go` | Pure verdict for one point: `Ignored`, `OffRoute`, `Implausible`, `OffSchedule` or `Matched`, plus its corroboration against a trusted feed. |
| `rider.Session` | `internal/rider/session.go` | One ride's state machine (`Pending → Verified`, or `Rejected`) and its running counts. |
| `rider.Aggregator` | `internal/rider/aggregator.go` | The registry of live rides. Owns every session, serialises access to them, and turns the live ones into one estimate per trip. |
| `rider.Refresher` / `rider.TrustedFeed` | `internal/rider/loader.go`, `internal/rider/trusted.go` | Reload the schedule on a timer; poll the agency's own GTFS-RT VehiclePositions feeds conditionally. |
| `api.RiderService` | `internal/api/rider_handlers.go` | The HTTP surface: registration, ride lifecycle, position batches, trip status. |
| `riderRuntime` | `internal/app/rider_wiring.go` | Configuration, startup and the background tickers. |
| `Store` rider methods | `internal/store/rider_store.go` | `riders`, `rides` and `ride_points` persistence, including the reputation update. |

`main.go` grows by one block for all of it: read `riderConfigFromEnv()`, and if
enabled build a `riderRuntime`, defer its `Stop`, and hand its
`*api.RiderService` to `newHandler`. A nil service is rider mode being off, and
both places that consume it — the feed's `feeds.EstimateSource` and the admin
status provider — get `api.RiderOff` instead, through `riderOrOff`, so neither
holds an interface wrapping a nil pointer.

### 8.2 Startup and background work

Startup, in order: load and index the GTFS feed (a failure here aborts the
process — nothing can be verified without a schedule); end every ride the
database still calls `active` with reason `server_restart`, because sessions
live in memory only and none survived the restart; construct the trusted-feed
poller and the aggregator; register the routes. Four goroutines then run until
shutdown, all cancelled and waited for by `riderRuntime.Stop()`:

- the schedule refresher, every `GTFS_STATIC_REFRESH` (a failed reload keeps the previous index);
- the trusted-feed poller, every `TRUSTED_FEED_POLL` (only when URLs are configured);
- the reaper, every 30 s, which ends rides idle for 15 minutes or running longer than 3 hours and files what they amounted to;
- the retention sweep, hourly, deleting `ride_points` older than `RIDER_POINT_RETENTION`.

### 8.3 Data flow

```text
device ──register──▶ riders row + rider JWT
       ──start ride─▶ rides row + rider.Session in the Aggregator
       ──positions──▶ Aggregator.ApplyBatch ──▶ rider.Verify per point
                                            └─▶ Session state + counts
                                            └─▶ ride_points rows + rides progress
       ──end────────▶ FinishRide: outcome, score delta, tier ──▶ Aggregator.SetTier

GET /gtfs-rt/vehicle-positions ──▶ Tracker.ActiveVehicles()  (driver entities)
                               └─▶ Aggregator.Estimates()    (rider entities)
```

A rider's raw fixes never reach the feed. The published position is the
along-shape median of the trip's contributing riders' latest matched points,
snapped back onto the route with `ShapeGeom.PointAt`, so the entity says where
the vehicle is on its route rather than where any phone was.

`GET /api/v1/admin/rider/status` reports both ends of that pipeline:
`rides.active` counts live sessions, one per ride, while `rides.publishable`
counts the estimates the feed would carry right now — one per *run* of a trip,
so three riders on one bus are one publishable run, not three.

### 8.4 Trust states

Two independent judgements decide whether rider data is published.

Per ride, the session state: a ride is `Pending` until three consecutive points
match the shape and schedule, then `Verified`; five consecutive bad points, or
three consecutive points contradicted by the agency's own feed, make it
`Rejected` and end it. Per rider, the reputation tier: each finished ride
yields a score delta (+1 for a corroborated ride of five minutes or more, −1
for a rejection, −3 for a contradicted one), the score is clamped to [−10, 10],
and the tier follows — `Blocked` at ≤ −3, `Trusted` at ≥ 3, `New` in between. A
blocked rider still receives normal responses, so an abuser learns nothing from
them, but their points are never persisted or published.

A ride contributes to the feed only while it is `Verified`, not ended, fresh
(its latest *matched* point is younger than `RIDER_POINT_MAX_AGE`, so a run of
off-route points too short to reject the ride can't keep a minutes-old match
looking live) and its rider is not
blocked — and then only if that rider is `Trusted`, or the ride has been
corroborated by the trusted feed, or a second rider on the same trip
independently agrees within 100 m.

### 8.5 Feed merge

`feeds.HandleGetFeed` asks the tracker for driver entities and the aggregator
for rider entities, and `buildFeed` emits both into one `FeedMessage`. Rider
entities take the id `rider:<trip_id>:<start_date>`, with `:<start_time>` added
for a run of a trip in `frequencies.txt` — repeated as `vehicle.id`, so the same
trip on two service dates, or twice on one, is two vehicles (E052) — and the vehicle
label `Rider-reported`; driver vehicle ids cannot contain a colon, so entity and
vehicle ids stay unique across both halves by construction. The position
published for a ride comes from its latest *matched* point, snapped to the
shape: an off-route or implausible fix keeps the ride fresh but never moves the
published estimate. The header timestamp is still the newest of now and
every entity's timestamp.

The trusted feed always wins: any trip the agency's own GTFS-RT feed currently
reports is skipped by `Aggregator.Estimates`, so rider data only ever appears
where there was nothing. The `source` query parameter (`driver`, `rider`, or
the default `all`) lets a consumer take one half, which is also how the merge
is exercised end to end in the smoke test.

### 8.6 GTFS catalog for drivers

The schedule index (`rider.Index`) is loaded by `gtfs_wiring.go` from
`GTFS_STATIC_URL`, independently of rider mode, and refreshed on
`GTFS_STATIC_REFRESH`. The variable is required: `main` refuses to start
without it, before opening the database. Rider mode borrows the refresher.
`internal/api/gtfs_handlers.go` serves the index to drivers as
`GET /api/v1/gtfs/routes`, `GET /api/v1/gtfs/routes/{route_id}/trips` and
`GET /api/v1/gtfs/trips/{trip_id}`
behind `auth.RequireAuth`. Absolute stop times are `rider.ServiceDayStart(date, tz)`
plus the `stop_times.txt` offsets, so after-midnight trips land on the next
calendar day. The trip payload carries the server's `RIDER_MAX_SHAPE_DISTANCE`
and schedule window so a client computing adherence locally applies the same
numbers.

---

## 9. iOS driver app and CarPlay

`ios/VehicleTracker` is a SwiftUI app whose state lives in one `TripSession`
(`Engine/TripSession.swift`): sign-in, the active trip, the Core Location
stream (from the rider SDK's `CoreLocationSource`), adherence, and a throttled
`LocationReporter` that honours the server's one-report-per-5-s limit. The
engine (`ShapeGeometry`, `ScheduleInterpolator`, `AdherenceEvaluator`) is a
port of `internal/rider/shape.go` and `rider.ScheduledOffsetAt`, judged with the
thresholds `GET /api/v1/gtfs/trips/{id}` returns. `Map/RouteMapViewController`
draws the trip for both the phone and the CarPlay window; `CarPlay/` holds the
scene delegate, a controller that observes `TripSession`, and pure template
builders. The CarPlay scene is a navigation app (`CPMapTemplate` root,
`CPNavigationSession` whose maneuvers are the stops).

---

*This document is part of the OneBusAway Vehicle Positions project maintained by the Open Transit Software Foundation.*
