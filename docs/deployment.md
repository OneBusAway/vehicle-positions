# Production Deployment Guide

## 1. Who this is for, and what you get

This guide is for the person who will run the Vehicle Tracker for a transit
agency: an IT administrator or a technically inclined operations manager. It
assumes you can use a Linux shell and `sudo`, and that you have never seen this
codebase before. For running the project on a laptop while developing it, read
[`development.md`](development.md) instead.

What you are deploying is one Go binary plus one PostgreSQL database. The
binary ingests location reports from the Android driver app, keeps the current
position of every active vehicle in memory, and publishes a standard GTFS
Realtime **Vehicle Positions** feed at `GET /gtfs-rt/vehicle-positions`, with
a **Trip Updates** feed carrying each vehicle's measured delay (and, with
arrival predictions on, its expected arrival at each stop ahead) at
`GET /gtfs-rt/trip-updates` and a **Service Alerts** feed carrying the notices
an admin writes for riders at `GET /gtfs-rt/service-alerts`. The
same binary serves a browser admin UI at `/admin` (sign-in, dashboard, live
fleet map, vehicle and user management, trip history, rider notices) and a JSON API under
`/api/v1/`. Database migrations and the admin UI's templates and CSS are
compiled into the binary, so there is nothing else to install or copy to the
server.

Run **one** instance of the server against a database. Current vehicle
positions, rider-mode sessions and the rate limiters all live in the process's
memory, so a second instance would answer with a different view of the fleet.
On startup the server reloads recent positions from the database
(`GetRecentLocations`), so a restart is not a data loss event — it just costs a
few seconds of feed continuity.

## 2. Sizing and prerequisites

| Requirement | What you need |
|---|---|
| Host | A Linux server with a public IP. 1 vCPU and 1 GB RAM comfortably serves a fleet of tens of vehicles; the process holds one small record per active vehicle in memory. [`load-test.md`](load-test.md) has measured numbers for 50, 100 and 200 vehicles reporting every 10 seconds, with the server and PostgreSQL given one CPU and 1 GB each. |
| Disk | Sized for `location_points`, the only table that grows quickly. Fifty vehicles reporting every 10 seconds over a 16-hour service day is roughly 105 million rows a year (see the README's [Data Retention & Privacy](../README.md#31-server-go) notes). Turn on retention (section 6) and this stops mattering. |
| PostgreSQL | 15 or newer. The project's own stack runs `postgres:19-alpine` (`docker-compose.yml`), so 19 is the best-tested choice for a new install. It may run on the same host or a managed service. |
| GTFS schedule | Your agency's GTFS static zip, at a URL the server can download or as a file on the host. The server will not start without one: drivers pick their route and run from it. Use the same feed OneBusAway uses (section 11). |
| DNS + TLS | A hostname (`tracker.example.org` throughout this guide) pointing at the host, and a certificate. Section 7 uses Let's Encrypt. |
| Build tooling | Either Docker (option A) **or** Go 1.27.5 or newer (option B, `go.mod` declares `go 1.27.5`). Option A can pull the published image, `ghcr.io/onebusaway/vehicle-positions`, instead of building one. |
| Ports | 80 and 443 open to the internet. Port 8080 (the app) and 5432 (PostgreSQL) must **not** be reachable from the internet. |

`shapes.txt` is optional in the feed. A trip with no shape gets one drawn as
straight lines through its stops, so drivers can still pick it. The trip
catalog marks that shape (`shape.from_stops` in `GET /api/v1/gtfs/trips/{id}`),
and rider verification skips its on-route distance check for it, since the
route curves away from those lines between stops. A trip is left out only when
it has no stop times, or fewer than two stops with a location; the server logs
a `skipped unusable GTFS trips` warning with the counts. A feed with no usable
trip at all is refused like one that cannot be downloaded: at startup the
server falls back on the last copy it loaded, and does not start if it has
none; on a refresh it keeps the schedule it already has.

By default the GTFS-RT feed endpoint is unauthenticated: anyone who can reach the
server can read the current positions of your fleet. That is normally what you
want (a public realtime feed); if it isn't, [Feed access](#feed-access) explains
how to require an API key. Either way, the reverse proxy is the only thing between
the world and everything else the binary serves, so do not skip section 7.

## 3. Configuration reference

Every setting is an environment variable. There is no configuration file.

Rules that apply to the whole table:

- Durations use Go's `time.ParseDuration` syntax: `30s`, `5m`, `24h`, `2160h`.
  There is no "days" unit.
- An unset or empty variable takes the default. A value that cannot be parsed
  is **ignored**, logged as a warning, and the default is used instead — so
  check the logs after a change rather than assuming it took effect.
  `FEED_AUTH_ENABLED` (see [Feed access](#feed-access)), `MAP_PMTILES_URL`
  (see [Driver app map](#driver-app-map)), `PRIVACY_POLICY_URL` (see
  [Driver app privacy policy](#driver-app-privacy-policy)) and
  `RIDER_STOP_URL` (see [Printed rider notices](#printed-rider-notices)) are stricter on
  purpose: a value they cannot use stops the server at startup. So does a `DATABASE_URL` or
  `PORT` the server cannot use.
- Booleans accept anything Go's `strconv.ParseBool` accepts: `true`, `false`,
  `1`, `0`, `t`, `f`, `TRUE`, `FALSE`.

### Core

| Variable | Default | Purpose |
|---|---|---|
| `PORT` | `8080` | TCP port the HTTP server listens on. It binds every interface; there is no loopback-only mode, so keep the port off the internet with a firewall or a Docker port binding (sections 4, 5 and 7). |
| `DATABASE_URL` | `postgres://postgres:postgres@localhost:5432/vehicle_positions?sslmode=disable` | PostgreSQL connection string. The default is a development convenience — always set it explicitly in production. See [section 6.7](#67-connection-pool-sizing) for pool sizing guidance. |
| `DB_POOL_MAX_CONNS` | `max(4, CPU count)` | Maximum PostgreSQL connection pool size. By default pgxpool uses the greater of 4 or CPU cores. |
| `DB_POOL_MIN_CONNS` | `0` | Minimum PostgreSQL connection pool size. |
| `DB_POOL_ACQUIRE_TIMEOUT` | `0s` | Maximum wait to acquire a connection from the pool before failing fast; `0s` waits on the request context. |
| `DB_STATEMENT_TIMEOUT` | `0s` | PostgreSQL `statement_timeout` applied to every pooled connection; `0s` leaves the server default. |
| `JWT_SECRET` | — (required) | HMAC-SHA256 key that signs every driver, admin and rider token. The server logs an error and exits 1 if it is unset or shorter than 32 bytes. Generate with `openssl rand -hex 32`. |
| `STALENESS_THRESHOLD` | `5m` | How long a vehicle stays in the feed after its last report, and the window used to reseed the tracker at startup. Must be positive — a value of `0s` crashes the server at startup. |
| `READ_TIMEOUT` | `15s` | HTTP server read timeout. |
| `WRITE_TIMEOUT` | `15s` | HTTP server write timeout. |
| `IDLE_TIMEOUT` | `60s` | HTTP keep-alive idle timeout. |

### GTFS schedule

| Variable | Default | Purpose |
|---|---|---|
| `GTFS_STATIC_URL` | — (required) | Your agency's GTFS static zip, as an `http(s)://` URL or a local file path. Drivers pick their route and run from it. The server logs an error and exits 1 if it is unset, before touching the database, or if the feed cannot be downloaded or parsed at startup and the database holds no copy of it from an earlier start. With a copy, it starts on that and logs a warning. |
| `GTFS_STATIC_REFRESH` | `24h` | How often to check for a new schedule. HTTP feeds with `ETag` or `Last-Modified` are revalidated before downloading again. A failed refresh keeps the previous index and logs. After a start on the saved copy, it is asked for again every 5 minutes (or this often, if shorter) until it loads. Must be positive; a zero or negative value is rejected with a warning and the default is used. |

Before deploying a new schedule, run `vehicle-positions check-gtfs -source /path/to/schedule.zip`
to see how many routes, stops and trip templates the driver catalog can use.
The check uses the normal loader and works without a database or a server
secret. Omit `-source` to check the file or HTTP(S) URL in `GTFS_STATIC_URL`.
Add `-date YYYY-MM-DD` to require usable scheduled trips on that service date,
including any calendar exceptions. An invalid feed or a selected date with no
usable trips gives a nonzero exit status.

### Driver app map

| Variable | Default | Purpose |
|---|---|---|
| `MAP_PMTILES_URL` | unset | The street map the driver app shows under the route: an `https` URL of a PMTiles file covering your service area, hosted wherever you like. Section [12.6](#126-offline-street-map) says how to make and host one. The server never fetches the file; it hands the URL to drivers at `GET /api/v1/map`, and to the admin website, whose Live map and trip pages draw the same file in place of OpenStreetMap's tiles. Unset, the app draws the route on a plain background and the admin website draws OpenStreetMap's tiles. A value that is not an `http(s)` URL with a host, or that contains a username or password, stops the server at startup. Plain `http` is accepted with a warning, but Android release builds refuse to download over it. |

### Driver app privacy policy

| Variable | Default | Purpose |
|---|---|---|
| `PRIVACY_POLICY_URL` | unset | The agency's privacy policy, an `https` URL the driver apps open in the phone's browser. The server hands it to drivers at `GET /api/v1/agency`. Unset, the apps show no link. A value that is not an `https` URL with a host, or that contains a username or password, stops the server at startup. |

### Printed rider notices

| Variable | Default | Purpose |
|---|---|---|
| `RIDER_STOP_URL` | unset | The stop's page in your rider app, an `https` URL with `{stop_id}` where the stop's GTFS ID goes. For OneBusAway Wayfinder that is `https://<your wayfinder>/stops/<agency id>_{stop_id}`, with the agency ID your OneBusAway server gives the feed. A sheet printed for a stop carries a QR code to that page when its notice has no link of its own. Unset, such a sheet has no code. A value that is not an `https` URL with a host and `{stop_id}`, or that contains a username or password, stops the server at startup. |

### Admin UI and proxying

| Variable | Default | Purpose |
|---|---|---|
| `ADMIN_UI_ENABLED` | `true` | Serves the browser admin UI at `/admin`. Set to `false` to run the JSON API only; the `/admin` routes then return 404. **This is on by default**, so decide before you expose the host. |
| `ADMIN_BOOTSTRAP_EMAIL` | unset | Email of the first admin account. Takes effect only when `ADMIN_BOOTSTRAP_PASSWORD` is also set. |
| `ADMIN_BOOTSTRAP_PASSWORD` | unset | Password for that account: at least 8 characters and at most 72 bytes (bcrypt's limit; fewer than 72 characters if it contains non-ASCII letters). The account is created only when the `users` table holds zero admins, so the pair is a no-op on every later boot. On that first boot, a password outside those limits aborts startup rather than creating a weak account. |
| `TRUST_PROXY_HEADERS` | `false` | Read the client IP from the last `X-Forwarded-For` hop and the scheme from `X-Forwarded-Proto`. Set to `true` **only** behind a reverse proxy you control (section 7). |

See the README's [Admin web UI](../README.md#admin-web-ui) section for the
sign-in behaviour, including the one limitation worth knowing up front:
deactivating a user or changing their password blocks new logins immediately
but does not revoke tokens already issued — those stay valid for up to 24
hours.

### Feed access

| Variable | Default | Purpose |
|---|---|---|
| `FEED_AUTH_ENABLED` | `false` | Require an `X-API-Key` header on `GET /gtfs-rt/vehicle-positions`, `GET /gtfs-rt/trip-updates` and `GET /gtfs-rt/service-alerts`. Accepts only what `strconv.ParseBool` accepts; anything else (`yes`, `on`, a typo) stops the server at startup instead of defaulting, so a misspelled value can't leave the feed public while you believe it is locked. |

Turning this on is a breaking change for every feed consumer: anything that
doesn't send a valid key starts getting `401` with `missing API key`,
`invalid API key` or `inactive API key`. Create a key for each consumer first
with `POST /api/v1/admin/api-keys` (admin token required; the raw key appears in
that response and nowhere else), hand the keys out, and only then set the flag.
The README's **Feed API Keys** section has the full create, list and revoke
walkthrough.

### Metrics endpoint

| Variable | Default | Purpose |
|---|---|---|
| `METRICS_ENABLED` | `false` | Serve `GET /metrics` for Prometheus (section [9](#prometheus-metrics)). Off, the route is not registered and answers 404. A value that is not a boolean, or `true` without a usable `METRICS_TOKEN`, logs an `ERROR` and leaves it **off**; the server still starts, and the scraper shows the target down at once. |
| `METRICS_TOKEN` | unset | The bearer token a scraper must send, as `Authorization: Bearer <token>`. Required when `METRICS_ENABLED` is `true`, and read only then. At least 32 characters; generate it with `openssl rand -hex 32`. Anything else gets `401`, logged as a `WARN` with the client address and never the token, at most once a minute with a count of the refusals left out since the last line. |

### Location retention (driver data)

| Variable | Default | Purpose |
|---|---|---|
| `LOCATION_RETENTION_PERIOD` | `0` | How long to keep rows in `location_points`, measured from server receipt time, and the alerts in `alert_history` that cleared before then. `0` (the default) keeps them forever. |
| `LOCATION_PRUNE_INTERVAL` | `1h` | How often the pruner sweeps. The first sweep runs one full interval after startup, not at boot. |
| `LOCATION_PRUNE_BATCH_SIZE` | `10000` | Rows deleted per statement, each batch in its own transaction, so a large backlog does not stall location ingest. |

Deletion is permanent — there is no archive step. The README's
[retention notes](../README.md#31-server-go) cover the privacy reasoning and
the operator caveats in full.

### Audit log retention

| Variable | Default | Purpose |
|---|---|---|
| `AUDIT_LOG_RETENTION_PERIOD` | `0` | How long to keep rows in `audit_log`: who changed which vehicle, account, trip or API key, in the admin or its API, when admins and viewers signed in and out, which of their accounts someone failed to sign in to, and from which address. `0` (the default) keeps them forever. A positive duration deletes older rows every hour, the first time an hour after startup. A negative one logs an error and keeps everything. |

### Rider mode (crowdsourced positions)

Rider mode is off by default and adds nothing to the driver-reported feed when
disabled. Turn it on only if you intend to accept positions from riders' phones.
Riders are verified against the schedule in [GTFS schedule](#gtfs-schedule).

| Variable | Default | Purpose |
|---|---|---|
| `RIDER_MODE_ENABLED` | `false` | Enable the rider routes, verification engine and feed merge. |
| `TRUSTED_GTFS_RT_URLS` | empty | Comma-separated external VehiclePositions feeds used to corroborate riders. This server's own driver-reported positions count as a trusted source only when the driver entered the GTFS trip id (matching is by trip id, so a route-only driver report doesn't corroborate); with no external feed, a trip no driver is reporting that way has corroboration `unavailable`. A trip with two or more vehicles on it at once, in a feed or among this server's drivers, as on a route run by headway, also has corroboration `unavailable`: it isn't known which vehicle the rider is on, so the rider is checked against none. The trip still counts as covered, so no rider estimate is published for it. |
| `TRUSTED_FEED_POLL` | `30s` | Poll interval for those feeds. |
| `TRUSTED_FEED_MAX_AGE` | `5m` | Trusted entities older than this are dropped. |
| `RIDER_JWT_TTL` | `8760h` | Lifetime of an anonymous rider token (one year). |
| `RIDER_MAX_SHAPE_DISTANCE` | `60` | Metres from the route shape (plus the fix's reported accuracy) for a point to match. |
| `RIDER_MAX_SPEED` | `35` | Metres per second; a higher implied along-shape speed is treated as implausible. |
| `RIDER_SCHEDULE_EARLY` | `15m` | How early a trip may be running and still match. |
| `RIDER_SCHEDULE_LATE` | `90m` | How late a trip may be running and still match, and how late the day before's run may be and still be dated to that day (below). |
| `RIDER_POINT_MAX_AGE` | `90s` | A ride whose latest matched point is older than this stops contributing to the feed. |
| `RIDER_POINT_RETENTION` | `168h` | `ride_points` rows older than this are deleted hourly. |

Every rider-mode value above except `RIDER_SCHEDULE_EARLY` and
`RIDER_SCHEDULE_LATE` must be positive: a zero or negative one is rejected with
a warning and the default is used instead. The two schedule windows are taken as
given, so setting either to `0s` narrows the adherence window rather than
falling back.

`RIDER_SCHEDULE_LATE` is read with rider mode on or off: it also sets how late
the day before's run may be and still be dated to that day, which dates
driver-started trips, the feed's `start_date` and the reports. A negative value
counts as zero for that grace, and a large one, like the `24h` the development
guide uses for smoke tests, widens it as well. The README's
[Rider mode](../README.md#rider-mode-crowdsourced-positions) section documents
the API and the verification model.

## 4. Option A — Docker Compose on one host

The `docker-compose.yml` in the repository root is the **development** stack: it
publishes PostgreSQL on port 5432 and uses the password `postgres`. Do not
deploy it as-is. Pull the published image (or build your own) and run the file
below instead.

### 4.1 Pull a pinned image

Each server release is published to the GitHub Container Registry as
`ghcr.io/onebusaway/vehicle-positions`, for `linux/amd64` and `linux/arm64`, so
a small ARM machine works as well as an x86 one. Pull a full `X.Y.Z` version:

```bash
docker pull ghcr.io/onebusaway/vehicle-positions:X.Y.Z
```

The [package page](https://github.com/OneBusAway/vehicle-positions/pkgs/container/vehicle-positions)
lists every published tag. Versions come from the repository's `server-vX.Y.Z`
git tags (`server-v1.2.3` publishes `1.2.3`), so this lists them as well:

```bash
git ls-remote --tags https://github.com/OneBusAway/vehicle-positions.git 'server-v*'
```

`.github/workflows/server-image.yml` publishes the image only when the project
pushes a `server-v*` tag (a version) or a commit to `main` (`edge`), so there
is nothing to pull until the first of those. If neither list shows a version
yet, build your own (below) rather than running `edge` in production.

| Tag | Points at |
|-----|-----------|
| `X.Y.Z` | That release |
| `X.Y` | The most recent `X.Y.*` release |
| `latest` | The most recent release |
| `X.Y.Z-rc.1` and other pre-releases | That pre-release only; it never moves `X.Y` or `latest` |
| `edge`, `sha-<short sha>` | Builds of `main`, for testing only |

Pin the full `X.Y.Z` in production, not `latest`. A tag that does not move is
what makes a rollback possible: you can always start the previous version
again.

The image is multi-stage (`golang:1.27.5-alpine` builds a static binary,
`alpine:3.25` runs it), exposes port 8080, and has `vehicle-positions` as its
entrypoint.

To run modified code, or before any version is published, build the image from
the repository instead, and tag it with the commit SHA for the same rollback
reason:

```bash
git clone https://github.com/OneBusAway/vehicle-positions.git
cd vehicle-positions
docker build -t vehicle-positions:$(git rev-parse --short HEAD) .
```

The repository's development `docker-compose.yml` builds this same image through
its `build: .` line, which is why the production file below refers to an
explicit tag instead: it is what lets you roll back, and it keeps the image
pinned when you edit the compose file.

### 4.2 The environment file

```bash
sudo mkdir -p /srv/vehicle-positions
sudo chown "$USER": /srv/vehicle-positions
cd /srv/vehicle-positions
umask 077
cat > .env <<EOF
JWT_SECRET=$(openssl rand -hex 32)
GTFS_STATIC_URL=https://agency.example.org/gtfs.zip
POSTGRES_PASSWORD=$(openssl rand -hex 24)
ADMIN_BOOTSTRAP_EMAIL=ops@example.org
ADMIN_BOOTSTRAP_PASSWORD=$(openssl rand -hex 12)
EOF
chmod 600 .env
cat .env   # copy the bootstrap password somewhere safe, you need it once
```

Replace the `GTFS_STATIC_URL` value with your agency's GTFS static zip. It has
to be a URL: the image carries no GTFS file, so a path on the host does not
exist inside the container.

`chmod 600` matters: `JWT_SECRET` is the key that signs admin tokens, so anyone
who can read this file can mint an administrator session for your server.

### 4.3 `compose.yaml`

#### Upgrading an existing PostgreSQL 17 volume

For a fresh installation, skip to the Compose file below. PostgreSQL 19 cannot
use a 17 data directory directly. The image now stores the cluster under
`/var/lib/postgresql/19/docker` and mounts the volume at `/var/lib/postgresql`.
Keep the old volume intact for rollback. Do not run `docker compose down -v`.

1. Before changing the Compose file, save a copy of it and stop all writers.
   With the 17 database still running, run the following from the project
   directory in a POSIX shell. Use the same Compose file and project name
   throughout. These commands use the database user configured in the container.

   ```sh
   umask 077
   docker compose stop server
   docker compose exec -T db sh -c 'pg_dump -U "$POSTGRES_USER" -Fc "$POSTGRES_DB"' > vehicle-positions-17.dump
   ```

2. Check that the dump succeeded and keep a backup off the host. Run
   `docker compose down` without removing volumes. Update the image and mount
   as shown below, changing **both** occurrences of `pgdata` to a fresh volume
   name such as `pgdata19` in your file. Keep the database name and user unchanged.
3. Start only the new database and restore before starting the application.

   ```sh
   docker compose up -d --wait db
   docker compose exec -T db sh -c 'pg_restore --single-transaction -U "$POSTGRES_USER" -d "$POSTGRES_DB"' < vehicle-positions-17.dump
   ```

4. Verify the restore succeeded and compare table counts with the old database.
   Run `docker compose up -d` and check the server logs before allowing writes.
   If the restore fails, stop the new stack, restore the saved Compose file and
   start the 17 stack with its original volume. Rolling back after writes resume
   requires reconciling those writes.

#### Compose file

Save this next to the `.env` file as `/srv/vehicle-positions/compose.yaml`,
replacing `X.Y.Z` with the version you pulled (or the whole `image:` value with
`vehicle-positions:<SHA>` if you built your own).

```yaml
services:
  db:
    image: postgres:19-alpine
    restart: unless-stopped
    environment:
      POSTGRES_USER: vehicle_positions
      POSTGRES_PASSWORD: ${POSTGRES_PASSWORD:?set POSTGRES_PASSWORD in .env}
      POSTGRES_DB: vehicle_positions
    # No `ports:` on purpose. The database is reachable from the server
    # container over the compose network and from nowhere else.
    volumes:
      - pgdata:/var/lib/postgresql
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U vehicle_positions"]
      interval: 5s
      timeout: 5s
      retries: 5

  server:
    image: ghcr.io/onebusaway/vehicle-positions:X.Y.Z
    restart: unless-stopped
    # On stop the server drains in-flight requests for up to 10s, then the
    # analytics reporter's background work for up to 35s. Docker's default of
    # 10s would kill it partway through.
    stop_grace_period: 60s
    # Bound to loopback: nginx on the host reaches it, the internet does not.
    ports:
      - "127.0.0.1:8080:8080"
    environment:
      PORT: "8080"
      DATABASE_URL: "postgres://vehicle_positions:${POSTGRES_PASSWORD}@db:5432/vehicle_positions?sslmode=disable"
      JWT_SECRET: "${JWT_SECRET:?JWT_SECRET must be set; the server requires 32+ bytes}"
      GTFS_STATIC_URL: "${GTFS_STATIC_URL:?set GTFS_STATIC_URL in .env}"
      STALENESS_THRESHOLD: "5m"
      TRUST_PROXY_HEADERS: "true"
      ADMIN_UI_ENABLED: "true"
      LOCATION_RETENTION_PERIOD: "2160h"
      LOCATION_PRUNE_INTERVAL: "1h"
      # Prometheus scraping (section 9) stays off until both are set in .env.
      METRICS_ENABLED: "${METRICS_ENABLED:-false}"
      METRICS_TOKEN: "${METRICS_TOKEN:-}"
      # First boot only. Delete these two lines and re-run `docker compose up -d`
      # once you have signed in and confirmed the account works.
      ADMIN_BOOTSTRAP_EMAIL: "${ADMIN_BOOTSTRAP_EMAIL}"
      ADMIN_BOOTSTRAP_PASSWORD: "${ADMIN_BOOTSTRAP_PASSWORD}"
    depends_on:
      db:
        condition: service_healthy

volumes:
  pgdata:
```

Start it:

```bash
docker compose up -d
docker compose logs -f server
```

The server creates its schema on the first boot, so there is no migration step
to run. `TRUST_PROXY_HEADERS: "true"` is correct here only because section 7
puts nginx in front; if you have not done that yet, leave it `"false"`.

### 4.4 After the first sign-in

Remove `ADMIN_BOOTSTRAP_EMAIL` and `ADMIN_BOOTSTRAP_PASSWORD` from
`compose.yaml` and the matching lines from `.env`, then `docker compose up -d`
to apply. They are harmless if left (the bootstrap is skipped once an admin
exists) but they keep a working admin password in plain text on disk for no
further benefit.

## 5. Option B — systemd and a native binary

Use this when you already run PostgreSQL on the host and would rather not add
Docker.

### 5.1 Build and install the binary

```bash
git clone https://github.com/OneBusAway/vehicle-positions.git
cd vehicle-positions
CGO_ENABLED=0 go build -o vehicle-positions ./cmd/server
sudo install -o root -g root -m 0755 vehicle-positions /usr/local/bin/vehicle-positions
ls -l /usr/local/bin/vehicle-positions
```

The binary embeds the migrations, HTML templates and CSS, so this single file is
the entire application. You can build it on a build host and copy it to the
server, as long as both are the same OS and architecture.

### 5.2 Create the service account

```bash
sudo useradd --system --no-create-home --shell /usr/sbin/nologin vehicle-positions
```

### 5.3 The environment file

```bash
sudo touch /etc/vehicle-positions.env
sudo chown root:vehicle-positions /etc/vehicle-positions.env
sudo chmod 0640 /etc/vehicle-positions.env
sudo tee /etc/vehicle-positions.env >/dev/null <<'EOF'
PORT=8080
DATABASE_URL=postgres://vehicle_positions:CHANGE_ME@127.0.0.1:5432/vehicle_positions?sslmode=disable
JWT_SECRET=CHANGE_ME
GTFS_STATIC_URL=CHANGE_ME
STALENESS_THRESHOLD=5m
TRUST_PROXY_HEADERS=true
ADMIN_UI_ENABLED=true
LOCATION_RETENTION_PERIOD=2160h
LOCATION_PRUNE_INTERVAL=1h
# First boot only — delete both lines after you have signed in.
ADMIN_BOOTSTRAP_EMAIL=ops@example.org
ADMIN_BOOTSTRAP_PASSWORD=CHANGE_ME
EOF
```

Then replace each `CHANGE_ME` (`openssl rand -hex 32` for `JWT_SECRET`, your
agency's GTFS static zip for `GTFS_STATIC_URL`). Two things to know about this
file:

- systemd's `EnvironmentFile` is **not** a shell script. Write
  `JWT_SECRET=abc123`, not `export JWT_SECRET=...`, and do not expect
  `$(openssl rand -hex 32)` to be evaluated — paste the generated value in.
- `0640 root:vehicle-positions` keeps it readable by the service and root only.
  It holds both the database password and the token-signing key.

### 5.4 The unit file

```ini
# /etc/systemd/system/vehicle-positions.service
[Unit]
Description=OneBusAway Vehicle Tracker
Documentation=https://github.com/OneBusAway/vehicle-positions
After=network-online.target postgresql.service
Wants=network-online.target

[Service]
Type=simple
User=vehicle-positions
Group=vehicle-positions
EnvironmentFile=/etc/vehicle-positions.env
ExecStart=/usr/local/bin/vehicle-positions
Restart=on-failure
RestartSec=5s
KillSignal=SIGTERM
# The server drains in-flight requests for up to 10s on SIGTERM.
# Analytics reporter background work drains for up to 35s afterward.
# Allow additional time for process cleanup.
TimeoutStopSec=60s

NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectControlGroups=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
LockPersonality=yes

[Install]
WantedBy=multi-user.target
```

`ProtectSystem=strict` makes the whole filesystem read-only for this service.
That is fine because the server writes nothing to disk — it logs to stdout and
stores everything else in PostgreSQL. If `GTFS_STATIC_URL` is a *local* GTFS
zip, give it an absolute path to a file the service can read; a URL needs no
filesystem access at all.

`After=postgresql.service` only orders startup when PostgreSQL runs on this
same host. If the database is remote, drop it — the server exits 1 when it
cannot reach the database, and `Restart=on-failure` will retry every 5 seconds
until it can.

Enable and start:

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now vehicle-positions
sudo systemctl status vehicle-positions
sudo journalctl -u vehicle-positions -f
```

### 5.5 Keep port 8080 private

The server binds every interface. With no reverse proxy in front of it, that
means the admin UI is on the internet over plain HTTP. Block the port at the
firewall and let nginx reach it over loopback:

```bash
sudo ufw allow 80/tcp
sudo ufw allow 443/tcp
sudo ufw deny 8080/tcp
sudo ufw enable
```

## 6. Database

### 6.1 Create the role and database

For option B (option A's compose file does this for you):

```bash
sudo -u postgres createuser --pwprompt vehicle_positions
sudo -u postgres createdb --owner vehicle_positions vehicle_positions
```

Put the password you chose into `DATABASE_URL`, percent-encoding any special
character in it (`%2F` for `/`, `%40` for `@`, `%25` for `%`). Use
`sslmode=disable` only for a database on the same host reached over loopback;
for a database on another machine use `sslmode=require`, or
`sslmode=verify-full` with a CA you trust.

### 6.2 Migrations

There is no separate migration command and no `migrate` subcommand. The server
runs every pending migration itself at startup, from a copy of `migrations/`
compiled into the binary, before it starts listening. A failed migration is a
startup failure: the process logs `could not run migrations` and exits 1
without serving traffic. This means a deploy is just "restart the new binary",
and it also means you should take a backup before upgrading (section 10).

### 6.3 Backups

Take a compressed custom-format dump; it restores selectively and compresses
well.

```bash
# pg_dump runs as the postgres user, so the directory must be writable by it.
sudo mkdir -p /var/backups/vehicle-positions
sudo chown postgres:postgres /var/backups/vehicle-positions
sudo chmod 0700 /var/backups/vehicle-positions

sudo -u postgres pg_dump -Fc vehicle_positions \
  -f /var/backups/vehicle-positions/vehicle_positions-$(date +%F).dump
```

For the Docker Compose deployment, run `pg_dump` inside the database container
and pipe the result out. The dump goes to stdout here, and the `>` of a plain
redirect would be opened by your own shell before `sudo` ever runs — so write
the file through `sudo tee` (or back it up somewhere your user can already
write):

```bash
sudo mkdir -p /var/backups/vehicle-positions
sudo chmod 0700 /var/backups/vehicle-positions
docker compose exec -T db pg_dump -U vehicle_positions -Fc vehicle_positions \
  | sudo tee /var/backups/vehicle-positions/vehicle_positions-$(date +%F).dump >/dev/null
```

Automate it with a systemd timer. Two files, the service for option B first:

```ini
# /etc/systemd/system/vehicle-positions-backup.service
[Unit]
Description=Back up the vehicle-positions database
After=postgresql.service

[Service]
Type=oneshot
User=postgres
ExecStart=/bin/sh -c 'pg_dump -Fc vehicle_positions -f /var/backups/vehicle-positions/vehicle_positions-$(date +%%F).dump'
ExecStartPost=/usr/bin/find /var/backups/vehicle-positions -name "vehicle_positions-*.dump" -mtime +30 -delete
```

For the Docker Compose deployment, use this service in its place. It runs as
root, which can reach Docker, from the directory that holds `compose.yaml`. The
dump goes to a `.part` file first, so a dump that fails never leaves an empty
file under the day's name. `UMask=0077` makes each dump readable by root only,
since it holds every password hash and the drivers' location history:

```ini
# /etc/systemd/system/vehicle-positions-backup.service (option A)
[Unit]
Description=Back up the vehicle-positions database
Requires=docker.service
After=docker.service

[Service]
Type=oneshot
WorkingDirectory=/srv/vehicle-positions
UMask=0077
ExecStart=/bin/sh -c 'f=/var/backups/vehicle-positions/vehicle_positions-$(date +%%F).dump; docker compose exec -T db pg_dump -U vehicle_positions -Fc vehicle_positions > "$$f.part" && mv "$$f.part" "$$f"'
ExecStartPost=/usr/bin/find /var/backups/vehicle-positions -name "vehicle_positions-*.dump*" -mtime +30 -delete
```

The timer is the same for both:

```ini
# /etc/systemd/system/vehicle-positions-backup.timer
[Unit]
Description=Nightly vehicle-positions database backup

[Timer]
OnCalendar=*-*-* 02:30:00
Persistent=true

[Install]
WantedBy=timers.target
```

```bash
# Option B's unit runs as postgres, into the directory you chowned above.
sudo systemctl daemon-reload
sudo systemctl enable --now vehicle-positions-backup.timer
sudo systemctl start vehicle-positions-backup.service   # prove it works now
```

`%%F` is doubled because systemd itself uses `%` for specifiers, and `$$f` for
the same reason: systemd reads `$` too, and passes `$$` on as `$`. Copy the dumps
off the host — a backup on the same disk as the database is not a backup.

### 6.4 Restore

Stop the server first so nothing writes while the schema is being replaced.

```bash
sudo systemctl stop vehicle-positions
sudo -u postgres pg_restore --clean --if-exists \
  -d vehicle_positions /var/backups/vehicle-positions/vehicle_positions-2026-09-01.dump
sudo systemctl start vehicle-positions
```

For the Docker Compose deployment, feed the dump to `pg_restore` inside the
database container, from the directory that holds `compose.yaml`:

```bash
cd /srv/vehicle-positions
docker compose stop server
sudo cat /var/backups/vehicle-positions/vehicle_positions-2026-09-01.dump \
  | docker compose exec -T db pg_restore -U vehicle_positions --clean --if-exists -d vehicle_positions
docker compose start server
```

### 6.5 Retention

`location_points` is a per-driver GPS trace and the fastest-growing table in the
system, so decide how long you intend to keep it before you go live. A good
starting point is 90 days, swept hourly:

```
LOCATION_RETENTION_PERIOD=2160h
LOCATION_PRUNE_INTERVAL=1h
```

Retention is off by default, deletion is permanent, and the period is measured
from when the server received the point rather than the timestamp the phone
reported — the README's [retention notes](../README.md#31-server-go) explain
each of those and the privacy reasoning behind them. Pick a period consistent
with local law and your agency's driver-privacy policy, and export anything you
want to keep before you turn it on.

### 6.6 If the retention index build was interrupted

Migration 000011 builds the index the pruner relies on,
`idx_location_points_received_at`, with `CREATE INDEX CONCURRENTLY`, which
does not lock the table against writes. Migrations run before the server
listens, though, so drivers keep reporting during the build only where another
instance is still serving. If that build is interrupted (the server is
killed mid-upgrade, the database restarts, a timeout cancels it), Postgres
keeps the half-built index and marks it invalid. Queries never use an invalid
index, and the migration's `IF NOT EXISTS` sees the name and skips the build,
so running the migration again does not repair it. The pruner then scans all
of `location_points` on every sweep, and nothing in the logs says so.

An interrupted upgrade shows up at the next start: the server exits 1 and logs
`could not run migrations` with `Dirty database version 11`. Drop the index,
mark 000010 as the last migration applied, and start the server again. It
reruns 000011 and then any later migrations. Do this only when the dirty
version is 11.

```bash
sudo -u postgres psql -d vehicle_positions \
  -c "DROP INDEX CONCURRENTLY IF EXISTS idx_location_points_received_at" \
  -c "UPDATE schema_migrations SET version = 10, dirty = false"
```

If the server is already running past that point, for example because someone
marked 000011 as applied to get it started, check for invalid indexes:

```bash
sudo -u postgres psql -d vehicle_positions \
  -c "SELECT indexrelid::regclass AS index FROM pg_index WHERE NOT indisvalid"
```

No rows is the healthy answer. If `idx_location_points_received_at` is listed,
drop it and build it again. Keep the two statements as separate `-c` flags:
neither `CONCURRENTLY` statement can run inside a transaction, and one `-c`
with both would be one.

```bash
sudo -u postgres psql -d vehicle_positions \
  -c "DROP INDEX CONCURRENTLY IF EXISTS idx_location_points_received_at" \
  -c "CREATE INDEX CONCURRENTLY idx_location_points_received_at ON location_points (received_at)"
```

On Docker Compose, replace `sudo -u postgres psql -d vehicle_positions` with
`docker compose exec db psql -U vehicle_positions -d vehicle_positions`.

### 6.7 Connection pool sizing

The server uses a `pgxpool` connection pool shared across location report ingest, API requests, and Analytics day reads. By default, `pgxpool` sizes the pool to `max(4, CPU count)`, which yields 4 connections on the recommended 1 vCPU host. The Analytics page bounds concurrent day reads to two connections so at least two connections remain available for location ingest and real-time operations.

For larger fleets, higher concurrency, or multi-CPU hosts:
- **Pool sizing (`DB_POOL_MAX_CONNS`, `DB_POOL_MIN_CONNS`)**: Bigger fleets with high ingest rates can raise `DB_POOL_MAX_CONNS` to provide headroom for simultaneous driver reports, web requests, and background jobs. Setting `DB_POOL_MAX_CONNS` below 4 (1 to 3) is permitted, but because Analytics reads can use up to two connections at once, a pool smaller than 4 allows Analytics reads to hold all or most connections, causing location reports and API requests to wait. The server logs a warning at startup when `DB_POOL_MAX_CONNS` is set below 4.
- **Connection acquire timeout (`DB_POOL_ACQUIRE_TIMEOUT`)**: Under connection pool exhaustion, incoming requests wait for an available connection. Setting `DB_POOL_ACQUIRE_TIMEOUT` (e.g. `1s` or `2s`) causes blocked acquires to fail fast as backpressure, preventing requests from queuing and goroutines from accumulating.
- **Statement timeout (`DB_STATEMENT_TIMEOUT`)**: Bounds individual query runtimes across pooled connections (e.g. `15s`), ensuring a slow or lock-waiting query does not hold a connection indefinitely. Note that this timeout applies to background cleanup jobs (such as `DeleteRidePointsBefore`) as well as request handlers; ensure the timeout is long enough for background sweeps to complete without rolling back. Migrations open a separate connection and are unaffected.
- **Monitoring**: Pool pressure and acquisition activity can be monitored in Prometheus via the `vehicle_positions_db_pool_*` series (see [section 9](#9-monitoring)).

## 7. Reverse proxy and TLS

Terminate TLS in nginx and forward to the server on loopback.

### 7.1 Get a certificate

```bash
sudo apt install nginx certbot
sudo mkdir -p /var/www/html
sudo certbot certonly --webroot -w /var/www/html -d tracker.example.org
```

Certbot installs its own renewal timer; confirm it with
`systemctl list-timers | grep certbot` and test with
`sudo certbot renew --dry-run`.

### 7.2 The nginx site

```nginx
# /etc/nginx/sites-available/vehicle-positions
server {
    listen 80;
    listen [::]:80;
    server_name tracker.example.org;

    # Leave this reachable over HTTP so certificate renewals keep working.
    location /.well-known/acme-challenge/ {
        root /var/www/html;
    }

    location / {
        return 301 https://$host$request_uri;
    }
}

server {
    listen 443 ssl;
    listen [::]:443 ssl;
    http2 on;                 # nginx 1.25.1+; older builds: `listen 443 ssl http2;`
    server_name tracker.example.org;

    ssl_certificate     /etc/letsencrypt/live/tracker.example.org/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/tracker.example.org/privkey.pem;
    ssl_protocols       TLSv1.2 TLSv1.3;
    ssl_prefer_server_ciphers off;

    # Location reports are a few hundred bytes; the location endpoint itself
    # caps bodies at 1 MiB. This stops oversized uploads at the proxy first.
    client_max_body_size 2m;

    access_log /var/log/nginx/vehicle-positions.access.log;
    error_log  /var/log/nginx/vehicle-positions.error.log;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host              $host;
        proxy_set_header X-Real-IP         $remote_addr;
        proxy_set_header X-Forwarded-For   $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_read_timeout 60s;
    }
}
```

```bash
sudo ln -s /etc/nginx/sites-available/vehicle-positions /etc/nginx/sites-enabled/
sudo nginx -t
sudo systemctl reload nginx
```

The site needs no `gzip` or caching settings for the admin website. The server
compresses its own pages and files for a browser that asks, and tells the
browser which files it may keep; nginx passes both through as they are.

### 7.3 Then, and only then, set `TRUST_PROXY_HEADERS=true`

With the proxy in place, set `TRUST_PROXY_HEADERS=true` and restart the server.
It changes three things: the admin login rate limiter buckets by the real client
IP instead of nginx's, the admin's **Audit log** records each change, sign-in,
failed sign-in and sign-out with that IP too, and the admin session cookie is
marked `Secure` because the server can now tell the request arrived over HTTPS.
With or without the setting, the limiters count an IPv6 client by its /64,
the block one phone or one server is given, so it can't take a fresh bucket
from each address it holds.

Leave it `false` whenever the server can be reached directly. A client can send
any `X-Forwarded-For` it likes, so trusting the header without a proxy in front
lets an attacker spoof their IP and escape the login rate limiter. The server
reads the **rightmost** hop of `X-Forwarded-For`, which is exactly the value
`$proxy_add_x_forwarded_for` appends — nginx's own observation of who connected
— so a client-supplied header cannot displace it. The README's
[admin UI section](../README.md#admin-web-ui) states the same rule.

## 8. First boot checklist

```bash
# 1. Liveness: the process is up and serving.
curl https://tracker.example.org/health
# {"status":"ok"}

# 2. Readiness: it can reach the database. 503 with {"status":"degraded"} if not.
curl -i https://tracker.example.org/ready
# HTTP/2 200 ... {"status":"ok"}

# 3. The feed answers, with no vehicles yet.
curl 'https://tracker.example.org/gtfs-rt/vehicle-positions?format=json'
```

4. Open `https://tracker.example.org/admin/login` and sign in with
   `ADMIN_BOOTSTRAP_EMAIL` and `ADMIN_BOOTSTRAP_PASSWORD`. Change that password
   from the admin UI once you are in.

5. Remove `ADMIN_BOOTSTRAP_EMAIL` and `ADMIN_BOOTSTRAP_PASSWORD` from the
   environment file and restart. They are only read when the `users` table has
   no admin, so keeping them buys nothing and leaves a valid password on disk.

6. In the admin UI, create your first vehicle (**Vehicles → New**), then a
   driver user (**Users → New**), then assign the vehicle to that driver from
   the user's page. The assignment is what makes the vehicle appear in the
   driver app's vehicle picker (`GET /api/v1/vehicles` lists a driver's active
   assigned vehicles).

7. Hand that driver's email and password to a phone running the Android app,
   with `https://tracker.example.org` as the server URL, and watch the vehicle
   appear on **Map**.

## 9. Monitoring

| Check | What it tells you |
|---|---|
| `GET /health` | The process is alive and serving HTTP. Always `{"status":"ok"}`; it touches nothing else. Use it as the liveness probe. |
| `GET /ready` | The database answered a ping within 2 seconds. `200 {"status":"ok"}` or `503 {"status":"degraded"}`. Use it as the readiness probe and alert on it. |
| `GET /api/v1/admin/status` | Requires an admin bearer token. Returns `status`, `uptime_seconds`, `active_vehicles`, `total_vehicles_tracked` and `last_update`. This is the one that tells you whether data is actually flowing. |
| `/admin/dashboard` and `/admin/map` | The human version of the same picture: active vehicles, recent trips, live positions. |
| `GET /metrics` | Off by default. The Health page's counts, the schedule and the open alerts for Prometheus; see [Prometheus metrics](#prometheus-metrics) below. |

Fetching the status endpoint from a script:

```bash
TOKEN=$(curl -s -X POST https://tracker.example.org/api/v1/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"email":"ops@example.org","password":"..."}' | jq -r .token)

curl -s https://tracker.example.org/api/v1/admin/status \
  -H "Authorization: Bearer $TOKEN" | jq .
# {"status":"ok","uptime_seconds":3600,"active_vehicles":12,...}
```

### Prometheus metrics

`GET /metrics` serves the same counts as the admin **Health** page in the
Prometheus text format, for Prometheus, Grafana Agent or anything else that
scrapes it. It is off until you set `METRICS_ENABLED=true` and a
`METRICS_TOKEN` of at least 32 characters (`openssl rand -hex 32`); see the
[configuration reference](configuration.md#prometheus-metrics). Under Docker
Compose, put both in `.env`: the section 4.3 compose file passes them to the
server. The token is
required rather than a loopback-only mode because the server cannot tell a
local scraper from the internet: under Docker the scraper is on the bridge
network, not loopback, and behind nginx every request comes from loopback.

```yaml
scrape_configs:
  - job_name: vehicle-positions
    scheme: https
    authorization:
      credentials_file: /etc/prometheus/vehicle-positions-token
    static_configs:
      - targets: ["tracker.example.org"]
```

| Series | What it is |
|---|---|
| `vehicle_positions_reports_total{outcome}` | Counter of position reports since the server started: `accepted`, `ignored` (a fix coarser than 100 m, answered and dropped), `invalid`, `unauthorized`, `rate_limited`, `server_error`. |
| `vehicle_positions_feed_fetches_total{outcome}` | Counter of GTFS-RT feed fetches: `served`, `refused`, `invalid`, `server_error`. |
| `vehicle_positions_feed_fetches_by_type_total{feed,outcome}` | The same outcomes since startup for each feed: `vehicle_positions`, `trip_updates`, and `service_alerts`. Each series includes both protobuf and JSON fetches. |
| `..._reports_last_hour`, `..._feed_fetches_last_hour` | The same over the last hour, the Health page's numbers. |
| `vehicle_positions_vehicles_reporting` | Vehicles with a report accepted in the last full minute. |
| `vehicle_positions_gtfs_checked_timestamp_seconds` | When the schedule was last loaded or confirmed unchanged. |
| `vehicle_positions_gtfs_loaded_timestamp_seconds`, `_gtfs_routes`, `_gtfs_trips` | When the schedule was downloaded, and its size. |
| `vehicle_positions_arrival_table_reloads_total{outcome}`, `vehicle_positions_arrival_table_rows`, `vehicle_positions_arrival_table_last_success_timestamp_seconds` | Successful and failed reads of learned arrival times, the number of stop-pair and time rows used for predictions, and the last successful read in Unix seconds. Present only with arrival predictions enabled. The last-success sample appears after the first successful read. |
| `vehicle_positions_gtfs_service_ends_timestamp_seconds` | When the loaded timetable’s last scheduled trip finishes, including overnight and frequency runs. Omitted when there is no scheduled service. |
| `vehicle_positions_alerts{kind}` | Open alerts by kind, as the Alerts page lists them. `vehicle_positions_alerts_listed` is 0 when the database could not be read and the alerts are missing. |
| `vehicle_positions_build_info{goversion,revision}` | Always 1. The published image is built without git, so its `revision` is `unknown`. |
| `vehicle_positions_db_pool_connections{state}`, `vehicle_positions_db_pool_max_connections` | Current acquired, idle, total and constructing connections, and the configured maximum. |
| `vehicle_positions_db_pool_acquires_total`, `_canceled_acquires_total`, `_empty_acquires_total` | Successful acquisitions, acquisitions canceled by their context, and successful acquisitions that waited because the pool was empty. |
| `vehicle_positions_db_pool_connections_created_total`, `..._connections_destroyed_total{reason}` | Connection construction attempts initiated by the pool (including failed attempts), and connections destroyed by the pool, with destruction reason `max_lifetime` or `idle`. |
| `vehicle_positions_alert_webhook_outbox_pending` | Number of alert webhook posts queued for delivery, including posts held in memory when the outbox could not be written. |
| `vehicle_positions_alert_webhook_deliveries_total{outcome}` | Counter of alert webhook deliveries completed since startup: `delivered`, `failed` (posts the server gave up on; an admin can send them again from the Alerts page, and each retried post is counted again by its new outcome). |
| `vehicle_positions_alert_webhook_delivery_attempts_total` | Counter of HTTP post attempts to the alert webhook endpoint. |
| `vehicle_positions_retention_prune_runs_total{pruner,status}` | Retention sweeps executed by pruner (`location`, `audit`, `tokens`, `webhooks`) and status (`success`, `error`). |
| `vehicle_positions_retention_pruned_rows_total{pruner}` | Expired database rows removed by background retention sweeps since startup. |

The counts are kept in memory, so a restart starts them again from zero;
Prometheus's `rate()` and `increase()` handle that. For example, alert on
`increase(vehicle_positions_reports_total{outcome="server_error"}[10m]) > 0`, or
on `time() - vehicle_positions_gtfs_checked_timestamp_seconds > 2 * 86400` when
the daily schedule refresh has stopped working.

### Logs

The server writes structured JSON to stdout, one object per line — under
systemd that goes to the journal, under Compose to the container log.

```bash
sudo journalctl -u vehicle-positions -f            # option B
docker compose logs -f server                      # option A
```

Every request logs `{"msg":"request","method":...,"path":...,"status":...,"duration_ms":...}`.
Startup logs `starting server` with the port, `seeded tracker` with the count of
vehicles restored from the database, and `location retention enabled` when
retention is on. Because the format is JSON, this is a usable triage command:

```bash
sudo journalctl -u vehicle-positions -o cat \
  | jq 'select(.level=="ERROR" or .level=="WARN")'
```

Watch both levels, not just `ERROR`. Several failures that matter are logged at
`WARN`: `readiness check failed` (the database did not answer),
`failed to seed tracker from database` (the feed started empty after a restart),
`rider: GTFS refresh failed, keeping the previous index` and
`rider: trusted feed poll failed, keeping the previous vehicles` (rider mode is
running on stale data). `location retention prune failed` is logged at `ERROR`.

The **Schedule** row on **Overview** shows when a static GTFS refresh failed.
A server that starts on its saved copy shows **Cached copy** until it loads
the source again. The system continues to use the last valid schedule while
the latest refresh is failing.

### What to alert on

- `/ready` returning 503 for more than a minute — the database is unreachable,
  and location reports are being lost, not queued.
- `active_vehicles` at 0 during service hours while buses are running. This is
  the failure that no process-level check catches: the server is healthy, the
  feed is just empty because no phone is reporting.
- `last_update` older than your `STALENESS_THRESHOLD` during service hours.
- Log lines at `ERROR` or `WARN` — `location retention prune failed` is an
  `ERROR`, while `readiness check failed` is a `WARN`. If you would rather not
  alert on log levels at all, key the database alert off the `/ready` probe
  above; it covers the same failure and is easier to reason about.
- Certificate expiry, if you are not relying on certbot's own renewal timer.

## 10. Upgrading

The server runs any new migrations itself when it starts (section 6.2), and
nothing ever runs them backwards. Take a backup before every upgrade (section
6.3): if the new version changes the schema, that backup is the only way back
to the old one (see [Rolling back](#rolling-back)).

Docker Compose with the published image (section 4.1). Pick the new `X.Y.Z`
from the
[package page](https://github.com/OneBusAway/vehicle-positions/pkgs/container/vehicle-positions)
or the `server-v*` tags, and note the tag you are running now: it is the one
you put back to roll back. After the backup, change the `server` service's
`image:` line in `/srv/vehicle-positions/compose.yaml` to
`ghcr.io/onebusaway/vehicle-positions:X.Y.Z`, then pull it and restart only
that service. The database container keeps running.

```bash
git ls-remote --tags https://github.com/OneBusAway/vehicle-positions.git 'server-v*'
cd /srv/vehicle-positions
docker compose pull server && docker compose up -d server
docker compose logs -f server
```

Docker Compose with an image you build yourself:

```bash
cd /path/to/checkout && git pull
docker build -t vehicle-positions:$(git rev-parse --short HEAD) .
# edit the image tag in /srv/vehicle-positions/compose.yaml
cd /srv/vehicle-positions && docker compose up -d
docker compose logs -f server
```

systemd:

```bash
cd /path/to/checkout && git pull
CGO_ENABLED=0 go build -o vehicle-positions ./cmd/server
sudo install -o root -g root -m 0755 vehicle-positions /usr/local/bin/vehicle-positions
sudo systemctl restart vehicle-positions
sudo journalctl -u vehicle-positions -n 50
```

What a restart costs: pending migrations apply before the server listens, so a
schema change shows up as a slightly longer startup. The in-memory tracker is
reseeded from the database using `STALENESS_THRESHOLD`, so recently active
vehicles reappear in the feed immediately. Rider-mode rides are held in memory
only and do not survive a restart — every active ride is ended and filed as the
new process starts.

The upgrade that adds migration 000019 is not slight. It scans all of
`location_points` for duplicate fixes and builds a unique index on it before the
server listens, so the feed is down until it finishes. Retention is off by
default (section 6.5), so the table may hold every fix since you went live, and
then this can take a while. Check the table's size before you upgrade, and pick
a quiet hour if it is large:

```bash
sudo -u postgres psql -d vehicle_positions \
  -c "SELECT pg_size_pretty(pg_total_relation_size('location_points'))"
# Docker Compose:
docker compose exec db psql -U vehicle_positions -d vehicle_positions \
  -c "SELECT pg_size_pretty(pg_total_relation_size('location_points'))"
```

The upgrade that adds migration 000024 makes sign-in match an email in any
case and stores every email lower-case, so two accounts can no longer share an
address in different cases. Where they do, the oldest active one keeps the
address and each other one becomes `name+duplicate-<id>@domain`, which still
signs in with its own password. To list them before you upgrade:

```bash
sudo -u postgres psql -d vehicle_positions -c "SELECT id, email, active FROM users
  WHERE lower(email) IN (SELECT lower(email) FROM users GROUP BY 1 HAVING count(*) > 1)
  ORDER BY lower(email), id"
```

Afterwards, search Users for `+duplicate` and give each one a real address
or deactivate it.

The upgrade that adds migration 000046 removes the spaces around vehicle
labels, agency tags and user names saved by earlier versions, so a vehicle
tagged `north ` now matches the `north` filter. A user whose name was blank
gets their email address as the name. To list them, run this right after you
upgrade. It also lists anyone whose name was already their email address, so
check each one before you change it:

```bash
sudo -u postgres psql -d vehicle_positions -c "SELECT id, email FROM users
  WHERE name = email ORDER BY id"
```

Read the release notes for new default-on surfaces before you upgrade. The
admin UI is the example the README calls out: it did not exist in earlier
versions and it is **on by default**, so an upgrade exposes `/admin` unless you
set `ADMIN_UI_ENABLED=false` first.

Upgrading from a version that ran without `GTFS_STATIC_URL`: it is now
required. Add it to `.env` and `compose.yaml` (option A) or the environment
file (option B) **before** you restart onto the new version, or the server
exits 1 at startup and the feed stays down until you do.

### Rolling back

Put back what you ran before. With Compose, put the previous tag back on the
`image:` line and run `docker compose up -d server`; Compose pulls a published
tag again if it is no longer on the host. With systemd, reinstall the previous
binary and run `sudo systemctl restart vehicle-positions`.

That is the whole rollback only if the new version added no migration.
Migrations are not rolled back, so after one the previous version does not
start on the upgraded database: it logs `could not run migrations` with
`no migration found for version N` and exits, and Compose
(`restart: unless-stopped`) or systemd (`Restart=on-failure`) restarts it into
the same error. Rolling back across
a migration means restoring the backup you took before the upgrade
(section 6.4), then starting the previous version on it. Everything written
since the upgrade, such as positions, trips and account changes, is lost with
that restore.

## 11. Connecting the feed to OneBusAway

The feed is a standard GTFS Realtime `FeedMessage` containing
`VehiclePosition` entities, served as protobuf:

```
https://tracker.example.org/gtfs-rt/vehicle-positions
```

Use [Maglev](https://github.com/OneBusAway/maglev), the OneBusAway server
written in Go. It reads the feed as-is and shows the vehicles: put that URL in
the `vehicle-positions-url` of one of its `gtfs-rt-feeds`, as
[demo.md](demo.md#maglev) shows, with no changes to Maglev. Any other GTFS-RT
consumer that reads Vehicle Positions on their own works the same way (see the
README's [How This Connects to OneBusAway](../README.md#8-how-this-connects-to-onebusaway)).

The Java OneBusAway server (the application suite that onebusaway-docker runs,
as of 2.7.2) builds vehicle records only from a trip updates feed and uses a
vehicle position only to place the vehicle of a trip update. Pointed at the
positions feed alone, it loads the schedule and lists the running trips, but
`vehicles-for-agency` stays empty. Give it both feeds, as one realtime source:

```
https://tracker.example.org/gtfs-rt/trip-updates
https://tracker.example.org/gtfs-rt/vehicle-positions
```

With onebusaway-docker, set them on the `oba_app` service, with your agency id
from `agency.txt` and the timezone from that file:

```yaml
environment:
  - TZ=Africa/Nairobi
  - AGENCY_ID=YOUR_AGENCY
  - TRIP_UPDATES_URL=https://tracker.example.org/gtfs-rt/trip-updates
  - VEHICLE_POSITIONS_URL=https://tracker.example.org/gtfs-rt/vehicle-positions
  - REFRESH_INTERVAL=10
```

If you configure it with `GTFS_RT_FEEDS` instead, put both URLs in one object,
`[{"tripUpdatesUrl":"…/gtfs-rt/trip-updates","vehiclePositionsUrl":"…/gtfs-rt/vehicle-positions","agencyIds":["YOUR_AGENCY"]}]`:
two objects are two sources, and the one with positions alone shows nothing.

The trip updates feed has one `TripUpdate` per scheduled trip instance with a
measured delay. If several vehicles report the same trip ID, service date,
and start time, the last published vehicle keeps supplying the delay while
it has an eligible report. Otherwise the most recently received eligible report
wins. The delay measures where the vehicle is along the shape against the
timetable's time for that point.
The update carries the trip as the
positions feed describes it, the same `vehicle.id`, which is how the Java
server pairs the two, `delay` in seconds (positive late), and one
`stop_time_update` for the stop the vehicle is at or heading to, with the same
delay and an arrival `time`: the stop's time in the timetable plus the delay.
A stop between timepoints whose times `stop_times.txt` leaves blank gets the
time the server interpolates for it between the timed stops either side, so a
consumer always has a time, not a delay with nothing to add it to. The Java
server adds the delay to the timetable for the trip's later stops. A vehicle
whose delay is not known is left out rather than sent as on time, so the Java
server does not show it at that moment: a headway-based trip (`exact_times=0`), which has
no fixed timetable; a driver who gave only the route; a vehicle
off its route, not yet left its first stop or past its last; a vehicle the
server restored at startup, until its next report; every rider-reported trip;
and a vehicle more than 90 minutes early or late, which is on another run
than the one it names, most often because the phone sent another day's
`start_date`. Maglev reads the positions feed alone and needs none of this.

With `ARRIVAL_PREDICTIONS_ENABLED` on (off by default; see
[arrival-predictions.md](arrival-predictions.md), and measure it on your own
trips first), each `TripUpdate` has one `stop_time_update` for each stop from
the one the vehicle is at or heading to through the last of its trip, each
with the arrival `delay` and `time` predicted for that stop. The trip's
`delay` stays the one measured. A vehicle that has not reported for a while
is sent with no arrival ahead of it in the past: one the clock has passed is
sent as now, and the ones after it a second apart, until the vehicle reports
again or drops out of the feed. Maglev uses these once it is given the trip
updates feed too, as the `trip-updates-url` beside the `vehicle-positions-url`
of the same entry in `gtfs-rt-feeds`: it then shows each stop at its own
update's time. The Java server takes each update's delay as the trip's from
that stop on, so it should show the same times; that is read from its code,
not tried. The feed grows with it: for 200 vehicles, about 15 KB with one
update each and about 135 KB with 30 stops ahead of each.

**Rider notices** go out in a third feed, GTFS Realtime Service Alerts:

```
https://tracker.example.org/gtfs-rt/service-alerts
```

In Maglev, add it to the same entry of `gtfs-rt-feeds` as
`service-alerts-url`. Maglev then lists a notice among the `situations` of
the arrivals at the stops it covers and of the trips of its routes, as
[demo.md](demo.md#maglev) shows. onebusaway-docker's README names the setting
for the Java server, `ALERTS_URL`, or `alertsUrl` in a `GTFS_RT_FEEDS` object;
that pairing was not run here.

The feed has one `Alert` for each notice that has not ended, under the id
`notice-<number>`, which stays the same when the notice is changed. A notice
that starts later is in the feed already, with its start, so a consumer can
show it ahead of time. Each alert carries the notice's `effect` and `cause`,
its header, description and link as written, tagged with the `agency_lang`
of `agency.txt` when it gives one, and one `active_period`: the start, and
the end unless the notice runs until further notice. `informed_entity` says what
it covers: a `route_id`, a `stop_id`, or both for one route at one stop, and
the `agency_id` of each agency for the whole network.

A stop for every route is sent with the `agency_id` of the routes that call
there, because Maglev drops an alert that names only stops when its feed
entry lists `agency-ids`. If `agency.txt` gives your one agency no
`agency_id`, the stop goes alone and the network is sent as every route. With
such a schedule, give the alerts feed an entry of its own in Maglev, without
`agency-ids`, so that a notice for a stop is kept.

A notice whose routes and stops are all missing from the schedule loaded now
is held back, since no app could place it, and **Rider notices** says so in
its row. It goes out again when a schedule that has them is loaded.

If you set `FEED_AUTH_ENABLED=true`, every consumer must send its key in an
`X-API-Key` header, OneBusAway included, on every feed; onebusaway-docker sends
it with `FEED_API_KEY=X-API-Key` and `FEED_API_VALUE` set to the key. Configure
that header on the consumer
before you turn the flag on; a consumer that cannot send custom request headers
cannot read an authenticated feed, so leave feed auth off for it. To check by
hand, add `-H "X-API-Key: $KEY"` to the `curl` commands below.

Two query parameters help when you are checking the feed by hand:

```bash
# Human-readable JSON instead of protobuf — for eyeballing, not for OBA.
curl 'https://tracker.example.org/gtfs-rt/vehicle-positions?format=json' | jq .

# Pick one half of the feed: driver, rider, or all (the default).
curl 'https://tracker.example.org/gtfs-rt/vehicle-positions?format=json&source=driver' | jq '.entity | length'
```

`source` accepts exactly `driver`, `rider` and `all`; anything else returns
`400 {"error":"invalid source"}`. With rider mode off, `driver` and `all` are
identical. Rider-derived entities are always distinguishable: their id is
`rider:<trip_id>:<start_date>` and their vehicle label is `Rider-reported`, so
you can feed OBA `?source=driver` if you want agency-reported positions only.

A driver-reported entity's id and `vehicle.id` are the `vehicle_id` the app
reported — the vehicle the driver picked, which you created in the admin UI —
and its `trip.trip_id` and `trip.route_id` are whatever the app sent with the
fix. For OBA to match them to your schedule, those must be the ids from the
same GTFS static feed OBA is using. The driver app takes them from this
server's schedule, so point `GTFS_STATIC_URL` at that same feed.

## 12. Distributing the Android app

The driver app lives in [`android/`](../android/) and takes the server URL on
its **login screen**, stored per device. One APK therefore works for every
agency and every server — there is nothing to rebuild per deployment.
You can still build your server's address in, or set it without a rebuild
(section 13).

**Version skew:** this app sends `route_id` and `start_date` on every location
report, so it requires a server built from this repository at or after the
commit that added those fields to `POST /api/v1/locations`. Against an older
server, every location report is rejected with `400` as an unknown field: the
app logs the failure and drops the report, but the driver sees no problem
line under the status card, since the app has no way to tell a rejected report
from a slow one. Upgrade the server before distributing this APK.

### 12.1 Build a release APK

```bash
cd android
./gradlew :app:assembleRelease
ls app/build/outputs/apk/release/app-release-unsigned.apk
```

JDK 17 is what CI uses (`.github/workflows/android.yml`), and the Gradle build
targets Java 17, so build with a JDK 17 toolchain. Without a keystore the output
is **unsigned**: `android/app/build/outputs/apk/release/app-release-unsigned.apk`.
Android will not install an unsigned APK; sign it by hand (12.3), or let Gradle
or CI sign it (12.4).

Every CI run (on `main` and on pull requests) also uploads that unsigned APK
(built with `versionCode = 1` and `versionName = ci-<run_number>` for testing) as the
`app-release-unsigned` artifact of the **Android CI** workflow run, so you can
download a build without a local toolchain and sign it yourself.

The APK is about 21 MB, nearly all of it the map library. The street map is not
in it: each phone downloads your map file (section 12.6). The release build
carries that library for ARM phones only (`arm64-v8a` and `armeabi-v7a`), which
halves the download; it will not install on an x86 emulator, where the debug
build is the one to use. The map needs OpenGL ES 3.0. On a phone without it the
app works as before, with no map on the Tracking screen.

### 12.2 Create a signing key

Do this once, and keep the keystore forever: an update can only install over an
existing app if it is signed with the *same* key. Lose it and every driver has
to uninstall and reinstall.

```bash
keytool -genkeypair -v \
  -keystore ~/vehicle-tracker-release.jks \
  -alias vehicle-tracker \
  -keyalg RSA -keysize 4096 -validity 10000
```

Back the `.jks` file up somewhere separate from the build machine, and treat the
passwords like the server's `JWT_SECRET`.

### 12.3 Sign the APK

`zipalign` and `apksigner` ship with the Android SDK build-tools (adjust the
version to match what you have installed under `$ANDROID_HOME/build-tools/`):

```bash
export BT="$ANDROID_HOME/build-tools/36.0.0"

"$BT/zipalign" -p -f 4 \
  app/build/outputs/apk/release/app-release-unsigned.apk \
  app-release-aligned.apk

"$BT/apksigner" sign \
  --ks ~/vehicle-tracker-release.jks \
  --ks-key-alias vehicle-tracker \
  --out app-release.apk \
  app-release-aligned.apk

"$BT/apksigner" verify --print-certs app-release.apk
```

Align before signing, not after: rewriting the archive afterwards invalidates
the signature.

### 12.4 Or let Gradle, or CI, sign it

`android/app/build.gradle.kts` signs the release build when it is given a
keystore through four environment variables, and builds it unsigned otherwise:

```bash
export ANDROID_KEYSTORE=~/vehicle-tracker-release.jks
export ANDROID_KEYSTORE_PASSWORD=...
export ANDROID_KEY_ALIAS=vehicle-tracker
export ANDROID_KEY_PASSWORD=...
./gradlew :app:assembleRelease -PversionCode=12 -PversionName=1.2.0
```

That writes a signed `app-release.apk`. Never commit the keystore or its
passwords — pass them through the environment or a secrets store. Verify the
result with `apksigner verify --print-certs` before you hand the APK out.

**Publishing from CI.** In your fork or copy of the repository, add four
repository secrets (**Settings → Secrets and variables → Actions**):
`ANDROID_KEYSTORE_BASE64` (the output of `base64 -i vehicle-tracker-release.jks`),
`ANDROID_KEYSTORE_PASSWORD`, `ANDROID_KEY_ALIAS` and `ANDROID_KEY_PASSWORD`.
Then push a tag:

```bash
git tag android-v1.2.0
git push origin android-v1.2.0
```

The **Android release** workflow (`.github/workflows/android-release.yml`)
builds the APK signed with your key, versioned `1.2.0` with its `versionCode`
derived from the tag (`major * 10000 + minor * 100 + patch`, e.g. `10200`),
checks the signature, and attaches `vehicle-tracker-1.2.0.apk` to a GitHub
Release named after the tag, with `vehicle-tracker-1.2.0.aab` beside it for
Google Play. Release tags must be `android-v0.1.0` or higher
(`versionCode >= 100`) so release builds strictly outrank CI test artifacts
(`versionCode = 1`). To build your server's address into it
(section 13.2), add a repository variable (the **Variables** tab beside the
secrets) named `DEFAULT_SERVER_URL`, such as `https://tracker.example.org`.
Without it, Sign in starts empty.
Prerelease tags (e.g. `1.2.0-rc1`) strip the suffix and share the same code;
bump the patch for each prerelease you hand out.

**For Google Play.** Play takes an app bundle instead of an APK.
`./gradlew :app:bundleRelease`, with the same variables and version flags as
above, writes a signed `app/build/outputs/bundle/release/app-release.aab`. A
bundle can't be installed on a phone, so hand drivers the APK. Every phone gets
all of the app's languages, not only the phone's own, so that the app's language
list works.

Play App Signing signs what Play installs with a key Google makes, unless you
give Play your own before a release reaches open testing or production. Android
installs an update only over a copy signed with the same key, so a phone with
your APK can't update to the Play build, or the other way round: the driver has
to uninstall first. If some drivers already have the APK, give Play your key. If
none do, you can let Google make it and hand out the universal APK the Play
Console signs with it.

### 12.5 Get it onto driver phones

Most agencies deploying this have no Play Store presence, so sideload:

- **Over USB**, for phones you control:

  ```bash
  adb install -r app-release.apk
  ```

  `-r` reinstalls over an existing copy, keeping the driver's stored login.

- **From a download link**, for phones you do not: host the APK on your own
  HTTPS site (`https://tracker.example.org` is fine if you can serve a static
  file from nginx) and send drivers the link. On Android 8 and newer, the phone
  will prompt to allow the *downloading app* — Chrome, or the file manager — to
  install unknown apps; the driver grants it once under
  **Settings → Apps → Special app access → Install unknown apps**.

Give every build you hand out a higher `versionCode`: pass
`-PversionCode=<n>` (and `-PversionName=<x.y.z>`) to Gradle, or put the same
keys in `~/.gradle/gradle.properties`; without them it is `1`. The release
workflow derives `versionCode` from the tag (`major * 10000 + minor * 100 + patch`),
guaranteeing that each new release tag gets a higher code than earlier releases.
CI test artifacts use `versionCode = 1` (with `versionName = ci-<run_number>` for
identification). Android refuses to install an APK whose `versionCode` is lower
than the installed one, and identical codes make it impossible to tell which
build a driver is running when you are debugging a report from the field.

Then tell drivers three things: the server URL, their email, and their password.
Section 13 covers giving them the server URL without typing it.
The app's [smoke-test walkthrough](android-smoke-test.md) is a useful script for
verifying a new build end to end before you distribute it.

### 12.6 Offline street map

The Tracking screen can draw the trip over a street map that works with no
signal: the app downloads one map file of your service area and reads it from
the phone. Without one it draws the route on a plain background. You host the
file; the server only tells the app where it is (`MAP_PMTILES_URL`, section 3).
The admin website draws the same file on its Live map and its trip pages.

**Make the file.** Cut your area out of a [Protomaps](https://protomaps.com)
daily build with the [`pmtiles`](https://github.com/protomaps/go-pmtiles) tool:

```bash
pmtiles extract https://build.protomaps.com/<YYYYMMDD>.pmtiles agency.pmtiles \
  --bbox=<west>,<south>,<east>,<north> --maxzoom=15
```

Builds are listed at [maps.protomaps.com/builds](https://maps.protomaps.com/builds)
and each is kept for about a week. It has to be a Protomaps build: the app's
style is made for its layers, and any other file draws a blank map. In October
2026 a city like Seattle came to about 22 MB and all of King County Metro's
service area to 93 MB. `--maxzoom=14` makes the file about 60% smaller, with a
little less detail when fully zoomed in: worth it when drivers use mobile data.

**Host it.** Any HTTPS host that serves a static file works: your own web
server, object storage, a release asset. It has to send an `ETag` or
`Last-Modified` header and answer byte-range requests, as common hosts do; then
a download cut off part-way carries on where it stopped. Set `MAP_PMTILES_URL`
to the file's URL and restart the server.

For the admin website the host also has to let a web page on another address
read the file, and read its `ETag`. It has to answer with two more headers:
`Access-Control-Allow-Origin`, naming the admin website's address or `*`, and
`Access-Control-Expose-Headers: ETag`. Phones need neither, so a host that has
served them well can still lack them. On object storage it is the bucket's CORS
setting: allow `GET` and the `Range` request header there, and expose the
`ETag` response header.

Without the first header the page cannot read the file, and the map draws
OpenStreetMap's tiles. Without the second, or when the `ETag` is a weak one
(it starts with `W/`), the map is drawn from your file but the browser keeps
none of it between visits: every visit reads the file's pieces again, and the
browser's console says so.

**What phones do.** Once the driver has signed in, the app downloads the file
in the background, on any connection, and shows "Downloading map" on the
Tracking screen until it is done. It needs the file's size plus 50 MB free, and
says so when the phone is too full. It also says so when the URL is plain
`http`, which phones refuse, or what it serves is not a whole PMTiles vector
file. Phones try a corrected URL the next time the app comes to the front, and
a corrected file at the same URL within a day. Once a day it asks your host
whether the file has changed. To update the map, replace the file at the same
URL: within a day phones fetch the new version quietly and show it the next
time the Tracking screen opens. To drop the map, unset `MAP_PMTILES_URL`:
within a day phones learn it is gone, the Tracking screen goes back to the
plain background the next time it opens, and the file is deleted the next
time the app starts. A Tracking screen that is open at the time keeps what it
shows until then.

**What the admin website does.** With `MAP_PMTILES_URL` set, the Live map and
a trip's page read the file straight from your host, a piece at a time as the
map is moved, and draw it in the light or the dark theme. Nothing is asked of
openstreetmap.org. When the page can read your host's `ETag` (see "Host it")
and the admin website is on `https`, the browser keeps the pieces it has read, and a second visit asks your
host only for the file's first 16 KB, which say whether the file has changed;
replace the file at the same URL and the next page load reads the new one. If the page cannot read the file (it is not there, the host does not send
`Access-Control-Allow-Origin`, it is not a PMTiles vector file, or the host has not answered
in four seconds), the map draws OpenStreetMap's tiles as it does with no map
file, and the browser's console says why. Names are drawn with the browser's
own fonts: the English name where OpenStreetMap has one, or else the local
name in whatever script it is written.

In the app's Settings, **Offline map** shows where the file stands on that
phone: its size, the day it was fetched and when the app last asked about it.
A driver can get it again from there, or delete it to make room; a deleted map
stays off that phone, through the daily checks, until the driver gets it
again.

Street names are drawn in Latin letters only: the English name where
OpenStreetMap has one, or else the local name when it is written in Latin
letters. A place named only in another script, such as Devanagari, has no label
for now.

## 13. Setting the server address on drivers' phones

Out of the box, each driver types the server address on the sign-in screen,
and a typo gives a confusing error. Both apps can get the address three other
ways.

When the sign-in screen opens, it uses the first of these that is set:

1. the address your device management sets (section 13.1), and the driver
   can't change it;
2. the address this phone last signed in to;
3. the address built into the app (section 13.2);
4. nothing, so the driver types it.

A setup link (section 13.3) doesn't add to this list: it fills in the field,
and the address is saved only once a sign-in to it succeeds.

An address from device management, the built-in default or a setup link must
be one the app would accept if the driver typed it:

- on iPhones, `https://`, or plain `http://` only for `localhost`, `127.0.0.1`
  or a `.local` host;
- on Android, `https://`. Plain `http://` works only in a debug build, and only
  to `10.0.2.2`, `localhost` or `127.0.0.1`, the hosts its debug network
  config allows. A release build sends nothing over plain `http://`.

It also must not carry user info: `https://tracker.example.org@evil.example`
goes to `evil.example`, so the app ignores it. An address that breaks either
rule is ignored, as if it weren't set. A typed address is held only to the
first rule. Write these addresses in full: on Android a typed address with no
scheme gets `https://` added, but one from these three sources doesn't.

A new address applies at the **next sign-in**. A phone that is signed in keeps
reporting to the server it signed in to, because its sign-in and its trip belong
to that server. To move a signed-in phone, the driver ends any trip, signs out
(**Sign out**, behind the account button at the top right of the vehicle, route and
run steps) and signs in again.

### 13.1 Device management (MDM)

If your iPhones are managed and the app is installed through your device
management, set the app's managed configuration (AppConfig) to:

```xml
<dict>
  <key>server_url</key>
  <string>https://tracker.example.org</string>
</dict>
```

The app reads `server_url` from `com.apple.configuration.managed` when it
starts and each time it comes to the front. The sign-in screen shows the
address greyed out, with "Set by your agency." If the value isn't an address
the app accepts, the app ignores it, and the field stays open with "Your
agency's server setting is not a valid address, so type it here."

On Android, your EMM sets it as the app's managed configuration, which Android
applies only on a phone or work profile the EMM manages. The app declares one
key, `server_url`, a string, so the EMM's console offers it as **Server
address**. The sign-in screen reads it each time it opens, and again if your
EMM changes it while that screen is showing. It shows the address as the
**Server** line with no **Change**, and "Set by your agency." under it. A value
the app doesn't accept is ignored, and "Your agency's server setting is not a
valid address, so type it here." shows under the server field. On a phone that
has signed in before, the field shows once the driver taps **Change**.

### 13.2 Build the address into the app

If you build the app yourself, you can build the address in, and the field
starts filled in. Drivers can still change it. It must be an `https://`
address: anything else **fails the build**. It is empty in this repository,
which means no address is built in.

For the iPhone app, set `DEFAULT_SERVER_URL`. Add it to the `xcodebuild`
command you build or archive with:

```bash
xcodebuild ... DEFAULT_SERVER_URL=https://tracker.example.org
```

or set it in `Agency.local.xcconfig` (section 14.1) and run `xcodegen
generate`. Anything but `https://` fails with "DEFAULT_SERVER_URL must
be an https:// address, or empty for no default". To check a build, `plutil
-extract OBADefaultServerURL raw VehicleTracker.app/Info.plist` prints the
address it carries.

For the Android app, pass `defaultServerUrl` to Gradle:

```bash
cd android
./gradlew :app:assembleRelease -PdefaultServerUrl=https://tracker.example.org
```

Anything but `https://` fails with "defaultServerUrl must be an https://
address, or empty for no default". To check an APK, `aapt2 dump resources`
from the build-tools shows the address it carries:

```bash
"$BT/aapt2" dump resources app-release.apk | grep -A1 default_server_url
```

### 13.3 A setup link or QR code

The admin site's **Driver setup** page makes the link and its QR code for you.
It fills in your server's address from the address you opened the page at,
which behind the nginx site in section 7 comes out as `https://` once
`TRUST_PROXY_HEADERS=true` is set (section 7.3). Change it there if drivers'
phones reach the server at another address. **Print the sheet** prints one
A5 page, which A4 and Letter both hold, that takes a new driver through
installing the app, scanning the code and signing in. On the **Drivers and
users** page, **Setup sheet** on an active driver's row prints the same sheet
with that driver's name and email on it. Neither sheet has a password on it, and the link holds only the server,
because that is all the apps take from a link.

A setup link looks like this:

```
obavehicletracker://setup?server=https%3A%2F%2Ftracker.example.org
```

The `server` value is your address, percent-encoded. Without the admin site,
this makes the link for yours, and any QR code generator turns it into a code:

```bash
python3 -c 'import sys, urllib.parse; print("obavehicletracker://setup?server=" + urllib.parse.quote(sys.argv[1], safe=""))' https://tracker.example.org
```

The iPhone Camera app opens the link, and iOS may first ask whether to open
OBA Vehicle Tracker. On Android, a
QR scanner such as Google Lens opens it, and if another app also takes these
links, Android asks which one to use. When a driver opens the link, the app
asks **"Use tracker.example.org?"** with "Only continue if your agency sent you
this link." **Use this server** fills in the field on the sign-in screen, and
the driver then signs in as usual.

The link only fills in the field, and only after the driver agrees: it never
signs in and never sends anything. The address isn't saved until a sign-in to
it succeeds, so leaving the sign-in screen without signing in forgets it. That
matters after a driver deletes and reinstalls the iPhone app: iOS keeps the old
sign-in, and a saved address would have paired it with the link's server.
Anyone can send a driver a link, and one that signed in to a look-alike server
would hand it the driver's password. The question names only the host, so the
driver reads where the app would go rather than a long address that hides it.

The app doesn't use the link, and says why, when:

- the phone is signed in: "This phone is signed in to tracker.example.org. The
  link was not used." On Android this also covers a phone that still holds a
  sign-in that has run out, or has a trip stored, even one waiting on **Resume
  your trip?** with no sign-in at all: both belong to the server they came
  from. A phone restored from a backup keeps its trip, and the server the trip
  is on, but not its sign-in, so it names that server too. A trip started by
  an older version of the app has no server stored, so after a restore the app
  says "This phone has a trip open. The link was not used.";
- your device management sets the address: "Your agency sets the server on
  this phone.";
- the link has no address the app accepts: "This link does not contain a
  server address the app can use."

### 13.4 What these cost

- **Chat apps:** some chat and email apps don't turn an `obavehicletracker://`
  link into one you can tap. A QR code or device management works everywhere.
- **The next sign-in:** a changed address doesn't move a phone that is signed in
  (see above).
- **Another app can claim the link:** any app can register the
  `obavehicletracker` scheme, and the phone then picks which one opens the link,
  or on Android may ask the driver. The link carries only your public server
  address, so the worst case is a missed setup, not a leak.
## 14. Distributing the iOS app

The iOS driver app lives in [`ios/VehicleTracker`](../ios/VehicleTracker/) and,
like the Android one, takes the server URL on its login screen, so one build
serves any server (section 13 sets or builds in the address for drivers).
Unlike Android there is no sideloading: every copy on a
driver's iPhone has to be signed by an Apple Developer team, which means the
agency needs its own team (the Apple Developer Program, or Apple Developer
Enterprise Program for in-house apps), a Mac with Xcode 27 and
`brew install xcodegen`.

### 14.1 Make it your app

The team, bundle identifier, app name and CarPlay switch are build settings in
`ios/VehicleTracker/Config/Agency.xcconfig`. Do not edit that file: create
`ios/VehicleTracker/Config/Agency.local.xcconfig` beside it with your values.
It is git-ignored, so updates and `xcodegen generate` never overwrite it.

```
DEVELOPMENT_TEAM = ABCDE12345
PRODUCT_BUNDLE_IDENTIFIER = org.example.transit.tracker
APP_DISPLAY_NAME = Example Transit Tracker
CARPLAY_ENABLED = NO
DEFAULT_SERVER_URL = https:/$()/tracker.example.org
```

- `DEVELOPMENT_TEAM` is your team ID, under **Membership** on
  developer.apple.com.
- `PRODUCT_BUNDLE_IDENTIFIER` must be unique to your team; register it as an
  App ID (Certificates, Identifiers & Profiles) if Xcode does not do it for
  you.
- `CARPLAY_ENABLED = YES` signs the app with Apple's CarPlay navigation
  entitlement, which Apple grants per team on request
  (developer.apple.com/carplay). Without the grant, signing a device build or
  an archive fails; set it to `NO` and the app builds without CarPlay, with the
  phone app unchanged. The CarPlay screens are covered in
  [`docs/ios-smoke-test.md`](ios-smoke-test.md).
- `DEFAULT_SERVER_URL` is optional: the address built into the app
  (section 13.2). In an xcconfig file `//` starts a comment, so write it as
  `/$()/`, as above. Leave it out for no built-in address.
- `MARKETING_VERSION` and `CURRENT_PROJECT_VERSION` can be set in the same
  file. App Store Connect needs `CURRENT_PROJECT_VERSION` to go up for every
  upload.

Then generate the project:

```bash
cd ios/VehicleTracker
xcodegen generate
open VehicleTracker.xcodeproj
```

### 14.2 Build and upload

In Xcode choose **Any iOS Device** as the destination, then **Product →
Archive**. When it finishes the Organizer opens; **Distribute App** offers the
routes below. From the command line the archive is:

```bash
xcodebuild archive -project VehicleTracker.xcodeproj -scheme VehicleTracker \
  -configuration Release -destination 'generic/platform=iOS' \
  -archivePath build/VehicleTracker.xcarchive
```

followed by `xcodebuild -exportArchive -archivePath build/VehicleTracker.xcarchive
-exportOptionsPlist ExportOptions.plist -exportPath build/` with an
`ExportOptions.plist` whose `method` is `app-store-connect`, `release-testing`
(ad hoc) or `enterprise`.

### 14.3 Get it onto driver phones

- **TestFlight** (App Store Connect): upload the archive, add drivers as
  internal or external testers, and they install it from the TestFlight app.
  Builds expire after 90 days, so this suits pilots more than a fleet.
- **Apple Business Manager, Custom App**: submit the app for App Store review
  as a custom app available only to your organization's Apple Business Manager
  account, then assign it to managed iPhones through your MDM. This is the
  usual route for a fleet of agency-owned phones.
- **Unlisted App Store app**: an App Store app reachable only by its link, for
  drivers' own phones.
- **Ad hoc**: sign for up to 100 registered devices per device type and install
  from Xcode, Apple Configurator or your MDM. Suitable for testing on a few
  phones.
- **Enterprise**: with an Apple Developer Enterprise Program membership, sign
  for in-house distribution to your own employees through your MDM.

Whichever you use, tell drivers to answer the location prompt, shown when
their first trip starts, with **Allow While Using App** and to leave **Precise
Location** on. That is all the app needs to keep reporting with the screen off:
it holds a background location session for the length of the trip. Without
precise location every fix is too coarse to report. Leave **Background App
Refresh** on for the app too (Settings → General → Background App Refresh; Low
Power Mode pauses it). Reports a phone keeps while it has no connection are
sent once the connection is back: with the next report that gets through, as
the trip ends, or when the app is next opened. With Background App Refresh on,
iOS may also start the app in the background to send them, at a time iOS picks
that can be hours later. A driver who needs them sent sooner should open the
app once back in coverage.

## 15. Languages on drivers' phones

Both driver apps are in English and in every language listed in
[`translations/status.csv`](translations/status.csv). Each language but English
is a `draft` there until someone fluent has read all of it; then it is
`reviewed`, with the reviewer's name and the date. Drivers act on this text
while driving, so have a draft checked before your drivers use it.

**Which language a phone shows.** Each app shows the first of the phone's
languages that it has, and English when it has none of them. A phone set to
Spanish therefore shows the Spanish draft without anyone choosing it. A driver
can set the app alone to another language:

- **Android:** the **Language** row on the first welcome screen, which a driver
  sees once after their first sign-in on the phone, and at the top of **Help**.
  On Android 13 and newer it lists the app's languages and sets the app to the
  one picked. On Android 8 to 12 the app can only follow the phone, so the row
  opens the phone's language settings.
- **iPhone:** the **Language** row on the first welcome screen and at the top
  of **Help** opens the app's page in the Settings app, under **Apps**, whose
  **Language** row sets the app to another language.

**Checking a draft.** For each language your drivers' phones are set to, have
fluent staff check the draft before those drivers use the app. Until then, set
the app to English on those phones; on Android 8 to 12 that means the whole
phone. The [translators' guide](translations/README.md#translating-in-a-spreadsheet)
has the details:

1. Write the language's sheet: one CSV file with each string's English, a note
   on where it shows, and the draft in the `current` column. On a Mac with
   Xcode, export the iOS strings first (step 1 there), then from the
   repository's root run:

   ```bash
   go run ./cmd/l10n export -xliff /tmp/l10n/es.xcloc es
   ```

   `es` is Spanish. Use your own language's tag in both places, and the same
   tag for `-exportLanguage` in the Xcode export, which the guide shows for
   Hindi (`hi`): Xcode names the folder after it, so a different tag there
   means a path that isn't found here.

   Without `-xliff`, `es.csv` has the Android strings alone. That covers an
   Android fleet, but the language can be marked `reviewed` only once both
   apps' strings have been read.
2. The reviewer reads the sheet with a test phone set to the language beside
   them, since the sheet has no screenshots yet. A string that is right is
   copied from `current` into `translation`, which marks it read; one that is
   wrong gets the correction there.
3. Import the sheet and run the check (step 4 there), and build your apps from
   the result (sections 12 and 14) to give your drivers the corrections. Mark
   the language `reviewed` in `status.csv` and send it all as a pull request,
   so every agency gets the checked language.
