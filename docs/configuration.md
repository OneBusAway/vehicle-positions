# Configuration reference

Every environment variable the server reads, what it defaults to, and what
happens when it is set wrong. This is the complete list, and two tests check it
against the source: `TestConfigDoc_AllVariablesDocumented` fails the build if a
variable is added to the code without a row here, and
`TestConfigDoc_NoStaleVariables` fails it if a row here names a variable
nothing reads any more.

## How values are read

The server is configured entirely through the process environment. There is no
configuration file and no command-line flags.

**Everything is read once, at startup.** Changing a variable requires a restart;
nothing here is re-read per request.

**An empty value means unset.** `PORT=""` is the same as not setting `PORT` at
all — the default applies.

**Durations** use Go's [`time.ParseDuration`](https://pkg.go.dev/time#ParseDuration)
syntax: `30s`, `5m`, `24h`, `2160h`. There is no day or week unit; 90 days is
`2160h`.

**Booleans** use Go's [`strconv.ParseBool`](https://pkg.go.dev/strconv#ParseBool),
which accepts `1`, `t`, `T`, `TRUE`, `true`, `True`, `0`, `f`, `F`, `FALSE`,
`false`, `False` — **and nothing else**. `yes`, `no`, `on` and `off` are *not*
booleans here: they fail to parse, and a value that fails to parse falls back to
the default. `ADMIN_UI_ENABLED=no` therefore leaves the admin UI **on**. Use
`false`.

A bad value fails in one of three ways, noted per variable below:

| Failure mode | What happens |
|---|---|
| Warn and default | The value is ignored, the default is used, and a `WARN` line naming the key and the value is logged. Most variables behave this way. |
| Refuse to start | The server logs an `ERROR` and exits with status 1. |
| Panic | The process crashes with a stack trace. Only `STALENESS_THRESHOLD` does this. |

### Under Docker Compose

[`docker-compose.yml`](../docker-compose.yml) passes only the variables listed
in its `environment:` block into the container — today `PORT`, `DATABASE_URL`,
`STALENESS_THRESHOLD`, `JWT_SECRET`, `GTFS_STATIC_URL` and `RIDER_MODE_ENABLED`.
Exporting any other variable in your shell has **no effect** on a Compose-run
server; add it to that block (or an `env_file`) instead. Compose itself refuses
every command without `JWT_SECRET` and `GTFS_STATIC_URL` — even ones that only
touch the database, like `docker compose up -d db` — so keep both in a `.env`
file next to `docker-compose.yml`. The 32-byte minimum is the server's own
check. The image carries no GTFS file, so under Compose `GTFS_STATIC_URL` must
be a URL the container can download.

## Core server

| Variable | Default | Status | Purpose |
|---|---|---|---|
| `PORT` | `8080` | Optional | TCP port to listen on. The server binds `:$PORT`. |
| `DATABASE_URL` | `postgres://postgres:postgres@localhost:5432/vehicle_positions?sslmode=disable` | Recommended in production | PostgreSQL connection URL, used for both the connection pool and the migrations run at startup. It starts with `postgres://` or `postgresql://`, with any special character in the user name and password percent-encoded, and any `@` after the host (`%40`). Any other value, a database that cannot be reached, or a migration that fails, **refuses to start**. |
| `DB_POOL_MAX_CONNS` | `max(4, CPU count)` | Optional | Maximum number of PostgreSQL connections in the pool. Defaults to pgxpool's default, which is the greater of 4 or the host CPU count. Must be positive; unparseable or non-positive values warn and default. If set smaller than `DB_POOL_MIN_CONNS`, both fall back to their defaults with a warning. Setting below 4 logs a startup warning because concurrent Analytics reads (up to 2) can hold every connection in the pool, delaying location reports. |
| `DB_POOL_MIN_CONNS` | `0` | Optional | Minimum number of connections kept open in the pool. Defaults to 0. Must be positive when set; unparseable or non-positive values warn and default. If set greater than `DB_POOL_MAX_CONNS`, pool sizing falls back to defaults with a warning. |
| `DB_POOL_ACQUIRE_TIMEOUT` | `0s` (unbounded) | Optional | Maximum time to wait for a connection from the pool before returning `context.DeadlineExceeded`. A value of `0s` (or unset) waits on the request context. Unparseable or negative durations warn and default to `0s`. |
| `DB_STATEMENT_TIMEOUT` | `0s` (off) | Optional | PostgreSQL `statement_timeout` applied to every pooled connection via session parameters, preventing stuck queries from starving the pool. Applies to background retention sweeps (such as ride point pruning) as well as API requests; keep it long enough for normal retention passes to finish without rolling back. Migrations run on their own connection and are unaffected. A value of `0s` leaves the database server default. Unparseable, negative, or values exceeding PostgreSQL's maximum (2147483647 ms) warn and default to `0s`. |
| `JWT_SECRET` | — | **Required** | HMAC-SHA256 signing key for driver, admin and rider tokens. The server **refuses to start** when it is unset or shorter than 32 bytes. |
| `ACCESS_TOKEN_TTL` | `15m` | Optional | How long an API access token stays valid. Clients renew with `POST /api/v1/auth/refresh` before it elapses; the value is returned as `expires_in` on login and refresh. Both driver apps refresh, and so does the simulator. App builds from before [#205](https://github.com/OneBusAway/vehicle-positions/pull/205) (Android) and [#210](https://github.com/OneBusAway/vehicle-positions/pull/210) (iOS) cannot: they stop reporting 15 minutes after the driver signs in, until the driver signs in again. Update the apps first, or set it to `24h` until they are. Unparseable: warn and default. **A non-positive value refuses to start** — it would issue tokens that are already expired. Does not affect the admin UI's browser session, which is fixed at 24 hours. |
| `REFRESH_TOKEN_TTL` | `168h` | Optional | How long a refresh token stays valid (7 days). Each refresh consumes the token presented and issues a replacement with a fresh window. Unparseable: warn and default. **A value not longer than `ACCESS_TOKEN_TTL` refuses to start** — a refresh token that expires first has nothing to renew. |
| `REFRESH_TOKEN_PRUNE_INTERVAL` | `1h` | Optional | How often expired rows are deleted from `refresh_tokens` and `revoked_tokens`; the first pass runs one interval after startup. Unlike `LOCATION_RETENTION_PERIOD` this is on by default: a token past its `expires_at` is already rejected by `POST /api/v1/auth/refresh`, so deleting it removes nothing a client or operator can use. Consumed tokens are kept until they expire, so a replayed one is still logged as reuse. A logout's row in `revoked_tokens` is deleted an hour after its token expired: from then the token is refused whether or not it was revoked. There is no separate retention setting — each token's lifetime already decides when its row expires. Unparseable: warn and default. A value that parses to zero or a negative duration logs an `ERROR` and leaves pruning **off**; the server still starts. |
| `STALENESS_THRESHOLD` | `5m` | Optional | How long a vehicle stays in the GTFS-RT feed after its last report. Also the window used to seed the tracker from the database at startup, and what the admin UI calls a stale vehicle. Unparseable: warn and default. **A value that parses to zero or a negative duration panics** — the tracker rejects a non-positive window rather than dropping every vehicle. |
| `READ_TIMEOUT` | `15s` | Optional | `http.Server.ReadTimeout` — the deadline for reading an entire request, headers and body. Warn and default. |
| `WRITE_TIMEOUT` | `15s` | Optional | `http.Server.WriteTimeout` — the deadline for writing the response. Warn and default. |
| `IDLE_TIMEOUT` | `60s` | Optional | `http.Server.IdleTimeout` — how long a keep-alive connection may sit idle. Warn and default. |

`STALENESS_THRESHOLD` is not the same as the ±5 minute skew check applied to the
`timestamp` in a location report; that one is request validation and is not
configurable.

## GTFS schedule

Required. Drivers pick their route and run from the schedule, through the
driver catalog (`/api/v1/gtfs/...`), so the server does not start without one.
Rider mode, when on, verifies riders against the same schedule.

| Variable | Default | Status | Purpose |
|---|---|---|---|
| `GTFS_STATIC_URL` | — | **Required** | GTFS static zip — an `http(s)://` URL or a local file path. The server **refuses to start** when it is unset, empty or only whitespace; that check runs before the database is opened, so it fails immediately. A feed that is set but cannot be downloaded or parsed at startup also **refuses to start**, after migrations have run, unless the database holds a copy of that same feed from an earlier start: the server then starts on the copy and logs a WARN. |
| `GTFS_STATIC_REFRESH` | `24h` | Optional | How often to check for a new schedule. An unchanged HTTP response keeps the loaded schedule. A failed refresh keeps the previous index and logs. After a start on the saved copy, the zip is asked for again every 5 minutes (or this often, if shorter) until it loads. Must be positive; zero, negative or unparseable warns and defaults. |

## Driver app map

Optional. The PMTiles file the driver app downloads for its offline street
map, hosted wherever the agency likes; the server never downloads it.
[Deployment §12.6](deployment.md#126-offline-street-map) covers making and
hosting one. Unset, the app draws the route on a plain background.

| Variable | Default | Status | Purpose |
|---|---|---|---|
| `MAP_PMTILES_URL` | unset | Optional | `http` or `https` URL of the PMTiles map file, handed as is to drivers at `GET /api/v1/map`, and to the admin website's Live map and trip pages, which draw it in place of OpenStreetMap's tiles. A browser reads it there, so its host has to send `Access-Control-Allow-Origin` ([deployment, 12.6](deployment.md#126-offline-street-map)). When it is unset, empty or only whitespace, `pmtiles_url` is `null`. A value that is not an `http` or `https` URL with a host, or that carries a username or password (the URL goes to every driver's phone), **refuses to start**; the check runs before the database is opened. Plain `http` starts with a `WARN`: Android blocks cleartext downloads in release builds, so use `https` in production. |

## Driver app privacy policy

Optional. A link in the driver apps' Settings to the agency's own privacy policy.

| Variable | Default | Status | Purpose |
|---|---|---|---|
| `PRIVACY_POLICY_URL` | unset | Optional | `https` URL of the agency's privacy policy, handed as is to drivers at `GET /api/v1/agency` for the app to open in the phone's browser. When it is unset, empty or only whitespace, `privacy_policy_url` is `null` and the app shows no link. A value that is not an `https` URL with a host, or that carries a username or password (the URL goes to every driver's phone), **refuses to start**; the check runs before the database is opened. |

## Admin UI and first-admin bootstrap

| Variable | Default | Status | Purpose |
|---|---|---|---|
| `ADMIN_UI_ENABLED` | `true` | Optional | Serve the admin web UI at `/admin`. Set to `false` to unregister those routes entirely — they then return 404. Unparseable: warn and default, so the UI stays on. |
| `ADMIN_BOOTSTRAP_EMAIL` | — | Recommended on a new deployment | Email address for the initial admin account. |
| `ADMIN_BOOTSTRAP_PASSWORD` | — | Recommended on a new deployment | Password for that account; minimum 8 characters. A shorter one **refuses to start**. |

Bootstrap runs only when **both** variables are set and non-empty, and only when
the `users` table holds zero admins — it is a no-op on every later boot, and
changing the values afterwards does not change an account that already exists.
Once an admin exists, both variables can be removed.

## Printed rider notices

A rider notice's page in the admin site prints a sheet for each stop it reaches,
with a QR code. The code goes to the notice's own link when it has one.

| Variable | Default | Status | Purpose |
|---|---|---|---|
| `RIDER_STOP_URL` | unset | Optional | The stop's page in the agency's rider app, as an `https` URL with `{stop_id}` where the stop's GTFS `stop_id` goes, such as `https://wayfinder.example.org/stops/1_{stop_id}` for OneBusAway Wayfinder, whose stop ids carry the agency's prefix. The code on a stop's sheet goes there when the notice has no link of its own. The ID is escaped for the part of the address it is in. When it is unset, empty or only whitespace, such a sheet has no code. A value that is not an `https` URL with a host and `{stop_id}`, or that carries a username or password (it is printed on paper), **refuses to start**; the check runs before the database is opened. |

## Dispatcher alerts

The thresholds behind the admin UI's **Alerts** page and
`GET /api/v1/admin/alerts`. All apply only to vehicles on an active trip.

| Variable | Default | Status | Purpose |
|---|---|---|---|
| `ALERT_QUIET_AFTER` | `3m` | Optional | How long a vehicle may go without a report before it shows as gone quiet. The default sits below `STALENESS_THRESHOLD`, so the alert comes before the vehicle drops out of the feed and off the live map. Must be positive; zero, negative or unparseable warns and defaults. |
| `ALERT_STOPPED_AFTER` | `10m` | Optional | How long a vehicle that is still reporting may stay within 50 m of where it is before it shows as not moving. Must be positive; zero, negative or unparseable warns and defaults. |
| `ALERT_OFF_ROUTE_DISTANCE` | `RIDER_MAX_SHAPE_DISTANCE` (`60`) | Optional | Metres from the trip's shape, beyond the fix's reported accuracy, at which a report counts as off route. The default is the distance at which the driver apps already show the driver as off route. A fix whose accuracy reaches across this distance counts neither way, so one poor fix neither raises the alert nor clears it. Trips with no shape in the GTFS feed, or a shape drawn through their stops, are never judged. Must be positive; zero, negative, `NaN`, `Inf` or unparseable warns and defaults. |
| `ALERT_OFF_ROUTE_AFTER` | `5m` | Optional | How long a vehicle's reports may stay off route, counted to its latest report, before it shows as off route. Going round a blocked street takes a minute or two. Reports count only once the vehicle has been near its route on that trip, so a trip started at a depot or a layover spot away from the route is not off route on the way there. Must be positive; zero, negative or unparseable warns and defaults. |
| `ALERT_NOT_STARTED_AFTER` | `5m` | Optional | How long after it was due to leave a block's next trip may go unstarted before the vehicle that ran the block's latest trip shows as not started. The default matches `REPORT_ON_TIME_LATE`: a trip that leaves later than that is late. Only a block a vehicle has run a trip on today counts, and only in a feed whose `trips.txt` gives a `block_id`; headway trips never do. Must be positive; zero, negative or unparseable warns and defaults. |
| `ALERT_BUNCHED_AFTER` | `3m` | Optional | How long a vehicle may run under 25% of the scheduled gap behind the vehicle ahead of it, counted over their reports, before it shows as bunched. A vehicle that closes up on one standing at a stop is passing it, and three minutes outlasts a stop. Only frequent service is judged, as **Analytics** measures gaps: trips run from `frequencies.txt`, and a timetable every 12 minutes or more often at the stop. Must be positive; zero, negative or unparseable warns and defaults. |

The server keeps what the alerts need in memory, from the reports it accepts.
After a restart it counts a quiet vehicle from the restart, and a vehicle that
is not moving from its first report since. A vehicle that was off route when the
server restarted shows as off route again only after it has come back near its
route and left it. A vehicle that was bunched shows as bunched again once it
has been found so over `ALERT_BUNCHED_AFTER` of reports since. The not-started
alert reads the trips started in the last day from the database instead, so a
restart does not reset it.

Each alert is also kept in the database, from when it was raised to when it
cleared, whether or not the webhook below is on, and the **Alerts** page lists
the cleared ones. An alert open when the server restarted keeps its record if
it shows again within a minute of the longest of `ALERT_QUIET_AFTER`,
`ALERT_STOPPED_AFTER`, `ALERT_OFF_ROUTE_AFTER` and `ALERT_BUNCHED_AFTER`, and is
otherwise recorded as cleared at the restart. `LOCATION_RETENTION_PERIOD` deletes the cleared ones
with the points they were worked out from.

### Alert webhook

Posts each alert when it is raised and again when it clears, to a chat service
or an endpoint of your own, so a dispatcher can follow the alerts on a phone
instead of keeping the **Alerts** page open.

| Variable | Default | Status | Purpose |
|---|---|---|---|
| `ALERT_WEBHOOK_URL` | unset | Optional | Where to post: a Slack or Google Chat incoming webhook URL, a Microsoft Teams Workflows webhook URL, or your own endpoint. Unset, empty or only whitespace leaves the webhook off. Anything but an `http` or `https` URL with a host **refuses to start**. A chat service's webhook URL works as its password, so the server logs only its host. |
| `ALERT_WEBHOOK_SECRET` | unset | Optional | Signs each post, for an endpoint of your own to check (see below). Unset sends posts unsigned. Never logged. |
| `ALERT_WEBHOOK_KINDS` | all kinds | Optional | Comma-separated list chosen from `quiet`, `not_moving`, `off_route`, `not_started`, and `bunched`. Surrounding spaces are ignored. An unknown or empty name **refuses to start** when the webhook is enabled. Leave the list unset or blank to post every kind. |
| `PUBLIC_URL` | unset | Optional | The address dispatchers open the admin site at, such as `https://tracker.example.org`. With it set, each alert post links to the trip's page, `/admin/trips/{id}` under this address. Anything but an `http` or `https` URL with a host and no username, password, query or fragment **refuses to start**, whether or not the webhook is on. |

The kind list limits which new alerts the webhook posts. Every kind still appears
on the **Alerts** page and in alert history. Existing delivery, retry, and clear
handling continue for alerts queued before a configuration change.

The server works the alerts out every 30 seconds, as often as the **Alerts**
page reloads, and posts one JSON body for each eligible alert raised and each
cleared since the last time. An alert that stays is not posted again, and one that
comes and goes between two checks is not posted at all. Each body is the one
alert:

```json
{"id":"2fa85f64-5717-4562-b3fc-2c963f66afa6","event":"raised","kind":"quiet","vehicle_id":"bus-7","vehicle_label":"Bus 7","route_id":"R1","route_short_name":"1","gtfs_trip_id":"T1","trip_id":42,"since":"2026-11-14T09:02:00Z","link":"https://tracker.example.org/admin/trips/42","text":"Bus 7 on route 1 has gone quiet: no report since 09:02. https://tracker.example.org/admin/trips/42"}
```

`id` is a unique, persistent UUID for the event that stays identical across delivery retries, allowing receiving systems to deduplicate repeated posts. `event` is `raised` or `cleared`, and `kind` is one of the alert kinds of
`GET /api/v1/admin/alerts`. For a `not_started` alert, the route and GTFS trip
are the trip not started, and `trip_id` and `link` are the vehicle's last trip.
For a `bunched` alert, `text` names the vehicle ahead and how far behind it the
vehicle was running when the alert was raised.
`route_short_name` is empty when the GTFS feed gives the route none, and `link`
is left out without `PUBLIC_URL`. `text` is one sentence, with the time in the
GTFS feed's timezone, for a chat service to show as it is, as Slack does.
Google Chat refuses any other field, so to a
`chat.googleapis.com` URL only `text` is sent. Microsoft Teams takes webhooks
through a Workflows flow, which has to be set to post the body's `text`. No
post names the driver or carries a position.

An admin can also press **Send test post** on the **Alerts** page to send a
single verification post outside the outbox. It carries `id` (a fresh UUID),
`event: "test"`, and `text: "Test post from the vehicle tracker"` (or only
`text` for `chat.googleapis.com`), and is signed like any other post when
`ALERT_WEBHOOK_SECRET` is set. Consumers that filter on `event` should tolerate
`"test"`.

With `ALERT_WEBHOOK_SECRET` set, each post carries `X-Alert-Timestamp`, the
Unix time in seconds, and `X-Alert-Signature`, `sha256=` followed by the hex
HMAC-SHA256, keyed with the secret, of the timestamp, a `.` and the raw body.
Check it with a constant-time comparison, and refuse a timestamp more than a
few minutes old so a captured post cannot be replayed.

Each attempt times out after 5 seconds. On a durable post's first claim, one
that cannot connect, times out, or is answered `5xx` or `429` is tried again
inline after 1, 2 and 4 seconds (up to 4 attempts); any other answer is final,
and a redirect is not followed. If that inline burst still ends in a retryable
failure, the post is scheduled back in the durable outbox for single-attempt
rounds after 30s, 1m, 2m, 5m, 15m and 30m, up to 10 total attempts, leaving
the sender free to deliver other alerts while it waits. For `429` and `503`, a
valid `Retry-After` header (capped at 24 hours) takes precedence when it is
longer than the normal backoff or scheduled delay; missing or invalid headers
use the normal schedule. In the first hour after a post is queued, a
`Retry-After` above zero replaces that schedule: the attempt does not count
toward the 10, unless it is the post's first, and the next one comes when the
receiver asked plus a random wait of up to a fifth of the time since the post
was queued. So a burst of alerts to a receiver with a rate limit does not use up
its attempts. Posts go out one at a time, in order, without holding up the
alerts or any request. Deliveries are persisted in the PostgreSQL
`alert_webhook_outbox` table and claimed by the sender. A post that still
fails after all 10 attempts (or gets a non-retryable response) is marked
`failed` and logs one `ERROR` per alert, naming the alert, the host and the
status code or why there was no answer; never the rest of the URL or what the
receiver sent back. An admin can send failed posts again with **Retry** or
**Retry all** on the **Alerts** page. A retried post keeps its `id` and gets a fresh set of
attempts. Its first hour still runs from when it was first queued, so on an older
post every attempt counts. **Retry** refuses a post, and **Retry all** skips it, when there is a
newer one for the same alert. This keeps a late `raised` from following its
`cleared`. The buttons also leave a `raised` post alone once its alert is over.
**Retry all** is hidden when it would send nothing.
Both refuse when `ALERT_WEBHOOK_URL` is not set.
A bad setting is refused by name, without its value. When the server
shuts down, queued posts are drained gracefully before the database pool closes.
If it crashes or is killed with `kill -9`, the posts it had claimed are sent
once their 5 minute claim runs out, with the same `id`. A receiver that already
got one can see it twice. Only a receiver you run yourself can use `id` to drop
the repeat.
On restart, active alerts are reconciled against open rows in `alert_history`
over the settle window so the server does not storm receivers by re-posting
already-active alerts as `raised`, while alerts that cleared during downtime
emit a single `cleared` event once the settle window ends. Delivered and failed
outbox records are retained for auditing and automatically pruned when
`ALERT_WEBHOOK_RETENTION_PERIOD` (or `LOCATION_RETENTION_PERIOD`) is set.
Individual durable delivery attempts (not **Send test post** or memory-only
events) are recorded best-effort in `alert_webhook_attempts` with a bounded
per-round metadata budget; recording errors, budget exhaustion, or process
crashes can leave gaps or `in_progress` rows without fabricated outcomes.
`alert_webhook_outbox` remains the authoritative delivery and retry state, while
attempt history reflects observed HTTP outcomes and confirmed retry decisions;
retained history is not proof of lifetime completeness.

## Service reports

The on-time window behind the admin UI's **Analytics** page,
`GET /api/v1/admin/reports/service` and
`GET /api/v1/admin/reports/drivers`. A vehicle that passes a stop from
`REPORT_ON_TIME_EARLY` early to `REPORT_ON_TIME_LATE` late is on time. The
defaults are the cut-offs the Android driver app shows its driver.

| Variable | Default | Status | Purpose |
|---|---|---|---|
| `REPORT_ON_TIME_EARLY` | `1m` | Optional | How early a vehicle may pass a stop and still be on time. `0` is accepted and allows no early running at all. Negative or unparseable warns and defaults. |
| `REPORT_ON_TIME_LATE` | `5m` | Optional | How late a vehicle may pass a stop and still be on time. `0` is accepted. Negative or unparseable warns and defaults. |

A report places each fix on its trip's shape the way the feed places a driver
vehicle, so a fix further from the route than `RIDER_MAX_SHAPE_DISTANCE` plus
its own accuracy is left out of reports too.

## Arrival predictions

Off by default. When on, the server learns how long vehicles take from each
stop to the next: every five minutes it reads the trails of the driver trips
that have ended, five minutes or more ago, and keeps a mean for each pair of
stops, kind of day (weekday, Saturday, Sunday) and hour. It keeps those means
and not the points, so [location retention](#location-retention) may delete
the trails afterwards. The first pass after it is turned on works through
every ended trip whose trail is still kept.

From those means it predicts, as each report comes in, when the vehicle will
reach every stop ahead of it, and the Trip Updates feed carries a
`stop_time_update` for each of those stops instead of the one it carries off.
With nothing learned yet for a stretch, the prediction for it is the
timetable plus the delay measured now, which is what a reader of the feed
works out for itself when this is off. Off, the feed is byte for byte what it
was before this setting existed.

| Variable | Default | Status | Purpose |
|---|---|---|---|
| `ARRIVAL_PREDICTIONS_ENABLED` | `false` | Optional | Learn stop-to-stop travel times from ended driver trips, and publish a predicted arrival for each stop ahead of each vehicle in the Trip Updates feed. When off, no trip is read, nothing is kept and the feed carries one `stop_time_update` per reported trip instance. Measure it on your own trips before turning it on: see [arrival-predictions.md](arrival-predictions.md). Unparseable: warn and default. |

## Security and proxying

| Variable | Default | Status | Purpose |
|---|---|---|---|
| `TRUST_PROXY_HEADERS` | `false` | Required behind a reverse proxy | Trust `X-Forwarded-For` and `X-Forwarded-Proto`. Controls which address the per-IP rate limiters bucket on, whether the admin session cookie is marked `Secure`, the client IP recorded for rider requests, and the address the audit log records for each admin change, sign-in, failed sign-in and sign-out. Unparseable: warn and default. |
| `FEED_AUTH_ENABLED` | `false` | Optional | Require an `X-API-Key` header on `GET /gtfs-rt/vehicle-positions`, `GET /gtfs-rt/trip-updates` and `GET /gtfs-rt/service-alerts`. Unlike every other boolean here, an unparseable value **refuses to start** rather than warning and defaulting: `strconv.ParseBool` rejects `yes` and `on`, and falling back to `false` would leave the feed public while the operator believes it is locked. Checked before the database is opened, so a typo fails immediately. |

## Prometheus metrics

Off by default. When on, `GET /metrics` serves the Health page's counts, the
schedule's load time and size, the open alerts and the build in the Prometheus
text format; [deployment section 9](deployment.md#prometheus-metrics) lists
the series and has a scrape config.

| Variable | Default | Status | Purpose |
|---|---|---|---|
| `METRICS_ENABLED` | `false` | Optional | Serve `GET /metrics`. Off, the route is not registered and answers 404. A value that is not a boolean, or `true` without a usable `METRICS_TOKEN`, logs an `ERROR` and leaves it **off**; the server still starts, and the scraper shows the target down at once. |
| `METRICS_TOKEN` | unset | Required when `METRICS_ENABLED` is `true` | The bearer token a scraper must send, as `Authorization: Bearer <token>`. At least 32 characters; generate it with `openssl rand -hex 32`. Anything else gets `401`, logged as a `WARN` with the client address and never the token, at most once a minute with a count of the refusals left out since the last line. Read only when `METRICS_ENABLED` is `true`. |

## Location retention

Off by default: location history is kept forever until an agency opts in. The
operational notes — that deletion is permanent, that retention is measured from
server receipt time, and that the first pass runs one interval after startup —
are under *Data Retention & Privacy* in the [README](../README.md).

| Variable | Default | Status | Purpose |
|---|---|---|---|
| `LOCATION_RETENTION_PERIOD` | `0` | Optional | How long to keep rows in `location_points`, the alerts in `alert_history` that cleared before then, the Analytics days in `service_day_totals` and the Feed health hours in `feed_health_hours`. **`0` means keep forever**, not "keep nothing" — it disables pruning. Any other value enables it. A negative duration logs an `ERROR` and leaves retention **off**; the server still starts. |
| `LOCATION_PRUNE_INTERVAL` | `1h` | Optional | How often the pruner sweeps. Read **only when `LOCATION_RETENTION_PERIOD` is non-zero.** A value that parses to zero or a negative duration disables retention entirely rather than falling back to `1h`. |
| `LOCATION_PRUNE_BATCH_SIZE` | `10000` | Optional | Maximum rows deleted per statement, each batch in its own transaction. Read **only when `LOCATION_RETENTION_PERIOD` is non-zero.** Must be a positive 32-bit integer; anything else warns and defaults. |

An interval longer than the retention period is allowed — points then outlive
the period by up to one interval, and the server logs a `WARN` saying so.

## Audit log retention

Off by default, as location retention is: every row of the admin's **Audit
log** is kept until an agency sets a period. The rows name the admins who made
changes and the admins and viewers who signed in or out, with the addresses
they did it from, and the addresses that failed to sign in to their accounts.
A script that signs in as an admin or a viewer adds a row each time, so one
that runs often should renew its token with `POST /api/v1/auth/refresh`
instead. Someone guessing at an account's password adds at most two rows every
ten minutes for each address they guess from on the admin site, and the same
again through the API.

| Variable | Default | Status | Purpose |
|---|---|---|---|
| `AUDIT_LOG_RETENTION_PERIOD` | `0` | Optional | How long to keep rows in `audit_log`, which the **Audit log** page and `GET /api/v1/admin/audit` read, measured from when each row was written. **`0` means keep forever**, not "keep nothing". A positive duration deletes older rows every hour, the first time an hour after startup; that interval is not configurable. Unparseable: warn and keep everything. A negative duration logs an `ERROR` and keeps everything; the server still starts. |

## Alert webhook retention

| Variable | Default | Status | Purpose |
|---|---|---|---|
| `ALERT_WEBHOOK_RETENTION_PERIOD` | `0` (or `LOCATION_RETENTION_PERIOD`) | Optional | How long to keep delivered and failed rows in `alert_webhook_outbox`. Raised rows for alerts that are still open are kept to preserve restart reconciliation. **`0` means keep forever**, not "keep nothing". If unset, defaults to `LOCATION_RETENTION_PERIOD` when configured. A positive duration deletes older rows every hour, the first time an hour after startup. An unparseable value logs a warning and turns pruning off; it does not fall back to `LOCATION_RETENTION_PERIOD`. A negative duration logs an `ERROR` and keeps everything; the server still starts. |
| `ALERT_WEBHOOK_ATTEMPT_RETENTION_PERIOD` | `0` | Optional | How long to keep rows in `alert_webhook_attempts`, measured from each attempt's `started_at`. **`0` (or unset) keeps attempt rows independently of `LOCATION_RETENTION_PERIOD` and `ALERT_WEBHOOK_RETENTION_PERIOD`**, never inheriting either setting. A positive duration sweeps every hour, the first time an hour after startup (interval not configurable), deleting rows with `started_at` older than the cutoff (including old incomplete `in_progress` attempts without inventing a completion outcome) and atomically stamping the cutoff as `attempts_pruned_at` on affected surviving `alert_webhook_outbox` rows, unless a later time is already there. Unparseable or negative values log a warning or `ERROR` and disable pruning while letting the server start. Note: `attempts_pruned_at` only records that pruning removed rows for that parent; it does not prove complete history capture, and empty history or a `NULL` marker does not prove no previous attempts occurred. Disabling this pruner also does not prevent attempt rows from being deleted via `ON DELETE CASCADE` when their parent outbox row is pruned. |

## Rider mode

Off by default. The narrative introduction — what rider mode does, the API, and
how rider tokens differ from driver and admin tokens — is in the
[Rider mode section of the README](../README.md#rider-mode-crowdsourced-positions),
which carries the same defaults in the context they are read. Riders are
verified against the schedule configured under [GTFS schedule](#gtfs-schedule).

| Variable | Default | Status | Purpose |
|---|---|---|---|
| `RIDER_MODE_ENABLED` | `false` | Optional | Register the rider routes, start the engine, and merge rider positions into the feed. When off, rider routes are not registered at all. Unparseable: warn and default. |
| `TRUSTED_GTFS_RT_URLS` | empty | Optional | Comma-separated external full-dataset GTFS-RT VehiclePositions feeds used to corroborate rider reports. Surrounding spaces and empty entries are dropped, so a trailing comma is not a feed. URLs are not validated at startup: an unreachable one fails per poll, is recorded in the feed health, and leaves that feed's last-known entities in place. The server's own driver-reported positions are always trusted; with no external feed, a trip no driver reports has corroboration `unavailable`. A trip with two or more vehicles on it at once, in a feed or among this server's drivers, as on a route run by headway, also has corroboration `unavailable`: it isn't known which vehicle the rider is on, so the rider is checked against none. The trip still counts as covered, so no rider estimate is published for it. The Rider mode page, `GET /api/v1/admin/rider/status` and the server's log show each feed's URL, and `GTFS_STATIC_URL`, without its user name, password, query string and fragment, so a key there stays out of all three; one in the path does not. |
| `TRUSTED_FEED_POLL` | `30s` | Optional | How often each trusted feed is polled. Must be positive; zero, negative or unparseable warns and defaults. |
| `TRUSTED_FEED_MAX_AGE` | `5m` | Optional | Trusted entities older than this are dropped from the snapshot. Must be positive; zero, negative or unparseable warns and defaults. |
| `RIDER_JWT_TTL` | `8760h` | Optional | Rider token lifetime (one year by default). Must be positive; zero, negative or unparseable warns and defaults. |
| `RIDER_POINT_RETENTION` | `168h` | Optional | `ride_points` rows older than this are deleted. The sweep runs hourly and that interval is not configurable. Must be positive; zero, negative or unparseable warns and defaults. |
| `RIDER_MAX_SHAPE_DISTANCE` | `60` | Optional | Metres from the trip shape — plus the reported accuracy — within which a point still matches. Must be positive; zero, negative, `NaN`, `Inf` or unparseable warns and defaults. |
| `RIDER_MAX_SPEED` | `35` | Optional | Metres per second; an implied along-shape speed above this is treated as implausible. Must be positive; zero, negative, `NaN`, `Inf` or unparseable warns and defaults. |
| `RIDER_SCHEDULE_EARLY` | `15m` | Optional | How far ahead of schedule a trip may run and still be matched. Unparseable warns and defaults; unlike the durations above, zero and negative values are accepted, since this is a tolerance window rather than an interval. |
| `RIDER_SCHEDULE_LATE` | `90m` | Optional | How far behind schedule a trip may run and still be matched. Same handling as `RIDER_SCHEDULE_EARLY`. It also sets how late the day before's run may be and still be dated to that day: how long after its last scheduled arrival, or after the day before's `frequencies.txt` window ends, a run still belongs to that service day. That dates driver-started trips, the GTFS-RT feed's `start_date` and the reports, whether or not rider mode is on. A negative value counts as zero for that grace, and a large one, like the `24h` the development guide uses for smoke tests, widens it as well. |
| `RIDER_POINT_MAX_AGE` | `90s` | Optional | A ride whose latest matched point is older than this stops contributing to the feed. Must be positive; zero, negative or unparseable warns and defaults. |

Rider mode shares `JWT_SECRET` with the rest of the API. Rider tokens carry
`role: "rider"` and are rejected on the driver and admin APIs, and vice versa.

## Settings that change the security posture

The defaults are chosen for a first local run, not for every deployment. These
five are worth a deliberate decision before going to production.

**`JWT_SECRET` is the whole authentication system.** Anyone holding it can mint
a token for any driver, rider or admin. Generate it with `openssl rand -hex 32`,
keep it out of version control, and note that rotating it invalidates every
issued token at once — every driver app and rider app has to sign in again.

**`ADMIN_UI_ENABLED` defaults to `true`.** An operator upgrading from a version
that predates the admin UI newly serves `/admin/login` on the same port as the
API, without opting in. If that surface should not be reachable, set it to
`false` before deploying — and remember that `no` is not a boolean, so it would
leave the UI on.

**`TRUST_PROXY_HEADERS` has no safe universal default.** Both directions are
wrong somewhere:

- Left `false` behind a reverse proxy, every request appears to come from the
  proxy's address, so the per-IP login rate limiter buckets the whole internet
  as one client — a handful of failed logins locks out every real operator, and
  the session cookie is not marked `Secure` because the server cannot see that
  the original request was HTTPS.
- Set `true` when the server is directly reachable, any client can send its own
  `X-Forwarded-For` and choose which bucket its login attempts land in, which
  defeats the rate limiter entirely.

Set it to `true` if and only if the server sits behind a proxy that overwrites
those headers itself.

**`ADMIN_BOOTSTRAP_PASSWORD` is a password in the process environment.** It
persists in shell history and is readable from the process listing and from
`docker inspect`. Prefer generating it (`openssl rand -hex 16`), and unset both
bootstrap variables once the account exists — they have no further effect, and
the server does not need them again.

**`LOCATION_RETENTION_PERIOD` defaults to keeping driver GPS traces forever.**
`location_points` is a per-driver movement history, and the default of `0` never
deletes any of it. Agencies should pick a period consistent with local law and
their own driver-privacy policy rather than inheriting the default.

## Related documentation

- [`docs/development.md`](development.md) — local setup, the variables a
  development run needs, and troubleshooting
- [README — Rider mode](../README.md#rider-mode-crowdsourced-positions) — what
  rider mode does, with the same defaults in context
- [README](../README.md), under *Data Retention & Privacy* — the operator
  notes behind the retention settings
