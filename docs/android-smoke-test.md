# Android Driver App — Manual E2E Smoke Test

This is a manual, step-by-step procedure for exercising the Android driver app
against a real local server and a real (or emulated) Android device end to
end. It complements the automated test suites (`make test` for the server,
`./gradlew :app:testDebugUnitTest` for the app) — those check units of
behavior in isolation; this checks that the whole system actually works
together: login and sign-out, the vehicle/route/run pickers, permissions, GPS capture,
network loss, task removal, an interrupted shift, and trip lifecycle, as seen
through both the app UI
and the GTFS-RT feed.

Run this before cutting an APK for a pilot deployment, and after any change
that touches auth, the pickers, the location-tracking service, permissions, or
the trip lifecycle.

All server-side commands below were verified live against the actual server
(Postgres + the Go binary in this repo) while writing this doc.

## Prerequisites

### Tools

- Docker (for Postgres) and the Go toolchain (the server runs from source,
  so that it can read the repo's GTFS fixture)
- `curl` and `python3`
- Android Studio with an emulator image (API 26+; API 35 was used for the
  reference run), **or** a physical Android 8.0+ phone on USB with USB
  debugging on
- `adb` on your `PATH`

Give the emulator four cores and 4 GB of memory. Android Studio's default
`Medium_Phone` AVD can have a single core, which is too slow for this
procedure: Android shows "isn't responding" dialogs for its own apps. Start it
from the command line (`emulator` is in the SDK's `emulator/` folder):

```bash
emulator -list-avds
emulator -avd <name> -cores 4 -memory 4096
```

### 1. Start the server with a GTFS fixture

The route and run pickers read the driver catalog (`GET /api/v1/gtfs/routes`
and `.../routes/{route_id}/trips`), served from the schedule `GTFS_STATIC_URL`
points at. The server does not start without one (Check 6).

The repo's own fixture is the easiest feed to use, but the Docker image does
not carry it — the Dockerfile's final stage copies only the binary — so run the
server from source and keep Postgres in Docker. (`make up` works only with
`GTFS_STATIC_URL` pointing at a real GTFS zip URL the container can download.)

The obvious ports are often already taken on a development machine, so this
uses **5433** for Postgres and **8081** for the server, as
[`docs/ios-smoke-test.md`](ios-smoke-test.md) does. Check first if you would
rather use the defaults: `lsof -nP -iTCP:5432 -sTCP:LISTEN` and the same for
8080. Everything below goes through `$BASE`, so only this step changes.

```bash
docker run -d --name vt-smoke-db -p 5433:5432 \
  -e POSTGRES_USER=postgres -e POSTGRES_PASSWORD=postgres \
  -e POSTGRES_DB=vehicle_positions postgres:19-alpine

export JWT_SECRET=$(openssl rand -hex 32)   # the server exits below 32 bytes
export PORT=8081
export DATABASE_URL="postgres://postgres:postgres@127.0.0.1:5433/vehicle_positions?sslmode=disable"
export GTFS_STATIC_URL=internal/rider/testdata/fixture.zip
export STALENESS_THRESHOLD=5m
export ADMIN_BOOTSTRAP_EMAIL=admin@test.com
export ADMIN_BOOTSTRAP_PASSWORD=password123
export BASE=http://localhost:$PORT

go run ./cmd/server > /tmp/vt-server.log 2>&1 &
curl -s $BASE/health
# {"status":"ok"}
```

Migrations run at startup. The log should show `gtfs: loaded schedule ...
routes=2 trips=4` and `bootstrapped initial admin user`.

What the fixture offers the picker, all in `America/Los_Angeles`:

- **`R1` — "1 Straight"**, two runs on weekdays: `T1`, 08:00 to 08:10, and
  `T4`, 10:00 to 10:10, which has no shape. On Saturdays it runs `T2`, 09:00
  to 09:10. On a Sunday nothing runs, and **Choose a run** is empty.
- **`R2` — "2 Loop"**, one run, `T3`, scheduled `25:00` — GTFS's way of writing
  01:00 the morning after the service date.

So which run carries the **Now** badge depends on when you run this. Outside
those windows no run is badged, which is correct and not a failure; the badge
itself is covered by `HighlightedRunTest` and `ViewModelsTest`.

### 2. The admin user

`ADMIN_BOOTSTRAP_EMAIL` / `ADMIN_BOOTSTRAP_PASSWORD` from step 1 create the
admin on the first boot of an empty database — every admin endpoint that
changes something requires an admin-role JWT (`auth.RequireAdmin` in `internal/auth/auth.go`,
wired in `main.go`), account creation among them, so that is the bootstrap. Log in and keep the
token:

```bash
ADMIN_TOKEN=$(curl -s -X POST $BASE/api/v1/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"email":"admin@test.com","password":"password123"}' \
  | python3 -c 'import sys,json;print(json.load(sys.stdin)["token"])')
echo "$ADMIN_TOKEN"
```

(`docker exec -i vt-smoke-db psql -U postgres -d vehicle_positions <
seed_dev.sql` seeds `admin@test.com` / `password` instead, if you would rather
not use the bootstrap variables. See `docs/development.md` for the full admin-UI
setup, including the server-rendered UI at `/admin` itself.)

### 3. Seed a driver, a vehicle, and the assignment between them

Everything from here on uses the admin API (`user_handlers.go`,
`handlers_vehicles.go`, `assignment_handlers.go` in `internal/api/`), all
mounted under `/api/v1/admin/...` and requiring the admin bearer token from step 2.

Create the driver (`driver@example.com` / `driverpass123`):

```bash
curl -s -i -X POST $BASE/api/v1/admin/users \
  -H "Authorization: Bearer $ADMIN_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"name":"Test Driver","email":"driver@example.com","password":"driverpass123","role":"driver"}'
# 201 Created — note the returned "id", you'll need it for the assignment below
```

Create the vehicle (`bus-1`):

```bash
curl -s -i -X POST $BASE/api/v1/admin/vehicles \
  -H "Authorization: Bearer $ADMIN_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"id":"bus-1","label":"Bus 1","agency_tag":"demo-agency"}'
# 200 OK
```

Assign the vehicle to the driver (replace `6` with the `id` from the
create-driver response above):

```bash
curl -s -i -X POST $BASE/api/v1/admin/assignments \
  -H "Authorization: Bearer $ADMIN_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"user_id":6,"vehicle_id":"bus-1"}'
# 201 Created
```

Sanity-check as the driver:

```bash
DRIVER_TOKEN=$(curl -s -X POST $BASE/api/v1/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"email":"driver@example.com","password":"driverpass123"}' \
  | python3 -c 'import sys,json;print(json.load(sys.stdin)["token"])')

curl -s $BASE/api/v1/vehicles    -H "Authorization: Bearer $DRIVER_TOKEN"
# [{"id":"bus-1","label":"Bus 1","agency_tag":"demo-agency","active":true,...}]
curl -s $BASE/api/v1/gtfs/routes -H "Authorization: Bearer $DRIVER_TOKEN"
# {"routes":[{"id":"R2",...,"long_name":"Loop",...},{"id":"R1",...,"long_name":"Straight",...}]}
```

Both must come back: the vehicle is what the driver picks first, and the routes
are what the picker offers next.

If you'd rather use the driver seeded by `seed_dev.sql` (`driver@test.com` /
`password`) instead of creating a new one, apply it and skip straight to
creating/assigning the vehicle:

```bash
docker exec -i vt-smoke-db psql -U postgres -d vehicle_positions < seed_dev.sql
```

### 4. Build and install the app

```bash
cd android
./gradlew :app:assembleDebug
adb install -r app/build/outputs/apk/debug/app-debug.apk
```

The app talks to the server at whatever URL you enter on the login screen.
From an emulator, the host machine's `localhost:8081` is reachable at
**`http://10.0.2.2:8081`**. Debug builds ship a network-security config
that permits cleartext HTTP to `10.0.2.2` / `localhost` / `127.0.0.1` only
(`android/app/src/debug/`) — login over plain HTTP to any other host, or from
a release build, will be blocked by Android's default cleartext policy.

So a physical phone can't use the host machine's LAN IP over plain HTTP.
Forward the server's port over USB instead, and enter **`http://localhost:8081`**
on the phone:

```bash
adb reverse tcp:$PORT tcp:$PORT
```

The forward lasts until the phone restarts or is unplugged; run it again after
either. For a server on another machine, use `https`.

### 5. GPS playback via the emulator console

To simulate driving, feed the emulator a sequence of GPS fixes:

```bash
adb emu geo fix <longitude> <latitude>
```

**Note the argument order is longitude first, then latitude** — the reverse
of how coordinates are usually spoken/written. Example, walking a route
southwest in small steps:

```bash
adb emu geo fix -122.1050 37.4275
adb emu geo fix -122.1055 37.4272
adb emu geo fix -122.1060 37.4269
```

(Equivalently, use the emulator's Extended Controls → Location panel to load
a route or set points interactively.)

## The checks

Run checks 1-5 in order against a single trip; check 5 ends it. Check 1b runs
at Check 1's run step and leaves the same driver signed in. Check 1c starts on
a fresh install, before Check 1 signs in, and finishes at Check 1 and Check 4b.
Check 5b needs Check 2d's map and runs after Check 5. Check 6 tries
to restart the server without a schedule and needs no trip at all. Check 2b
needs a run scheduled around now, so it has its own setup and its own trips: run
it on its own, before or after the rest.

### Check 1 — Login → vehicle → route → run → permissions → tracking starts

1. Launch the app, enter the server URL (`http://10.0.2.2:8081` on an
   emulator, `http://localhost:8081` on a phone), and log in as
   `driver@example.com` / `driverpass123`.
2. With exactly one assigned vehicle, the app should skip straight past the
   vehicle list (auto-select). With more than one, pick `bus-1`.
3. **Choose a route** lists the catalog: `1 Straight` and `2 Loop`, each with
   its short name on its GTFS colour. Route 2's feed gives no `route_color`, so
   its badge falls back to the app's own colour — that is correct, not a
   missing style. Type `1` in the search box: route 1 stays and route 2 goes
   (the number is matched as a prefix). Type `loop` instead: route 2 comes back
   by long name. Clear the box again and tap **1 Straight**.
4. **Choose a run** lists that route's runs for the agency's service date, one
   row per run: the start time over the headsign. The clock times are the
   agency's, not the phone's: with the fixture's `America/Los_Angeles` schedule,
   `8:00 AM` over `North` reads the same on a phone set to any timezone. Tap it:
   **Start the 8:00 AM run?** asks first, over the route, `North` and the
   vehicle. Tap **Start trip**.
5. On a fresh install **Start trip** opens **Before you start**, a checklist of
   what the app needs. Tap **Continue**: before Android asks anything, **Your
   location during a trip** covers the checklist, saying the app collects
   location data during a trip "even when the app is closed or not in use", with
   **Sent to 10.0.2.2:8081** among its facts. Tap **Not now** (or Back): the
   checklist is back, and nothing was asked. Tap **Continue** again, then
   **Agree**, and answer Android's prompts as they come: location (precise, while
   using the app), the location settings page for "Allow all the time",
   notifications (allow), the battery exemption (allow or deny, either is fine).
   Each row turns **Allowed** or **Skipped** as its answer comes in. The notice
   does not show again on this phone, not for the next trip, nor from
   **Permission check**.

**Expected outcome:** after the checklist completes and device
location services are confirmed on, the app navigates to the Tracking screen
showing the status card above `Route R1`, with no dark problem line under it.
The card reads **Waiting for GPS**, from the run's first stop, until the first
fix arrives, then its judgement of that fix (Check 2b). A persistent
foreground-service notification is in the status bar. From Android 16, once a
fix has been judged, it has a bar with the vehicle on it, and a phone that shows
Live Updates has the trip as a chip in the status bar and a card on the lock
screen.

There is no route-id or trip-id text box anywhere in this flow any more. The
ids now come from the catalog, which is the point of Check 2.

Check 1b left **Always on** and **North up** chosen. Unplug the phone (on an
emulator, `adb shell dumpsys battery unplug`) and feed it a fix on the route
(`adb emu geo fix -122.33 47.6045`): the screen stays on past its timeout, and
the map has north at the top with the vehicle in the middle of what the status
card and the trip bar leave uncovered. Then plug it in again (`adb shell dumpsys
battery reset`), tap **End trip** and confirm. Under **During a trip** put **On
while charging** and **The way you drive** back, and start the run again for the
checks that follow.

### Check 1b: Sign out from any step

Run this at Check 1's **Choose a run**, before you tap the run. It ends signed
in as the same driver, so Check 1 carries on from there. First add a second
driver with no vehicle, and sign the first driver in once more with curl, which
stands in for another phone:

```bash
curl -s -X POST "$BASE/api/v1/admin/users" \
  -H "Authorization: Bearer $ADMIN_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name":"Second Driver","email":"driver2@example.com","password":"driverpass123","role":"driver"}'

OTHER_REFRESH=$(curl -s -X POST "$BASE/api/v1/auth/login" \
  -H 'Content-Type: application/json' \
  -d '{"email":"driver@example.com","password":"driverpass123"}' \
  | python3 -c 'import sys,json;print(json.load(sys.stdin)["refresh_token"])')
```

1. On **Choose a run**, tap the account button (the person at the top right).

   **Expected outcome:** **Settings** says whether the phone can report a trip
   (**Ready to report** once Check 1 has granted location), then
   `driver@example.com` and the server (`10.0.2.2:8081` on an emulator) beside
   **Sign out**. At the end is **Version** `0.1.0 (1)`. Tap the top of the
   page, or **Permission check**: each thing the app needs is there with
   **Allowed** or a button that fixes it, and no trip starts. Go back. Under
   **During a trip** choose **Always on** and **North up**, and leave them for
   Check 1, which puts them back. Go back. Tap **Privacy**: what is sent, who
   gets it (the server `10.0.2.2:8081`) and what stays on this phone, and no
   link to a privacy policy, as `PRIVACY_POLICY_URL` is unset. Go back. Tap
   **Licenses**, then **MapLibre Native**: its license in full. Go back twice.
   Tap **Theme**, then **Dark**: the app is dark at once, with **Settings**
   still open. Put it back to **System**. Tap **Sign out**: "Sign out?" with
   "The next driver can sign in on this phone." Tap **Sign out** again: **Sign
   in** opens with the server as one line and the email empty. Back closes the
   app. The server log has the logout:

   ```bash
   grep '"path":"/api/v1/auth/logout"' /tmp/vt-server.log
   # ..."method":"POST","path":"/api/v1/auth/logout","status":204...
   ```

2. Sign in as `driver2@example.com` with `driverpass123`.

   **Expected outcome:** **Choose your vehicle** says **No vehicles are
   assigned to you** and **Ask your dispatcher to assign one, then check
   again.** with a **Check again** button, and the account button at the top
   right. The logout deleted every refresh token the first driver had, so the
   other phone's is refused:

   ```bash
   curl -s -o /dev/null -w '%{http_code}\n' -X POST "$BASE/api/v1/auth/refresh" \
     -H 'Content-Type: application/json' -d "{\"refresh_token\":\"$OTHER_REFRESH\"}"
   # 401
   ```

   Tap the account button on **Choose your vehicle**, then **Sign out** in
   **Settings**.

3. Sign in as `driver@example.com` again. That driver has one vehicle.

   **Expected outcome:** the app goes straight to **Choose a route**, with the
   `bus-1` chip and no Back, and the account button is there too, so a driver
   with one vehicle can always sign out. Tap **1 Straight** and carry on with
   Check 1 from step 4.

Tracking and **Resume your trip?** have no account button: a driver ends the
trip first, then signs out.

### Check 1c: A setup link fills in the server

Steps 1 to 3 need **Sign in**, so run them on a fresh install, before Check 1
signs in. They end with the server filled in for that sign-in. Step 4 runs once
Check 1 has signed in, and step 5 at Check 4b. The link carries the server
address percent-encoded, and `am start` opens it as a tapped link or a scanned
QR code would:

```bash
LINK="obavehicletracker://setup?server=$(python3 -c 'import sys, urllib.parse; print(urllib.parse.quote(sys.argv[1], safe=""))' http://10.0.2.2:8081)"
open_link() { adb shell "am start -a android.intent.action.VIEW -d '$1'"; }
```

A debug build takes a plain `http://` address only for `10.0.2.2`,
`localhost` and `127.0.0.1`; a release build takes only `https://`.

1. Open a link to an address with user info, which reads as `10.0.2.2` but goes
   to `evil.example`:

   ```bash
   open_link 'obavehicletracker://setup?server=http%3A%2F%2F10.0.2.2%40evil.example'
   ```

   **Expected outcome:** "This link does not contain a server address the app
   can use." Tap **OK**: the server field hasn't changed.

2. Open the link: `open_link "$LINK"`.

   **Expected outcome:** **Use 10.0.2.2?** with "Only continue if your agency
   sent you this link." Tap **Use this server**: the server field shows
   `http://10.0.2.2:8081/`. Rotate the phone: nothing asks again.

3. Force-stop the app and open it again without signing in:

   ```bash
   adb shell am force-stop org.onebusaway.vehicletracker
   adb shell monkey -p org.onebusaway.vehicletracker -c android.intent.category.LAUNCHER 1
   ```

   **Expected outcome:** the server field is empty again: the address is saved
   only by a sign-in. Open `$LINK` once more and tap **Use this server**, then
   sign in as Check 1 says.

4. Once Check 1 has signed in, open `$LINK` again from any step.

   **Expected outcome:** "This phone is signed in to 10.0.2.2. The link was not
   used." Tap **OK**: the screen behind hasn't changed.

5. At Check 4b, with **Resume your trip?** showing, open `$LINK`.

   **Expected outcome:** the same "This phone is signed in to 10.0.2.2." The
   stored trip belongs to that server, so a link can't move it, even with no
   sign-in.

### Check 2 — GPS playback appears in the feed

1. With the app on the Tracking screen, feed the emulator a GPS fix (see
   "GPS playback" above).
2. Wait up to ~10 seconds (the location-report interval) and query the feed:

   ```bash
   curl -s "$BASE/gtfs-rt/vehicle-positions?format=json"
   ```

**Expected outcome:** the feed's `entity[].vehicle.position.latitude` /
`.longitude` match the fix you injected (within GPS precision), and the
`timestamp` advances on repeated calls as new fixes are sent. The sent count
on the app's trip bar should also be climbing.

The vehicle's entity must show **both** ids, and both must be the catalog's:

```json
"trip": {"tripId": "T1", "routeId": "R1", "startDate": "<today, YYYYMMDD>"}
```

`T1` and `R1` are the fixture's own ids. This is the check the picker exists
for: `POST /api/v1/trips/start` never consults the catalog, so before the
picker a driver could type anything here — including a route id in the trip-id
box — and the feed would carry it.

(`startDate` is the *device's* calendar date, which can differ from the service
date the run list showed if the phone and the agency are on different sides of
midnight. That is `ServiceDate.kt`'s existing behaviour for the report and is
not something the picker changes.)

### Check 2b: The status card follows the schedule and the route

The status card judges every fix against the run's shape and schedule on the
phone, by the server's own thresholds, and mirrors iOS Check 2. Against the
stock fixture it is only interesting at 08:00 Pacific: at any other time `T1`
is hours off its schedule and the card correctly reads `N min late` in blue (or
`N min early` in red) over `Off schedule · Is this the right run?`, because the
server's window is 900 s early and 5400 s late.

To see **On time**, serve a copy of the fixture with `T1` moved to start 15
minutes from now. Do this between 03:00 and 23:30 Pacific: the service day rolls
over at 03:00, and the times below do not wrap past midnight.

```bash
mkdir -p /tmp/vt-fixture && (cd /tmp/vt-fixture && unzip -o -q "$OLDPWD/internal/rider/testdata/fixture.zip")
read ST1 ST2 ST3 < <(python3 -c 'from datetime import datetime, timedelta
from zoneinfo import ZoneInfo
t = datetime.now(ZoneInfo("America/Los_Angeles")).replace(second=0) + timedelta(minutes=15)
print(*[(t + timedelta(minutes=m)).strftime("%H:%M:00") for m in (0, 5, 10)])')
sed -i.bak -e "s/^T1,08:00:00,08:00:00,/T1,$ST1,$ST1,/" \
           -e "s/^T1,08:05:00,08:05:00,/T1,$ST2,$ST2,/" \
           -e "s/^T1,08:10:00,08:10:00,/T1,$ST3,$ST3,/" /tmp/vt-fixture/stop_times.txt
(cd /tmp/vt-fixture && rm -f ../vt-fixture-now.zip && zip -q ../vt-fixture-now.zip *.txt)
echo "T1 now runs $ST1 to $ST3 Pacific"
```

Restart the server from step 1 with `GTFS_STATIC_URL=/tmp/vt-fixture-now.zip`,
then start `T1` as in Check 1 (it is badged **Next** until `$ST1`).

1. Park the emulator on the first stop, and wait for a fix to land:

   ```bash
   adb emu geo fix -122.3300 47.6000
   ```

2. At `$ST1`, drive the route at its scheduled pace — ST1 to ST3 in ten
   minutes, a fix every 2 s — with 50 s spent 150 m east of the line as a
   deliberate detour:

   ```bash
   for i in $(seq 0 300); do
     lat=$(awk -v i=$i 'BEGIN { printf "%.6f", 47.6 + 0.009 * i / 300 }')
     lon=-122.3300; [ $i -ge 60 ] && [ $i -lt 85 ] && lon=-122.3280
     adb emu geo fix $lon $lat
     sleep 2
   done
   ```

   `ios/VehicleTracker/gpx/fixture-t1.gpx` holds the same three stops, if you
   would rather load them in the emulator's Extended Controls → Location.

3. While the loop runs (it has passed ST2 by then), force-stop the app, stop the
   server, and relaunch the app:

   ```bash
   adb shell am force-stop org.onebusaway.vehicletracker
   kill $(lsof -nP -iTCP:$PORT -sTCP:LISTEN -t)
   adb shell am start -n org.onebusaway.vehicletracker/.MainActivity
   ```

   The force-stop stopped the service too, so the app opens on the **Resume
   your trip?** prompt (Check 4b). Tap **Resume trip**, which needs no server.
   Then start the server again as in step 1.

4. With the loop still running, delete the stored geometry to stand in for a
   trip started by an older build, and relaunch:

   ```bash
   adb shell run-as org.onebusaway.vehicletracker rm files/active_trip_geometry.json
   adb shell am force-stop org.onebusaway.vehicletracker
   adb shell am start -n org.onebusaway.vehicletracker/.MainActivity
   ```

   Tap **Resume trip** on the prompt again. With no stored geometry, its card
   names the route by its id, with no run time.

5. End the trip, start `T1` again, and end that one too, listing the app's
   files while the second trip runs and after it ends:

   ```bash
   adb shell run-as org.onebusaway.vehicletracker ls files
   ```

**Expected outcome:**

- **Parked at ST1 before `$ST1`:** the card reads `N min early` in red, or
  `15 min early` over `Off schedule · Is this the right run?` if the fix lands
  more than 900 s ahead, past the server's window. Under it, `Next Stop ST2`
  with ST2's time on the agency's clock (`$ST2`, whatever zone the phone is set
  to) and the distance to it.
- **On the route:** `On time` in green. The distance to ST2 counts down with
  every fix: every second while the Tracking screen is open (Check 2c).
- **The detour:** within a location update, `Off route · 150 m` in grey. It
  flips back to `On time` once the fixes are back on the line.
- **Past ST2:** the next stop becomes `Stop ST3` with `$ST3`.
- **Relaunched with the server down:** after **Resume trip**, the app is back on the
  Tracking screen with a dark "No connection" line under the status card. The
  card still judges every fix, and the distance to ST3 keeps counting down: the
  shape and schedule are on the phone, not refetched. Once the server is back
  the line goes away. (The sent count on the trip bar starts again from 0 with
  the new process.)
- **Relaunched without the stored geometry:** the card reads `No schedule`,
  and the sent count keeps climbing: reporting does not depend on it.
- **Ending a trip:** `active_trip_geometry.json` is listed while the second
  trip runs, and gone once it has ended.

### Check 2c: The map draws the trip and follows the vehicle

The Tracking screen draws the run on a map that fills the screen, under the
system bars, the status card and the trip bar: spec §6.3 of the iOS
design, with the iOS map's sizes. With
`MAP_PMTILES_URL` unset, as in step 1, it draws on a plain background; Check 2d
adds the street map. Run this with `T1` started and the drive loop from Check 2b
going.

1. Watch the map from the moment the trip starts, through the detour, to ST3.
2. Partway along, drag the map sideways with one finger, then leave it alone.
3. Count the reports the server has taken, wait a minute with the Tracking
   screen open, and count again. Then press Home, wait another minute, and count
   a third time:

   ```bash
   grep -c '"path":"/api/v1/locations"' /tmp/vt-server.log
   ```

4. Switch the emulator to the dark theme and back:

   ```bash
   adb shell cmd uimode night yes
   adb shell cmd uimode night no
   ```

**Expected outcome:**

- **Before the first fix:** the whole route, in the route's colour over an edge
  that sets it off: white under a dark colour like the fixture's blue, ink under
  a bright one. Its stops are small white circles in grey rings, and the last
  one, ST3, is in an ink ring.
- **From the first fix:** the map closes in on the vehicle, an arrow on a dark
  disc ringed in the status card's colour. It sits a third of the way up the
  part of the map between the status card and the trip bar, with the route
  ahead above it, and moves with it between fixes without jumping. The next
  stop is drawn larger, orange in an ink ring, with its name beside it, and
  that moves on to ST3 once ST2 is passed.
- **The detour:** the ring turns grey, and a dotted line joins the vehicle to
  where it was matched on the route, marked white in an ink ring like the last
  stop. The route keeps its full colour. All of it is undone once the fixes
  are back on the line.
- **Dragging:** the map stops following and a **Re-center** chip appears at
  the bottom left, above the trip bar. Tapping it, or leaving the map alone
  for 10 seconds, takes it back to the vehicle.
- **Reports:** the count grows by 6 or 7 in each minute, with the screen open
  and with the app in the background alike. The screen takes a fix every second
  to draw; the server still gets one about every 10 seconds.
- **Dark theme:** the map background turns dark, and the stop name and the
  vehicle's disc light.

On the emulator the map stays north-up: `adb emu geo fix` sends a position with
no course. On a phone it turns to keep the direction of travel pointing up, and
holds the last direction while the vehicle stands still.

### Check 2d: The street map downloads, and works offline

This needs the [`pmtiles`](https://github.com/protomaps/go-pmtiles) tool. Cut a
small map around the fixture's route from a Protomaps build (pick a date listed
at [maps.protomaps.com/builds](https://maps.protomaps.com/builds)), serve it from
your machine, and restart the server from step 1 pointing at it. The debug build
may fetch it over plain `http` from `10.0.2.2`; a release build needs `https`.

```bash
pmtiles extract https://build.protomaps.com/<YYYYMMDD>.pmtiles /tmp/smoke.pmtiles \
  --bbox=-122.36,47.59,-122.30,47.62 --maxzoom=15
(cd /tmp && python3 -m http.server 8092 &)
export MAP_PMTILES_URL=http://10.0.2.2:8092/smoke.pmtiles
# stop the server from step 1, then start it again the same way
```

With `T1` started and the drive loop from Check 2b going, switch to another app
and back, so the app asks the server for the map. Then turn on airplane mode,
force-stop the app, open it again and resume the trip.

**Expected outcome:**

- **While it downloads:** a "Downloading map" chip with a percentage and a
  progress bar at the bottom left, above the trip bar, over the plain
  background. Swiping the trip bar up shows `Downloading · N%` in the panel's
  **Street map** row.
- **Once it is done:** streets, road names and places appear under the route
  without the map jumping, and the vehicle stays a third of the way up. Street
  names are drawn over the route line; the stops, the next stop's name and the
  vehicle are drawn over the street names. An ⓘ at the bottom right, just
  above the trip bar, opens
  "© OpenStreetMap contributors".
- **Offline:** after the restart in airplane mode the line under the status
  card says "No connection", and the streets are all still there.
- **Dark theme** (Check 2c, step 4): the streets turn dark too.

### Check 3: Network loss shows the problem line, recovery clears it

1. Disable networking on the device/emulator (physical airplane mode, or on
   an emulator: `adb shell svc wifi disable && adb shell svc data disable`
   — real `AIRPLANE_MODE` broadcasts are blocked by emulator shell
   permissions, but this achieves the same `ConnectivityManager` callback).
2. Watch the Tracking screen.
3. Re-enable networking (`adb shell svc wifi enable && adb shell svc data
   enable`, or toggle airplane mode off on a physical device).

**Expected outcome:** within ~10 seconds of the network dropping, a dark
"No connection · Riders can't see you" line appears under the status card.
Within ~10 seconds of the network returning, the line goes away. Fixes captured
while offline never reach the realtime feed. They are kept on the phone and
uploaded for location history once reports go through again, so the trip's
trail in the admin UI (Trips → the trip) has no gap for the dead zone. The
server log shows a `POST /api/v1/locations/history` around the first report that
succeeds, and the counter goes up by as many as the server took: it ends at the
number of positions the server holds for the trip. Reports left over from an
earlier trip are uploaded too, but don't change this trip's counter.

### Check 3b: The sign-in renews itself during a trip

The app trades its refresh token for a new access token a minute before the
access token expires, and again after a `401`. This check shortens the access
token's life to two minutes and makes the one on the phone invalid, then
watches the app keep reporting without the driver doing anything.

1. With the trip still running, restart the server with two-minute access
   tokens and a **new** `JWT_SECRET`. The new secret makes the phone's access
   token invalid at once. Refresh tokens live in the database, so the phone's
   still works.

   ```bash
   kill $(lsof -nP -iTCP:$PORT -sTCP:LISTEN -t)
   export JWT_SECRET=$(openssl rand -hex 32) ACCESS_TOKEN_TTL=2m
   go run ./cmd/server > /tmp/vt-server.log 2>&1 &
   ```

2. Watch the reports and the refreshes for about ten minutes:

   ```bash
   grep -E '"path":"/api/v1/(locations|auth/refresh)"|"msg":"refresh' /tmp/vt-server.log
   ```

**Expected outcome:** the first report after the restart gets a `401`, followed
at once by `refresh token rotated` and the same report again, answered `201`.
After that, `refresh token rotated` appears about once a minute, every
`/api/v1/locations` is answered `201`, and there is no other `401`. The app
never shows **Signed out**, and its counter of sent reports keeps climbing. (A
rare `429` is the server's limit of one report per 5 seconds, #171: a report
held back by a slow refresh can arrive close behind the next one.)

3. Deactivate the driver: open `$BASE/admin` in a browser and sign in as
   `admin@test.com` again (the new secret ended that session too), then on
   **Drivers and users** click **Deactivate** on the driver's row and confirm.

**Expected outcome:** within about two minutes, when the access token on the
phone runs out, **Signed out** takes the status card's place: "Reports have
stopped. Your trip is still open." Deactivating deleted the driver's refresh
tokens, so in the token's last minute the log shows each early refresh refused
(`refresh: unknown token presented`) while reports still get `201`. Once the
token expires, a report gets `401`, the refresh is refused once more, and every
report after that gets `401` with no refresh.

4. Click **Activate** on the same row. On the phone, tap **Sign in** on the
   card and sign in as the driver.

**Expected outcome:** back on the Tracking screen with the same trip, and
reports reach the server again. The rest of the checks run the same with
two-minute tokens, so leave `ACCESS_TOKEN_TTL` set.

### Check 4 — Swiping the app away doesn't stop tracking

1. Remove the app from Recents (swipe away). On some emulator builds the
   fling gesture is unreliable; an equivalent is:

   ```bash
   adb shell dumpsys activity activities | grep -i taskId   # find the app's task id
   adb shell am stack remove <taskId>
   ```

2. Confirm the service and notification are still present:

   ```bash
   adb shell dumpsys activity services LocationTrackingService   # should show the service, not empty
   adb shell cmd notification list | grep vehicletracker         # should show one entry
   ```

3. Query the feed twice, ~10-15 seconds apart, and confirm the timestamp
   advances between calls.

**Expected outcome:** the foreground service and its notification survive
task removal (this is the point of running as a foreground service), and
location fixes keep arriving at the server the whole time. Relaunching the
app should rehydrate directly to the Tracking screen (active trip state is
persisted), with **no** Resume prompt: the service never stopped, so there
is nothing to resume. A prompt here is a bug: it would interrupt every healthy
shift whose driver reopens the app.

### Check 4b — A force-stopped trip asks before resuming

Unlike swiping the app away, a force-stop kills the service too, and Android
does not restart a force-stopped app's services. The trip is still stored on
the phone and still open on the server, but nothing is reporting it, so the app
asks the driver instead of carrying on as if it were.

1. Force-stop the app and confirm the service is gone:

   ```bash
   adb shell am force-stop org.onebusaway.vehicletracker
   adb shell dumpsys activity services LocationTrackingService   # should be empty
   ```

2. Relaunch the app from the launcher.

**Expected outcome:** a spinner for about two seconds (the app gives a service
that the system is restarting that long to announce itself), then **Resume your
trip?**: "The app closed while this trip was running. Reports are paused until
you choose.", and a card with the route's badge, where the run is headed, the
run's start time, `Vehicle bus-1`, and how long ago the trip started and at what
time. Under it, a green **Resume trip** button and an outlined **End trip**. The
service stays stopped while the prompt is up.

3. Tap **Resume trip**.

**Expected outcome:** the Tracking screen, with the trip duration still counted
from the original start and the status card back. Location reports reach the
server again, and there is **no** second `POST /api/v1/trips/start`: the trip
was never ended on the server, so resuming does not start it again (a second
start would be refused with a 409). Count the starts in the server log before
tapping **Resume trip** and again after; the number does not change:

```bash
grep -c '"path":"/api/v1/trips/start"' /tmp/vt-server.log
```

**End trip** on the same prompt is the other way out. It takes the same path as
**End trip** in Check 5, so Check 5 covers it: to run it from here instead,
force-stop and relaunch again and tap **End trip**. If the server does not
confirm the end, the prompt says so above its buttons, which become **Try
again** and **End on this phone**, with **Don't end the trip** (or Back) under
them to go back to **Resume**.

### Check 4c: A reboot or an app update during a trip

Neither a reboot nor an update of the app leaves the tracking service running,
and Android restarts it after neither. The app hears both and starts reporting
again by itself when location is allowed **all the time**. Without that, or for
a trip started 12 hours ago or more, it posts **Reports paused** instead, and
the driver carries on from **Resume your trip?** as in Check 4b.

On a physical phone, run `adb reverse tcp:$PORT tcp:$PORT` again after each
boot. Before each step, count the starts in the server log as in Check 4b.

1. With the trip running and location allowed **all the time**, restart the
   phone, unlock it, and don't open the app:

   ```bash
   adb reboot
   adb wait-for-device shell 'while [ "$(getprop sys.boot_completed)" != 1 ]; do sleep 1; done'
   adb shell input keyevent 82                  # unlocks a phone with no PIN
   adb logcat -d -s RestartTracking
   ```

**Expected outcome:** the log shows
`android.intent.action.BOOT_COMPLETED: Started` and the tracking notification
is back. Reports reach the server again within about two minutes, and there is
**no** second `POST /api/v1/trips/start`. Opening the app shows the Tracking
screen, not **Resume**.

2. Install the same build over itself while the trip is running (from
   `android/`):

   ```bash
   adb install -r app/build/outputs/apk/debug/app-debug.apk
   ```

**Expected outcome:** `android.intent.action.MY_PACKAGE_REPLACED: Started` in
the same log, and reports carry on as in step 1.

3. Force-stop the app as in Check 4b, then in Android's settings for the app
   change location to **Allow only while using the app**. Open the app, tap
   **Resume trip**, and restart and unlock the phone as in step 1, again
   without opening the app.

**Expected outcome:** `BOOT_COMPLETED: AskedDriver`, after
`Not restarting without background location`. The app has not crashed
(`adb logcat -d -b crash` shows nothing from it), no service is running
(`adb shell dumpsys activity services LocationTrackingService` is empty), and a
**Reports paused** notification, "Open the app to keep reporting.", has made a
sound. Tapping it opens **Resume your trip?**. An update in this state (step 2)
ends the same way.

4. Set location back to **all the time** and resume the trip. Turn off
   automatic date and time in Android's settings, move the clock 13 hours ahead,
   and restart and unlock the phone.

**Expected outcome:** `BOOT_COMPLETED: AskedDriver`, after
`Not restarting a trip started …s ago`, and **Reports paused**: a trip that old
was most likely left open, so the app does not put the phone back on the feed
without the driver. Set the clock back and turn automatic time on again before
tapping **Resume trip**, or the server refuses the reports for the clock.

Three things this check cannot change. Reporting starts again only once the
phone has been unlocked after it started: until then Android keeps the trip's
storage locked. A force-stopped app hears neither broadcast until it is opened
again, so after a force-stop, even a reboot leaves the trip waiting for
**Resume** (Check 4b). From Android 15, opening it delivers the
`BOOT_COMPLETED` it missed; the app is in front by then, so the log shows
`AppInFront` and the choice stays with **Resume**. And on Android 13 and later,
with notifications refused, **Reports paused** cannot be shown, so nothing
tells the driver until they open the app.

### Check 4d: Taking away "all the time" during a trip

Taking background location away kills the app, and Android starts the tracking
service again by itself. From Android 14, Android can refuse that restart
location access, as it does after a reboot or an update restarted reporting
(Check 4c). Android 11 to 13 let the same restart run without location
instead, and the app asks Android whether it has any. Either way the app then
posts **Reports paused** and stops the service.

1. With the trip reporting after an update as in Check 4c step 2, and the app
   not opened since, take background location away (the same as choosing
   **Allow only while using the app** in Android's settings for the app):

   ```bash
   adb shell pm revoke org.onebusaway.vehicletracker android.permission.ACCESS_BACKGROUND_LOCATION
   adb logcat -d -s LocationTrackingService
   ```

**Expected outcome:** within a few seconds the log shows
`Android refused the tracking service a permission it needs` (on Android 11 to
13, `Not reporting from a restart without location`), once. The app
has not crashed (`adb logcat -d -b crash` shows nothing from it), no service is
running (`adb shell dumpsys activity services LocationTrackingService` is
empty), and **Reports paused**, "Open the app to keep reporting.", has made a
sound. Tapping it opens **Resume your trip?**, and **Resume trip** brings the
reports back with location only while using the app, with no second
`POST /api/v1/trips/start`.

For a trip started or resumed in the app, Android 12L and 16 let the restart
keep location and reports carry on; Android may refuse it on other versions,
which ends as above. Nothing crashes either way.

**Seen on** Google APIs emulators, API 32 (Android 12L) and API 36 (Android
16), as above: the log line once, nothing in the crash buffer and no "did not
then call startForeground" a minute later, **Reports paused** made a sound, and
**Resume trip** brought the reports back with no second
`POST /api/v1/trips/start`. On API 32, a trip last resumed in the app kept
reporting through the same revoke.

### Check 4e: A restore from backup, then Resume, then Sign in

Android's backup keeps the stored trip but leaves the session out
(`backup_rules.xml` and `data_extraction_rules.xml`), so a phone restored or
moved mid-trip knows a trip is open but has nobody signed in. Resume asks for a
sign-in to the trip's own server before it reports anything.

This uses the emulator's local backup transport. Before you start, note the
transport `adb shell bmgr list transports` marks with `*`, and whether
`adb shell bmgr enabled` says backups are on. Afterwards, put both back:

```bash
adb shell bmgr transport <the one marked *>
adb shell bmgr enable false   # only if backups were off before
```

1. With the trip running, back the app up:

   ```bash
   adb shell bmgr enable true
   adb shell bmgr transport com.android.localtransport/.LocalTransport
   adb shell bmgr backupnow org.onebusaway.vehicletracker
   # Package org.onebusaway.vehicletracker with result: Success
   ```

2. Uninstall the app and install the same build again (from `android/`). The
   install restores the backup by itself (`restoreAtInstall` in
   `adb logcat -d -s BackupManagerService`) but gives back none of the app's
   permissions, so grant them again before opening it:

   ```bash
   adb uninstall org.onebusaway.vehicletracker
   adb install app/build/outputs/apk/debug/app-debug.apk
   adb shell run-as org.onebusaway.vehicletracker ls files/datastore   # trip_state, no session
   for p in ACCESS_FINE_LOCATION ACCESS_COARSE_LOCATION ACCESS_BACKGROUND_LOCATION POST_NOTIFICATIONS; do
     adb shell pm grant org.onebusaway.vehicletracker android.permission.$p   # the last from Android 13
   done
   ```

3. Open the app.

**Expected outcome:** **Resume your trip?** with the trip's card, as in Check
4b, though nobody is signed in.

4. Tap **Resume trip**.

**Expected outcome:** **Sign in again**, under **Your trip is still open**. The
trip's server is on a line of its own (`Server 10.0.2.2:8081`), not in a field,
so it can't be changed. Email is empty: it was kept with the session.

5. Sign in as `driver@example.com` / `driverpass123` with **Sign in and keep
   reporting**, then tap **Resume trip** again.

**Expected outcome:** Sign in goes back to **Resume your trip?**, and **Resume
trip** opens Tracking. Reports reach the server again on the same trip, with no
second `POST /api/v1/trips/start` (count as in Check 4b).

**Seen on** the API 36 Google APIs emulator (Android 16), as above at every
step.

### Check 5 — Ending the trip stops everything and the vehicle drops from the feed

1. Reopen the app (if not already open) and tap **End trip** on the trip bar.
2. Confirm in the dialog: **End this trip?**, which names route 1 and the run's
   start time and says how many reports were sent.

**Expected outcome, immediately** (the same from **End trip** on the resume
prompt):
- `POST /api/v1/trips/end` in the server log, answered `200`.
- The app navigates back to the start of the picker (the session token is
  still fresh, so there's no need to log in again) — the route list, since a
  driver with one assigned vehicle skips the vehicle list. After a trip that
  came to its last stop it is the run list instead (Check 5e).
- The notification is gone: `adb shell cmd notification list | grep
  vehicletracker` returns nothing.
- The service is stopped: `adb shell dumpsys activity services
  LocationTrackingService` returns nothing.
- The trip's geometry is gone: `adb shell run-as
  org.onebusaway.vehicletracker ls files` no longer lists
  `active_trip_geometry.json`.

**Expected outcome, after the staleness window:** the server's
`STALENESS_THRESHOLD` (default 5 minutes; `docker-compose.yml` sets it
explicitly) excludes points older than the threshold from the feed. Poll the
feed every 20-30 seconds after the trip's last report:

```bash
curl -s "$BASE/gtfs-rt/vehicle-positions?format=json"
```

The vehicle's entity should disappear from `entity[]` once its last report
ages past the threshold (around 5 minutes with the default configuration).

### Check 5b: The offline map in Settings

Run this after Check 5, with the map from Check 2d on the phone, its file still
served, and airplane mode off.

1. Tap the account button, then **Offline map** under **This phone**.

   **Expected outcome:** the row said **Ready** and the file's size. The page
   shows the map's picture over **Ready**, "Tracking has streets with no
   connection", then **Size**, **Fetched** (today) and **Last checked**
   (**Today** and a time), **Get it again** and **Delete from this phone**.

2. Tap **Get it again**.

   **Expected outcome:** **Downloading** and a percentage, how much of the file
   has come, and a bar, then **Ready** again. The `http.server` from Check 2d
   logs a `GET /smoke.pmtiles` answered `200`.

3. Tap **Delete from this phone**: "Delete the map?" with "Tracking then shows
   the route and its stops without streets, until you get the map again." Tap
   **Delete**.

   **Expected outcome:** **Not on this phone**, "You deleted it", and **Get the
   map**. The map's directory holds only its record:

   ```bash
   adb shell run-as org.onebusaway.vehicletracker ls no_backup/map
   # map.json
   ```

   Force-stop the app and open it again: Settings still says **Not on this
   phone**, and `http.server` logs no new request for the file.

4. Tap **Get the map**.

   **Expected outcome:** it downloads as in step 2, and the page says **Ready**.

### Check 5c: Change password

Changing the password signs out every other phone signed in as the driver,
and this one stays signed in. Sign in once more with curl, as the other phone:

```bash
OTHER_REFRESH=$(curl -s -X POST $BASE/api/v1/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"email":"driver@example.com","password":"driverpass123"}' \
  | python3 -c 'import sys,json;print(json.load(sys.stdin)["refresh_token"])')
```

1. Tap the account button, then **Change password** under **Account**.

   **Expected outcome:** three password fields, each with an eye, "At least 8
   characters" under the second, and "Other phones signed in as you are signed
   out. This one stays signed in." under them. **Change password** at the foot
   is grey until all three hold something.

2. Type `wrong-pass` as the current password, `newpass123` twice, and tap
   **Change password**.

   **Expected outcome:** "That's not your current password." under the first
   field. Type `driverpass123` there instead, `short` and `shorter` in the
   other two, and tap again: "Use at least 8 characters." and "The two new
   passwords don't match." under them, and nothing is sent.

3. Type `newpass123` in both new fields and tap **Change password**.

   **Expected outcome:** **Changing password** with a spinner while it is out,
   and Back does nothing. Then the page goes back to **Settings**, which says
   "Password changed. Other phones were signed out." at its foot. The other
   phone is signed out, and this one is not: tap **Privacy**, and the server
   log shows a `401` on `/api/v1/agency`, then a refresh and the same request
   again with `200`.

   ```bash
   curl -s -o /dev/null -w '%{http_code}\n' -X POST $BASE/api/v1/auth/refresh \
     -H 'Content-Type: application/json' -d "{\"refresh_token\":\"$OTHER_REFRESH\"}"
   # 401
   ```

4. Put the password back for the other checks: change it again from
   `newpass123` to `driverpass123`.

### Check 5d: My trips

Run this after Check 5, so the driver has ended a trip or two.

1. Tap the account button, then **My trips** under **Account**.

   **Expected outcome:** the trips ended in the checks before, newest first
   under **Today**. Each row has the route's badge, the headsign, and when it
   started and ended in the phone's time zone with the vehicle, as "8:00 AM to
   8:10 AM · Vehicle bus-1". A tap on a row opens nothing, and a trip still
   running is not listed.

2. Give the driver more than a page of trips, each started and ended at once,
   then pull the list down:

   ```bash
   DRIVER_TOKEN=$(curl -s -X POST $BASE/api/v1/auth/login \
     -H 'Content-Type: application/json' \
     -d '{"email":"driver@example.com","password":"driverpass123"}' \
     | python3 -c 'import sys,json;print(json.load(sys.stdin)["token"])')
   for i in $(seq 60); do
     ID=$(curl -s -X POST $BASE/api/v1/trips/start -H "Authorization: Bearer $DRIVER_TOKEN" \
       -H 'Content-Type: application/json' -d '{"vehicle_id":"bus-1","route_id":"R1","gtfs_trip_id":"T1"}' \
       | python3 -c 'import sys,json;print(json.load(sys.stdin)["id"])')
     curl -s -o /dev/null -X POST $BASE/api/v1/trips/end -H "Authorization: Bearer $DRIVER_TOKEN" \
       -H 'Content-Type: application/json' -d "{\"trip_id\":$ID}"
   done
   ```

   **Expected outcome:** the 60 new trips on top. Scroll to the end: a spinner,
   then the rest, with no trip twice. The server log shows two
   `GET /api/v1/trips`, the second as the list reached its end.

3. Turn networking off as in Check 3 and pull the list down.

   **Expected outcome:** "Couldn't load your trips" with **Try again** over
   the list, which stays. Turn networking back on and tap **Try again**: the
   banner goes.

### Check 5e: The last stop offers End trip, then the next run

Restart the server on the fixture copy from Check 2b, made again so that `T1`
starts 15 minutes from now, with route 1's other run, `T4`, moved to leave 15
minutes after `T1` ends. Do this before 23:00 Pacific, so that `T4` does not wrap
past midnight either:

```bash
read N1 N2 < <(python3 -c 'from datetime import datetime, timedelta
from zoneinfo import ZoneInfo
t = datetime.now(ZoneInfo("America/Los_Angeles")).replace(second=0) + timedelta(minutes=40)
print(*[(t + timedelta(minutes=m)).strftime("%H:%M:00") for m in (0, 10)])')
sed -i.bak -e "s/^T4,10:00:00,10:00:00,/T4,$N1,$N1,/" \
           -e "s/^T4,10:10:00,10:10:00,/T4,$N2,$N2,/" /tmp/vt-fixture/stop_times.txt
(cd /tmp/vt-fixture && zip -q ../vt-fixture-now.zip stop_times.txt)
```

1. Start `T1`, and with the vehicle still at its last stop from an earlier check
   (`adb emu geo fix -122.3300 47.6090`) wait for a report to be sent.

   **Expected outcome:** no card. The trip has yet to be driven.

2. Drive it, waiting 10 seconds after each fix: `47.6000`, `47.6045`, `47.6085`,
   which is 55 m short of ST3, then `47.6090`.

   **Expected outcome:** nothing until the last fix. Then **You've reached the
   last stop** comes up under the status card with **Keep going** and **End
   trip**, with no sound. The status card names ST3 without **Next**. The map does
   not move.

3. Turn the phone on its side and back, then tap **Keep going**. Go Home, and
   open the app from its notification.

   **Expected outcome:** the card is there both ways up, with its buttons beside
   the title when sideways. **Keep going** closes it, and it stays closed.

4. Close the app as Android does when the phone runs short of memory, open it
   again, and tap **Resume trip** if it asks:

   ```bash
   adb shell 'run-as org.onebusaway.vehicletracker kill -9 $(pidof org.onebusaway.vehicletracker)'
   ```

   **Expected outcome:** Tracking is back on `T1`, and the card stays closed.

5. Send `47.6000`, away from the last stop, tap **End trip** on the trip bar and
   confirm.

   **Expected outcome:** **End this trip?** asks as in Check 5. Then **Choose a
   run** opens for route 1 and the same vehicle, with **Next** on `T4`'s time and
   not on `T1`. Back opens **Choose a route**, and Back again **Choose your
   vehicle**, which stays open with its one vehicle on it.

6. Go back to **Choose a run** and start `T4`. Send `47.6000`, then `47.6090`, and
   tap **End trip** on the card.

   **Expected outcome:** the trip ends with no question, and **Choose a run**
   opens again. With networking off, **Trip not ended yet** comes up as from the
   trip bar.

### Check 6 — The server refuses to start without a schedule

Drivers pick their route and run from the schedule, so the server does not run
without one. It checks before it touches the database, so the failure is
immediate: no migration runs and nothing listens on `$PORT`.

1. Stop the server from step 1 and start it again with everything the same
   **except** the fixture:

   ```bash
   kill $(lsof -nP -iTCP:$PORT -sTCP:LISTEN -t)
   unset GTFS_STATIC_URL
   go run ./cmd/server > /tmp/vt-server-noschedule.log 2>&1; echo "exit $?"
   # exit 1
   cat /tmp/vt-server-noschedule.log
   # {"time":"...","level":"ERROR","msg":"refusing to start: drivers pick their route and run from a GTFS schedule, and none is configured","error":"GTFS_STATIC_URL must be set to a GTFS static zip, as an http(s):// URL or a local file path"}
   # exit status 1
   curl -s $BASE/health || echo "nothing listening"
   # nothing listening
   ```

   That `ERROR` line is the only thing the server logs (`exit status 1` is
   `go run` reporting it). There is no `gtfs: loaded schedule`, because the
   server stopped before opening the database.

2. Force-stop and relaunch the app.

**Expected outcome:** to the app, a server that refused to start is simply a
server that is down. **Choose your vehicle** reads "Couldn't load your vehicles"
with a **Try again** button. The route picker's "No schedule on this server
yet" message does not appear: only a server that is running without a
catalog (a build from before the schedule was required) can produce it.

3. Put the fixture back and start the server again, then tap **Try again**:

   ```bash
   export GTFS_STATIC_URL=internal/rider/testdata/fixture.zip
   go run ./cmd/server > /tmp/vt-server.log 2>&1 &
   ```

   The vehicle list loads again, and from there **Choose a route** lists
   `1 Straight` and `2 Loop` as in Check 1.

## Cleanup

```bash
kill $(lsof -nP -iTCP:$PORT -sTCP:LISTEN -t)
docker rm -f vt-smoke-db
```

The database lives only inside that container, so removing it takes the smoke
test's users, vehicles and trips with it.
