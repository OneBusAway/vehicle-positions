# Development Guide

This guide is for contributors who want to run, verify, and iterate on the current Go server in this repository.

The environment variables below are the ones a development run needs. For the complete list — every variable the server reads, its default, and what happens when it is set wrong — see [configuration.md](configuration.md).

## Scope

The current implementation focuses on:

- ingesting location reports (`POST /api/v1/locations`)
- serving GTFS-RT vehicle positions (`GET /gtfs-rt/vehicle-positions`)
- exposing basic server status (`GET /api/v1/admin/status`)

## Prerequisites

- Go (matching `go.mod` toolchain)
- Docker + Docker Compose
- `curl`

## Quick Start (Docker)

To see the whole system working first, with nothing to configure, run
`make demo`: it starts the server on a sample schedule with simulated vehicles
driving it. See [demo.md](demo.md).

From the repository root:

1. Start the stack. Compose refuses to start without `JWT_SECRET` (32+ bytes)
   and `GTFS_STATIC_URL`, the GTFS static zip drivers pick their routes from,
   so export both first (or put them in a `.env` file next to
   `docker-compose.yml`). The image carries no GTFS file, so under Compose
   `GTFS_STATIC_URL` must be a URL the container can download:

   ```bash
   export JWT_SECRET=$(openssl rand -hex 32)
   export GTFS_STATIC_URL=https://agency.example.org/gtfs.zip
   export ADMIN_BOOTSTRAP_EMAIL=admin@example.com ADMIN_BOOTSTRAP_PASSWORD=local-dev-admin
   make up
   ```

   The admin is created only on the first boot of an empty database, and
   `make down` keeps the database volume. Export the same email and password
   in every new shell, or run `docker compose down -v` to start over with new
   ones.

   No feed to hand? The [local server run](#local-server-run-without-docker-server-container)
   below uses the repo's test feed, `internal/rider/testdata/fixture.zip`, instead.

2. Verify server health:

   ```bash
   curl http://localhost:8080/health
   ```

3. Run the smoke test against the running server:

   ```bash
   make smoke
   ```

   It signs in with `ADMIN_BOOTSTRAP_EMAIL` / `ADMIN_BOOTSTRAP_PASSWORD` (from
   step 1; it exits if either is unset) and prints `OK` for each step:
   `GET /health`, `POST /api/v1/auth/login`, a location posted by the
   simulator (which sets up a driver on a vehicle with an active trip, as
   `make simulate` does; the step fails unless the server accepted it),
   `GET /api/v1/admin/status` with the admin token, and
   `GET /gtfs-rt/vehicle-positions?format=json`. It needs only `curl` and Go,
   not `jq`. It targets `http://localhost:$PORT` (default 8080), so it also
   works against `make run` on another port, e.g. `PORT=9090 make smoke`. If
   the server runs with `FEED_AUTH_ENABLED=true`, set `FEED_API_KEY` to a feed
   API key.

4. Stop the stack when done:

   ```bash
   make down
   ```

## Local Server Run (without Docker server container)

You can run Postgres in Docker and run the Go server directly:

1. Export environment variables. Compose reads `JWT_SECRET` and
   `GTFS_STATIC_URL` even to start only the database, so do this first:

   ```bash
   export PORT=8080
   export DATABASE_URL='postgres://postgres:postgres@localhost:5432/vehicle_positions?sslmode=disable'
   export JWT_SECRET=$(openssl rand -hex 32)   # required; the server exits without 32+ bytes
   export GTFS_STATIC_URL=internal/rider/testdata/fixture.zip   # required; the repo's test feed, or your agency's zip
   export STALENESS_THRESHOLD=5m
   export FEED_AUTH_ENABLED=false   # true requires an X-API-Key on the GTFS-RT feed
                                    # only true/false/1/0 parse; anything else exits at startup
   ```

   Location retention is optional and off unless you set it:

   ```bash
   export LOCATION_RETENTION_PERIOD=720h   # keep 30 days; 0 or unset keeps forever
   export LOCATION_PRUNE_INTERVAL=1h       # how often the pruner sweeps
   export LOCATION_PRUNE_BATCH_SIZE=10000  # rows deleted per statement
   ```

2. Start only database:

   ```bash
   docker compose up -d db
   ```

3. Run server:

   ```bash
   make run
   ```

Migrations are applied automatically on server startup.

## Admin Web UI

The server also serves a session-authenticated admin UI at `/admin`
(dashboard, live map + trails, vehicle/user CRUD, assignments, trip history).
It's on by default; set `ADMIN_UI_ENABLED=false` if you want to run the
server with just the JSON API.

To sign in locally, seed the dev admin (`admin@test.com` / `password`) the
same way you'd seed the dev driver:

```bash
docker compose exec -T db psql -U postgres -d vehicle_positions < seed_dev.sql
```

Then visit `http://localhost:8080/admin/login`. For a from-scratch admin
instead of the seed one, set `ADMIN_BOOTSTRAP_EMAIL` /
`ADMIN_BOOTSTRAP_PASSWORD` before the server's first boot — it only creates
an admin when none exist yet, so it's safe to leave set across restarts.

Signing out (the admin UI's sign-out button, or `POST /api/v1/auth/logout`
for API clients) revokes that session's JWT server-side, so the token is
rejected from then on rather than merely dropped by the client. Both surfaces
share one token, so logging out of either ends both.

Deactivating or deleting a user, or changing their role, ends the access
tokens and admin UI session cookies already issued to them at once: every
authenticated request checks that the user still exists, is active, and holds
the role the token was issued for. A password change does not end an access
token that has already been issued: it stays valid until it expires or that
session is logged out, which is up to `ACCESS_TOKEN_TTL` for API clients and
up to 24 hours for the admin UI's session cookie.

If you're changing anything under `web/templates` or `web/styles/input.css`,
rebuild the compiled Tailwind CSS before checking your changes in the
browser:

```bash
make css
```

This compiles `web/styles/input.css` to `web/static/css/admin.css` (which is
what the server actually embeds and serves — the browser never sees
`input.css`) using a pinned Tailwind CLI binary (currently `v4.2.0`, see
`TAILWIND_VERSION` in the `Makefile`) that `make css` downloads to `.tools/`
on first use. CI checks in `web/static/css/admin.css` against the same
pinned version, so if you bump `TAILWIND_VERSION` in the `Makefile`, also
bump the version CI downloads in `.github/workflows/ci.yml` and re-run `make
css` to regenerate the checked-in output.

A template names a file under `web/static` as `{{asset "js/app.js"}}`, not by
its `/static/...` address. `asset` gives an address with a hash of all the
static files in it, which a browser keeps without asking again; the hash
changes when any file does, so nobody is left with an old copy. The plain
`/static/...` address still works, but the browser checks it with the server
on every page. In a script, `VT.icon(name)` gives an icon's address.
`TestStaticAssets_NothingNamesAFileByABareAddress` fails on a bare address in
a template or script, and a new file under `web/static` needs a line in
`TestStaticAssets_FileBudgets`.

Chrome and Edge fetch an admin page while the pointer rests on its link, from
a rule the shell's script puts in the page, so a `GET` under `/admin/` can
arrive before anyone has asked for the page, marked `Sec-Purpose: prefetch`.
A page must be safe to fetch that way: it changes nothing, and anything
meant to be seen once, like the message after a form, is left for the visit
that is shown (`fetchedAhead` in `admin_session.go`). A download under
`/admin/` is not a page, and the rule has to leave it out:
`TestShell_FetchesPagesAheadButNotDownloads` fails on a new one until it does.

Motion in the admin takes its time and its curve from a short scale at the
top of `web/styles/input.css`: `--t-hover` for a hover or a press,
`--t-state` for a chip or a toggle, `--t-enter` and `--t-exit` for something
coming in or going out, `--t-page` for a page change and `--t-move` for
something that turns or lands, with `--ease-enter`, `--ease-exit` and
`--spring` for the curves. Use these, not a time written out, and animate
only `transform`, `opacity` or a colour:
`TestMotion_EveryTransitionIsOnTheScale` and
`TestMotion_NothingElseAnimatesLayout` fail otherwise. An entrance or an exit
goes inside the `prefers-reduced-motion: no-preference` block, so someone who
asked their computer for less motion sees the change without the travel. To
have something fade out, hide it with the `hidden` attribute and give it the
exit transition, as `.toast` has; taking it out of the page leaves nothing to
fade. Bring it in with a transition from `@starting-style` too, not with
keyframes: Chrome starts no transition on a property that a keyframe
animation has been holding, so it would vanish when closed
(`TestMotion_NothingThatLeavesIsHeldByKeyframes`).

A row in a list can travel to the heading of the page it opens, and back on
Back. Mark what travels with `data-travel="subject"`, inside the same `<tr>`
as the row's `a.row-link`, and mark the same thing on the page it opens with
`data-landing="subject"`. `mark` is a second name, used for a trip's route.
`web/static/js/early.js` gives the row the name for the page change, and
`TestTravel_ARowAndItsPageMarkTheSameThing` renders both pages and fails when
they disagree. `early.js` is the one script in the head, because it has to
run before a page is first drawn. Keep it small, and put anything that can
wait in `app.js`.

A page a tab has shown before arrives without its entrances: `early.js` marks
it (`html[data-seen]`) from the list `app.js` keeps in `sessionStorage`. An
entrance added to the stylesheet belongs in that rule too, unless it marks
something that just happened, and `TestTravel_APageShownBeforeHasNoEntrances`
fails until it is one or the other.

The live map and a trip's map are both made by `VT.newMap` in
`web/static/js/maps.js`, which sets up their tiles and how the wheel zooms
them, and a map moves to a new view with `VT.fly`. A flight asks the tile
server only for the view it lands on. Leaflet cannot be told to do that, so
`VT.fly` works the tile layer's internals, for the Leaflet in
`web/static/vendor/`. After changing that Leaflet, open the live map with the
browser's network panel showing, pick a vehicle from a wide view, and check
that every tile asked for is of the level the map lands on. With a Leaflet
that lacks those internals the flight is Leaflet's own, which asks for every
level it crosses.

With a map file (`MAP_PMTILES_URL`) the two map pages also load
`web/static/js/map-file.js` and the two libraries in `web/static/vendor/` it
stands on: `pmtiles`, which reads the file a byte range at a time, and
`protomaps-leaflet`, which draws it as one more Leaflet layer. `VT.newMap` asks
`map-file.js` for the map's layer and takes its own image tiles when it gets
none, so everything else on a map is the same either way. To try it, serve a
PMTiles file from a host that answers byte ranges and sends
`Access-Control-Allow-Origin` (`npx http-server --cors` does both), and start
the server with `MAP_PMTILES_URL` set to it. After changing either library,
open the Live map in the light and the dark theme: the map should be drawn
with its district and street names, and with the file's host stopped the map
should draw OpenStreetMap's tiles.

A second visit should ask the file's host for its first 16 KB only. `http-server`
cannot show that: its `ETag` is a weak one (it starts with `W/`) and `--cors`
does not name it in `Access-Control-Expose-Headers`, so the page keeps nothing
and says so in the console. To see it, serve the file from a host that sends a
strong `ETag` and that header, such as Caddy's or nginx's file server with the
header added, or the bucket you will use, set up as in
[Deployment §12.6](deployment.md#126-offline-street-map). The page has to be
on `https` or on `localhost`.

Running behind a reverse proxy locally (rare, but if you're testing that
path)? Set `TRUST_PROXY_HEADERS=true` so client-IP-based rate limiting and
the session cookie's `Secure` flag look at `X-Forwarded-For` /
`X-Forwarded-Proto` instead of the raw connection.

## Running Tests

Run all tests:

```bash
make test
```

Notes:

- most tests are unit tests and run without external services
- DB integration tests, in `internal/store` and in `_test.go` files of `internal/api`, `internal/admin`, `internal/app`, `internal/auth` and `internal/retention`, require `DATABASE_URL` and are skipped when it is not set; on CI (`CI=true`) they fail instead, so they cannot pass without running
- the `TestMigration_*UpAndDown` tests each create and drop a database of their own, so the `DATABASE_URL` login needs the `CREATEDB` privilege (the docker compose `postgres` user is a superuser, so it has it); without it they fail with `permission denied to create database` rather than skip
- `TestLiveMap_InABrowser` drives the admin's live map in a real browser, headless, and is skipped unless `VP_BROWSER_TESTS=1`: `VP_BROWSER_TESTS=1 go test -run InABrowser ./internal/...`, which also runs `TestOverview_InABrowser` in `internal/admin`. It starts `CHROME_BIN` when that is set, or else the first of `google-chrome`, `google-chrome-stable`, `chromium` and `chromium-browser` on the `PATH`, or Chrome where it installs itself on a Mac. CI does not set `VP_BROWSER_TESTS`, so the test does not run there, though GitHub's Ubuntu runners do set `CHROME_BIN`

## Validating the Feed with gtfs-realtime-validator

CI runs MobilityData's [gtfs-realtime-validator](https://github.com/MobilityData/gtfs-realtime-validator)
against the three feeds on every pull request that touches Go code
(`.github/workflows/gtfs-rt-validator.yml`). It fails on any error rule
(`E...`) and prints the warnings (`W...`). To run the same check locally you
need JDK 17, Maven and `jq`; no database or Docker.

1. Write the feed snapshots. `TestWriteFeedSnapshots` runs the server's real
   routes in-process with the test feed `internal/rider/testdata/fixture.zip` loaded,
   plus one trip timed around the time the test runs, so the driver on it is
   minutes off the timetable rather than the hours the fixture's own trips
   would give; its middle stop has no times, as between timepoints in many
   real feeds. Three drivers report, a rider's trip is published, four rider
   notices are in force, and the three feeds are fetched four times, five
   seconds apart. Each feed goes in its own directory, `vehicle-positions/`,
   `trip-updates/` and `service-alerts/`, because the validator compares each
   snapshot with the one before it; `trip-updates-predicted/` is the trip
   updates feed as it is with `ARRIVAL_PREDICTIONS_ENABLED` on, predicted from
   kept times set in the test, and `combined/` holds the positions and the
   trip updates in one message, the only form on which the validator runs its
   cross-feed rules, such as E047 (a trip paired with a different `vehicle.id`
   in each feed). The notices cover the whole network, a route, a stop and a
   route at a stop; one starts tomorrow, one is published after the first
   fetch and one is ended after the second.
   The GTFS feed they were measured against is written beside them as
   `gtfs.zip`. The directory must be empty or not exist:

   ```bash
   FEED_SNAPSHOT_DIR=/tmp/feed-snapshots go test -run '^TestWriteFeedSnapshots$' -count=1 ./internal/app
   ```

2. Build the validator's batch jar. It has no release to download, so CI
   builds it from a pinned commit; use the same one (`VALIDATOR_COMMIT` in the
   workflow, and bump both together):

   ```bash
   git clone https://github.com/MobilityData/gtfs-realtime-validator /tmp/gtfs-realtime-validator
   cd /tmp/gtfs-realtime-validator
   git checkout 7041fa3fcaf674bf730e17325c179d329cdff6f2
   mvn --batch-mode --strict-checksums -DskipTests -pl gtfs-realtime-validator-lib package
   cd -
   ```

3. Run it once per directory. `-sort name` makes it read each snapshot's
   fetch time from the file name instead of the file's modified time:

   ```bash
   for feed in vehicle-positions trip-updates trip-updates-predicted combined service-alerts; do
     java -jar /tmp/gtfs-realtime-validator/gtfs-realtime-validator-lib/target/gtfs-realtime-validator-lib-1.0.0-SNAPSHOT-withAllDependencies.jar \
       -gtfs /tmp/feed-snapshots/gtfs.zip -gtfsRealtimePath /tmp/feed-snapshots/$feed -sort name
   done
   ```

4. Read the findings. The validator writes one `.results.json` next to each
   snapshot and exits 0 whatever it found:

   ```bash
   jq -r '.[] | .errorMessage.validationRule as $rule | .occurrenceList[]
     | "\($rule.errorId) \($rule.title): \(.prefix) \($rule.occurrenceSuffix)"' \
     /tmp/feed-snapshots/*/*.results.json | sort | uniq -c
   ```

In `vehicle-positions/` two warnings are expected today, once per snapshot,
both for the vehicle whose driver knows only the route: `W006` because its trip
has no `trip_id`, and `W009` (`schedule_relationship` not populated) because a
route alone names no trip to be scheduled against. Every trip the feed does
name is `SCHEDULED`, or `UNSCHEDULED` when `frequencies.txt` runs it by
headway. `trip-updates/`, `trip-updates-predicted/` and `service-alerts/` have
none. `combined/` repeats those two and adds `W003` for each vehicle and trip
in the positions feed with no trip update: the route-only vehicle, the parked
one, and the rider-reported
trip, which the trip updates feed leaves out by design. Any line starting with `E` is what fails CI.

## Simulating Vehicle Traffic

Use the built-in simulator to generate multiple moving vehicles:

```bash
make simulate
```

`POST /api/v1/locations` is authenticated, so the simulator needs an account to
sign in with. It reads `ADMIN_BOOTSTRAP_EMAIL` and `ADMIN_BOOTSTRAP_PASSWORD` by
default, or takes `-email`/`-password`, and it exits rather than starting
without them. The account has to have the admin role.

That login is only the start. The server allows one location report per driver
per 5 seconds, keyed on the JWT subject, so vehicles sharing a login would share
one budget and most of their reports would come back `429`. Instead the
simulator signs in as the admin, creates one `driver` account per vehicle
through `POST /api/v1/admin/users`, and logs each one in, so every vehicle
reports under its own identity and gets its own allowance. The accounts are
named `sim-driver-NNN-<run id>@simulator.invalid` and are left behind when the
run ends; delete them from the admin UI if they pile up.

Two consequences worth knowing:

- Startup makes one login per vehicle plus the simulator's own admin login, one
  at a time. The server allows ten logins per IP per minute, but a successful
  login hands its attempt back, so only failed ones use up that budget and a
  run of any size signs in without meeting the limiter. If a driver login is
  refused anyway, say because other clients behind the same address are
  failing theirs, the simulator waits and tries again. The admin login at
  startup does not retry: a refusal there stops the simulator.
- `-interval` now has to be 5 s or slower, but it no longer has to grow with
  `-vehicles`. The simulator warns at startup if the interval is too fast.

Use `-route R2` to keep the simulated vehicles on one GTFS route. Repeat the
flag to spread the vehicles across a specific set of routes in the order
given. Supply route IDs from the server's catalog. An unavailable ID stops
the run before it creates any simulated driver accounts.

Custom example:

```bash
go run ./cmd/simulator -url http://localhost:8080 -vehicles 5 -interval 6s -duration 2m
```

Exercise a driver coming back into coverage with
`go run ./cmd/simulator -vehicles 1 -offline-reports 3 -interval 10s -duration 2m`.
After each trip's first live fix, the simulator keeps the next three reports
locally with their original timestamps. It resumes live reporting and uploads
the kept fixes to the history endpoint, so they fill the gap in replay.
It drains any pending fixes before ending a trip, including at shutdown.
Choose between 1 and 500 fixes per outage. A failed or partial upload fails
the scenario.

For how the server held up with 50, 100 and 200 simulated vehicles, and how to
repeat that run, see [load-test.md](load-test.md).

## Watching Retention Prune Locally

Retention deletes location points older than `LOCATION_RETENTION_PERIOD`, measured from
`received_at` (when the server stored the point), not the device-reported `timestamp`.
The first sweep runs one full `LOCATION_PRUNE_INTERVAL` after startup.

To watch it work without waiting hours, run the server with a very short retention:

```bash
export LOCATION_RETENTION_PERIOD=2m
export LOCATION_PRUNE_INTERVAL=30s
make run
```

Then generate some points and wait for the sweep:

```bash
make simulate
```

The server logs `location retention enabled` at startup, and each sweep that removes
anything logs `pruned expired location points` with the row count and cutoff. Confirm
against the database:

```bash
docker compose exec db psql -U postgres -d vehicle_positions \
  -c "SELECT count(*), min(received_at) FROM location_points;"
```

Deletion is permanent, so use a scratch database for this rather than one holding data
you care about.

## Rider Mode Smoke Test

Rider mode is off by default. Exercising it end to end means starting the
server with `RIDER_MODE_ENABLED=true` and a `GTFS_STATIC_URL`, driving riders
along a trip with the `cmd/ridersim` simulator, and reading the resulting
entities back out of `/gtfs-rt/vehicle-positions?source=rider`. See
[`README.md`](../README.md#rider-mode-crowdsourced-positions) for the full
configuration reference.

The run below uses the committed test feed, `internal/rider/testdata/fixture.zip`,
whose trip `T1` is a 1001 m straight line scheduled 08:00-08:10 on weekdays.
Two settings make it runnable at any hour:

- `RIDER_SCHEDULE_EARLY=24h RIDER_SCHEDULE_LATE=24h` widens the
  schedule-adherence window so `T1` matches whatever the clock says. The
  simulator itself never fakes time — it walks the shape in real time, and
  `-speed` is what controls how fast it gets through it.
- `STALENESS_THRESHOLD=30s` makes the "agency" vehicle
  disappear 30 s after its last report instead of five minutes later, so you
  do not have to wait to see the rider take over.

### 1. Start the server

The server's own driver half is always a trusted source — a trip a driver is
reporting through this server suppresses and corroborates riders on it without
any `TRUSTED_GTFS_RT_URLS` — so the engine has something authoritative to check
riders against as soon as a driver reports. `TRUSTED_FEED_MAX_AGE` is what
bounds an external feed; the local driver half is bounded by
`STALENESS_THRESHOLD`.

The credentials below are generated per run rather than written down, because
the server listens on every interface: it has no loopback-only mode, so anyone
who can reach port 18080 can reach this admin account. Run the smoke test on a
machine that is not on an untrusted network. Step 2 needs the generated
password, so echo it once and copy it into that terminal.

```bash
export PORT=18080
export DATABASE_URL='postgres://postgres:postgres@localhost:5432/vehicle_positions?sslmode=disable'
export JWT_SECRET=$(openssl rand -hex 32)
export ADMIN_BOOTSTRAP_EMAIL=admin@test.com ADMIN_BOOTSTRAP_PASSWORD=$(openssl rand -hex 16)
export RIDER_MODE_ENABLED=true GTFS_STATIC_URL=internal/rider/testdata/fixture.zip
export RIDER_SCHEDULE_EARLY=24h RIDER_SCHEDULE_LATE=24h
export STALENESS_THRESHOLD=30s
docker compose up -d db
go run ./cmd/server
```

### 2. Drive a trusted vehicle down T1

In a second terminal. `/api/v1/locations` needs a bearer token; the
bootstrapped admin's works. Set `ADMIN_PASSWORD` to the value the first
terminal generated (`echo $ADMIN_BOOTSTRAP_PASSWORD` there).

```bash
export ADMIN_PASSWORD=...   # from the first terminal
TOKEN=$(curl -s -X POST localhost:18080/api/v1/auth/login \
  -H 'Content-Type: application/json' \
  -d "$(jq -nc --arg p "$ADMIN_PASSWORD" '{email:"admin@test.com",password:$p}')" | jq -r .token)

# bus-1 sits 300 m along T1's shape and reports every 3 s for a minute
( for i in $(seq 1 20); do
    curl -s -X POST localhost:18080/api/v1/locations \
      -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
      -d "{\"vehicle_id\":\"bus-1\",\"trip_id\":\"T1\",\"latitude\":47.6027,\"longitude\":-122.33,\"timestamp\":$(date +%s)}" >/dev/null
    sleep 3
  done ) &
```

### 3. Run a rider along the same trip

```bash
go run ./cmd/ridersim -url http://localhost:18080 \
  -gtfs internal/rider/testdata/fixture.zip -trip T1 \
  -interval 1s -speed 10 -expect-end arrived
```

It registers a fresh anonymous rider, opens a ride, and walks the shape at
10 m/s, so the 1001 m trip takes about 100 s. Expect the state to go
`pending` -> `verified` within about 5 s, and `published` to flip to `true`
around 15 s in (a new rider needs twelve corroborated points before the server
will publish it):

```
T1/9d1b2e6f: ride started state=pending report=5s batch=12 shape=1001m
T1/9d1b2e6f: state=verified corroboration=corroborated published=false accepted=5 ...
T1/9d1b2e6f: state=verified corroboration=corroborated published=true  accepted=5 ...
T1/9d1b2e6f: ended arrived after 1001m along the shape (101 points sent, 0 dropped)
all 1 rides ended as expected
```

The process exits 1 if any ride ends with a reason other than `-expect-end`,
and 2 if the invocation itself is wrong (an unknown `-expect-end` reason, say).
A server response saying the ride has already ended leaves its outcome
unconfirmed and fails the expectation check.

Corroboration flaps while the driver is parked — you will see it move between
`corroborated`, `none` and `unavailable` as the rider walks past `bus-1` and
the odd jittered fix fails to match. That is expected; what matters is that
`published` stays `true` once it flips, since a ride stays corroborated for
good after twelve corroborated points.

### 4. Watch the rider take over from the agency feed

While `bus-1` is reporting, the rider is verified but suppressed — the agency
already covers `T1`:

```bash
curl -s 'localhost:18080/gtfs-rt/vehicle-positions?format=json&source=rider' | jq '.entity | length'   # 0
curl -s 'localhost:18080/gtfs-rt/vehicle-positions?format=json&source=driver' | jq '.entity | length'  # 1
```

About 30 s after the driver loop ends, `bus-1` goes stale, the driver half no
longer covers `T1`, and the rider's estimate appears instead:

```bash
curl -s 'localhost:18080/gtfs-rt/vehicle-positions?format=json&source=rider' | jq '.entity[0].vehicle.vehicle'
# {"id":"rider:T1:20260902","label":"Rider-reported"}
```

### 5. Check that an off-route rider is thrown out

`-offroute-after` steps 300 m east of the shape after the given delay. Five
consecutive non-matching points reject the ride, so this ends in about 10 s:

```bash
go run ./cmd/ridersim -url http://localhost:18080 \
  -gtfs internal/rider/testdata/fixture.zip -trip T1 \
  -interval 1s -speed 10 -offroute-after 5s -expect-end off_route
# T1/c75ec0df: state=rejected ... off_route_streak=5
# T1/c75ec0df: server ended the ride: off_route
```

### 6. Check the admin view

```bash
curl -s localhost:18080/api/v1/admin/rider/status -H "Authorization: Bearer $TOKEN" | jq .
```

`gtfs` should show the loaded feed, and `trusted_feeds[0].last_error` should
be empty.

### Simulator flags

`make ridersim` runs the default one-rider case against `localhost:$(PORT)`
(8080 unless `PORT` is set, matching `make run`). The full set:

| Flag | Default | Meaning |
|---|---|---|
| `-url` | `http://localhost:8080` | Server base URL |
| `-gtfs` | `internal/rider/testdata/fixture.zip` | GTFS static zip path or URL |
| `-trip` | — | Trip id to simulate; repeat for more than one |
| `-random` | `0` | Extra trips picked at random from those running that day |
| `-start-date` | today | Service date, `YYYYMMDD`, in the feed's timezone |
| `-interval` | `5s` | Time between simulated GPS fixes |
| `-speed` | `10` | Metres per second along the shape |
| `-noise` | `8` | Metres of Gaussian jitter added to each fix, and the accuracy each fix reports (floor 5 m) |
| `-offroute-after` | `0` | Leave the shape by 300 m after this long |
| `-riders-per-trip` | `1` | Riders on each trip |
| `-duration` | `0` | Stop each ride after this long (0 = when the shape ends) |
| `-expect-end` | — | Require every ride to end with this reason |

Two server limits bound how hard you can push it. Registration is capped at
five riders per minute per IP: the simulator registers riders one at a time,
250 ms apart, and a rider that is refused waits 12 s and tries again (ten
attempts), so a large `-random`/`-riders-per-trip` run ramps up over a couple
of minutes rather than failing. Each ride may also report only once every two
seconds, which is why `report_interval_seconds` from the server, not
`-interval`, decides how often a batch goes out.

Timestamps go over the wire as whole seconds and the server ignores a fix that
is not newer than the last one, so `-interval` below `1s` samples the shape
more finely but still uploads at most one fix per second.

## Feed API Keys Locally

With `FEED_AUTH_ENABLED=true` the GTFS-RT feed requires an `X-API-Key` header.
`seed_dev.sql` seeds the key `local-dev-feed-key`, so the quickest check is:

```bash
curl -H 'X-API-Key: local-dev-feed-key' \
  'http://localhost:8080/gtfs-rt/vehicle-positions?format=json'   # 200

curl -i 'http://localhost:8080/gtfs-rt/vehicle-positions'         # 401
```

To walk the real flow instead, mint a key through the admin API:

```bash
ADMIN_JWT=$(curl -s -X POST http://localhost:8080/api/v1/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"email":"admin@test.com","password":"password"}' | jq -r .token)

# The raw key is in this response only; it is stored as a SHA-256 hash
KEY=$(curl -s -X POST http://localhost:8080/api/v1/admin/api-keys \
  -H "Authorization: Bearer $ADMIN_JWT" \
  -H 'Content-Type: application/json' \
  -d '{"name":"local test"}' | jq -r .key)

curl -s -o /dev/null -w '%{http_code}\n' -H "X-API-Key: $KEY" \
  http://localhost:8080/gtfs-rt/vehicle-positions   # 200

# Revoke it, then the same key is rejected
ID=$(curl -s -H "Authorization: Bearer $ADMIN_JWT" \
  http://localhost:8080/api/v1/admin/api-keys | jq -r '.api_keys[0].id')
curl -s -X DELETE -H "Authorization: Bearer $ADMIN_JWT" \
  "http://localhost:8080/api/v1/admin/api-keys/$ID"

curl -s -H "X-API-Key: $KEY" \
  http://localhost:8080/gtfs-rt/vehicle-positions   # 401 inactive API key
```

## API Sanity Checks

### Submit one location

```bash
curl -X POST http://localhost:8080/api/v1/locations \
  -H 'Content-Type: application/json' \
  -d '{
    "vehicle_id": "demo-vehicle-42",
    "trip_id": "t_5_0830",
    "route_id": "5",
    "latitude": -1.2921,
    "longitude": 36.8219,
    "bearing": 180,
    "speed": 8.5,
    "accuracy": 12,
    "timestamp": '"$(date +%s)"'
  }'
```

### Get feed (JSON debug format)

```bash
curl 'http://localhost:8080/gtfs-rt/vehicle-positions?format=json'
```

Add `-H 'X-API-Key: local-dev-feed-key'` when running with
`FEED_AUTH_ENABLED=true`.

### Get admin status

```bash
curl http://localhost:8080/api/v1/admin/status
```

### Browse the GTFS catalog

With `GTFS_STATIC_URL=internal/rider/testdata/fixture.zip` and a driver token in `$TOKEN`:

```bash
curl -s -H "Authorization: Bearer $TOKEN" http://localhost:8080/api/v1/gtfs/routes | jq
curl -s -H "Authorization: Bearer $TOKEN" 'http://localhost:8080/api/v1/gtfs/routes/R1/trips' | jq
curl -s -H "Authorization: Bearer $TOKEN" 'http://localhost:8080/api/v1/gtfs/trips/T1' | jq '.stops[0], .thresholds'
```

## Troubleshooting

- `connection refused` when posting locations:
  - confirm server is running on `localhost:8080`
- server exits at startup with `refusing to start: drivers pick their route and run from a GTFS schedule`,
  or Compose reports `required variable GTFS_STATIC_URL is missing a value`:
  - set `GTFS_STATIC_URL` — see Quick Start or Local Server Run above
- DB connection/migration errors:
  - check `DATABASE_URL`
  - verify Postgres container is healthy (`docker compose ps`)
- `address already in use` for `0.0.0.0:5432` when running `make up`:
  - another local Postgres is using port `5432`
  - stop that service, or update [docker-compose.yml](../docker-compose.yml) to map a different host port and adjust `DATABASE_URL` accordingly
- `401` from the feed:
  - `FEED_AUTH_ENABLED=true` requires an `X-API-Key` header; the seeded dev key is `local-dev-feed-key`
  - `inactive API key` means the key exists but was revoked — mint a new one via `POST /api/v1/admin/api-keys`
- empty feed:
  - make sure timestamp is within 5 minutes of server time (this is request validation in `handlers.go`, independent of `STALENESS_THRESHOLD`)
  - ensure coordinates are valid and non-zero

## iOS driver app

The iOS driver app lives in `ios/VehicleTracker` (XcodeGen project; the
`.xcodeproj` is generated and git-ignored) and depends on the local rider SDK
package `ios/VehiclePositionsKit` for Core Location. Requires Xcode 27 and
`brew install xcodegen`.

The Xcode's name differs from Mac to Mac. The first line lists every Xcode on
this Mac with its version; put the path of the 27 one in `DEVELOPER_DIR`:

```bash
mdfind 'kMDItemCFBundleIdentifier == "com.apple.dt.Xcode"' | while read -r x; do echo "$(defaults read "$x/Contents/Info" CFBundleShortVersionString)  $x"; done
export DEVELOPER_DIR=/Applications/Xcode.app/Contents/Developer  # your Xcode 27
cd ios/VehicleTracker
xcodegen generate
open VehicleTracker.xcodeproj
```

Tests (Swift Testing, hosted by the app) run on a simulator with iOS 26.4 or
later; create one on the iOS 27 runtime if none exists. Keep
`-collect-test-diagnostics never`: without it, when a test fails Xcode 27 first
collects diagnostics such as a sysdiagnose, which can hold the command ten
minutes or more after the tests finish.

```bash
UDID=$(xcrun simctl create "VehicleTracker iPhone" "iPhone 17 Pro" com.apple.CoreSimulator.SimRuntime.iOS-27-0)
xcodebuild test -project VehicleTracker.xcodeproj -scheme VehicleTracker -destination "id=$UDID" \
  -collect-test-diagnostics never
```

For the manual end-to-end walkthrough against a local server (login, trip
picker, simulated GPS along the fixture route, the feed check) see
[`docs/ios-smoke-test.md`](ios-smoke-test.md).
