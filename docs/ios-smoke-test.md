# iOS Driver App — Manual E2E Smoke Test

This is a manual, step-by-step procedure for exercising the iOS driver app
against a real local server and the iOS Simulator (or a physical iPhone) end
to end. It complements the automated suites (`make test` for the server,
`xcodebuild test` for the app) — those check units of behaviour in isolation;
this checks that the whole system works together: sign-in, the vehicle/route/
trip pickers, location permission, GPS capture, adherence on the map, network
loss, relaunch, and the trip lifecycle, as seen through both the app UI and
the GTFS-RT feed.

Run it before cutting a build for a pilot, and after any change that touches
auth, `TripSession`, the location reporter, or the trip lifecycle.

Every command below was run live against the server in this repo while
writing this doc.

## Prerequisites

- Docker + Docker Compose (Postgres)
- Go toolchain (the server runs from source with `go run ./cmd/server`)
- `curl` and `python3`
- Xcode 27 with an iOS simulator on the iOS 26.4 runtime or newer, **or** a
  physical iPhone. This app is iPhone-only and targets iOS 26.4.
- If the `.xcodeproj` is missing, generate it: `cd ios/VehicleTracker &&
  xcodegen generate`.

Two environment notes for the commands below:

- **Xcode 27:** export the toolchain before any `xcodebuild`/`simctl`, and
  always pass `-collect-test-diagnostics never` to `xcodebuild test` (without
  it, when a test fails Xcode 27 first collects diagnostics such as a
  sysdiagnose, which can hold the command ten minutes or more after the tests
  finish).

  The Xcode's name differs from Mac to Mac (`Xcode.app`, `Xcode-27.1.0.app`,
  ...). The first line lists every Xcode on this Mac with its version; put the
  path of the 27 one in `DEVELOPER_DIR`.

  ```bash
  mdfind 'kMDItemCFBundleIdentifier == "com.apple.dt.Xcode"' | while read -r x; do echo "$(defaults read "$x/Contents/Info" CFBundleShortVersionString)  $x"; done
  export DEVELOPER_DIR=/Applications/Xcode.app/Contents/Developer   # your Xcode 27
  xcodebuild -version   # Xcode 27.x
  # The newest available iPhone simulator on iOS 26.4 or later — anything
  # older cannot run this app. Picking the first iPhone in the list is not
  # enough: `simctl` also lists devices on older runtimes.
  export UDID=$(xcrun simctl list devices available -j | python3 -c 'import json,sys; p="com.apple.CoreSimulator.SimRuntime.iOS-"; v=lambda r:[int(n) for n in r[len(p):].split("-")]; c=sorted((v(r), d["udid"]) for r,ds in json.load(sys.stdin)["devices"].items() if r.startswith(p) and v(r)>=[26,4] for d in ds if d.get("isAvailable") and "iPhone" in d["name"]); print(c[-1][1] if c else "")')
  test -n "$UDID" || echo "no iOS 26.4+ iPhone simulator; see docs/development.md"
  ```

  `docs/development.md` creates a `VehicleTracker iPhone` device on the iOS 27
  runtime; if you made one, `UDID=$(xcrun simctl list devices available |
  sed -n 's/.*VehicleTracker iPhone (\([0-9A-F-]\{36\}\)).*/\1/p' | head -1)`
  names it directly.

- **Ports.** The obvious defaults are often already taken on a development
  Mac: Postgres.app (or any other local Postgres) owns `127.0.0.1:5432`, so
  `docker compose up -d db` fails to publish its port, and some other
  container may hold `8080`. Check both before you start:

  ```bash
  lsof -nP -iTCP:5432 -sTCP:LISTEN
  lsof -nP -iTCP:8080 -sTCP:LISTEN
  ```

  Step 1 below therefore runs Postgres on host port **5433** and the server on
  **8081** — that is the combination the reference run used, and it works
  whether or not 5432/8080 are free. If they are free on your machine you can
  use `docker compose up -d db` with `…@127.0.0.1:5432/…` and `PORT=8080`
  instead; every later command goes through `$BASE`, so only step 1 changes.

  A third option is to skip the published port and dial the container's own
  address:
  `DBIP=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' $(docker compose ps -q db))`
  — but under OrbStack that address was **not** routable from the host
  (`dial tcp 192.168.215.2:5432: connect: no route to host`), so the extra
  published port is the reliable choice.

### 1. Start the server with the GTFS fixture

The server does not start without a schedule in `GTFS_STATIC_URL`, and serves
the driver catalog (`/api/v1/gtfs/...`) from it — rider mode does not have to
be on. Use the repo's test fixture, which contains route `R1` ("1 Straight")
and trip `T1`: a straight 1 km run due north with stops `ST1`/`ST2`/`ST3` at
0 / 500 / 1001 m, scheduled 08:00 / 08:05 / 08:10 America/Los_Angeles on
weekdays. On a Sunday in Los Angeles nothing runs, and **Choose a run** is
empty.

From the repo root (see [`docs/development.md`](development.md#local-server-run-without-docker-server-container)
for the full "Local Server Run" recipe):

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

go run ./cmd/server > /tmp/vt-server.log 2>&1 &
sleep 20
export BASE=http://localhost:$PORT
curl -s $BASE/health
# {"status":"ok"}
```

Migrations run at startup. The log should show
`gtfs: loaded schedule ... routes=2 trips=4` and
`bootstrapped initial admin user`.

### 2. The admin user

`ADMIN_BOOTSTRAP_EMAIL` / `ADMIN_BOOTSTRAP_PASSWORD` create the admin on the
first boot of an empty database. Log in and keep the token:

```bash
ADMIN_TOKEN=$(curl -s -X POST $BASE/api/v1/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"email":"admin@test.com","password":"password123"}' \
  | python3 -c 'import sys,json;print(json.load(sys.stdin)["token"])')
```

(`docker compose exec -T db psql -U postgres -d vehicle_positions <
seed_dev.sql` seeds `admin@test.com` / `password` instead, if you would
rather not use the bootstrap variables.)

### 3. Seed a driver, a vehicle, and the assignment

```bash
USER_ID=$(curl -s -X POST $BASE/api/v1/admin/users \
  -H "Authorization: Bearer $ADMIN_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name":"Test Driver","email":"driver@example.com","password":"driverpass123","role":"driver"}' \
  | python3 -c 'import sys,json;print(json.load(sys.stdin)["id"])')

curl -s -X POST $BASE/api/v1/admin/vehicles \
  -H "Authorization: Bearer $ADMIN_TOKEN" -H 'Content-Type: application/json' \
  -d '{"id":"bus-1","label":"Bus 1","agency_tag":"demo-agency"}'

curl -s -X POST $BASE/api/v1/admin/assignments \
  -H "Authorization: Bearer $ADMIN_TOKEN" -H 'Content-Type: application/json' \
  -d "{\"user_id\":$USER_ID,\"vehicle_id\":\"bus-1\"}"
```

Sanity-check as the driver — the vehicle and both routes must come back:

```bash
DRIVER_TOKEN=$(curl -s -X POST $BASE/api/v1/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"email":"driver@example.com","password":"driverpass123"}' \
  | python3 -c 'import sys,json;print(json.load(sys.stdin)["token"])')

curl -s $BASE/api/v1/vehicles     -H "Authorization: Bearer $DRIVER_TOKEN"
# [{"id":"bus-1","label":"Bus 1",...}]
curl -s $BASE/api/v1/gtfs/routes  -H "Authorization: Bearer $DRIVER_TOKEN"
# {"routes":[{"id":"R2",...,"long_name":"Loop",...},{"id":"R1",...,"long_name":"Straight",...}]}
```

### 4. Build and install the app

```bash
cd ios/VehicleTracker
xcodebuild build -project VehicleTracker.xcodeproj -scheme VehicleTracker \
  -destination "id=$UDID" -derivedDataPath build 2>&1 | tail -3
xcrun simctl install "$UDID" build/Build/Products/Debug-iphonesimulator/VehicleTracker.app
```

The app embeds a widget extension, `VehicleTrackerWidgets`, which draws the
trip's Live Activity. Its bundle id is the app's plus `.widgets`
(`org.onebusaway.vehicletracker.widgets`). The simulator needs nothing more;
an agency signing the app for devices needs a second App ID for it, under the
same team.

Grant location **before** launching, so the When-In-Use prompt never appears:

```bash
xcrun simctl privacy "$UDID" grant location org.onebusaway.vehicletracker
```

Then launch. Either drive the UI by hand (sign in at `$BASE` —
`http://localhost:8081` for the ports above — with `driver@example.com` /
`driverpass123`, pick `bus-1`, route `1 Straight`, run `T1`) —

```bash
xcrun simctl launch "$UDID" org.onebusaway.vehicletracker
```

— or take the **debug launch-argument shortcut**, which signs in and starts the
trip without a single tap. It is compiled into DEBUG builds only
(`App/DebugAutoStart.swift`); a release build ignores the arguments:

```bash
xcrun simctl launch "$UDID" org.onebusaway.vehicletracker \
  -autoServer "$BASE" \
  -autoEmail driver@example.com \
  -autoPassword driverpass123 \
  -autoVehicle bus-1 \
  -autoTrip T1
```

The auto-start only runs from a signed-out or idle session: if a stored trip
makes the app open **Resume your trip?**, tap **Resume trip** (or **End
trip**) rather than expecting the arguments to start a second one.

Plain HTTP is refused except to `localhost`, `127.0.0.1` or a `.local` host
(`Model/ServerURLPolicy.swift`). On a physical iPhone, put the Mac on the same
network and use `https://` or a `.local` hostname.

App-side logging, when something does not add up:

```bash
xcrun simctl spawn "$UDID" log stream --predicate 'subsystem == "org.onebusaway.vehicletracker"'
```

### 5. GPS playback

Drive the fixture's straight route north at 8 m/s — about two minutes from
ST1 to ST3:

```bash
xcrun simctl location "$UDID" start --speed=8 --interval=1 \
  47.6000,-122.3300 47.6090,-122.3300
```

Stop it again with `xcrun simctl location "$UDID" clear`. When the route runs
out of waypoints the simulator stops delivering fixes and the line **No GPS
signal · Position paused** correctly appears under the status card.

On the Xcode 27.0 release candidate this playback stopped after a few fixes;
on 27.1 it runs the whole route. If it stops early, set the points yourself,
one a second, which takes a little longer than the playback:

```bash
for i in $(seq 0 125); do
  xcrun simctl location "$UDID" set "$(awk -v i=$i 'BEGIN { printf "%.6f", 47.6 + i * 0.000072 }'),-122.3300"
  sleep 1
done
```

For a run from Xcode instead, `ios/VehicleTracker/gpx/fixture-t1.gpx` holds the
same three waypoints for **Debug → Simulate Location → Add GPX File to
Project…**. It lives outside `Resources/`, which XcodeGen treats as a resource
folder — a GPX left in there would be copied into the app bundle.

## The checks

Run these in order against a single trip; check 5 ends it.

### Check 1 — Sign in → vehicle → route → run → tracking

1. Launch the app. **Sign in** shows the app's icon, "Use your driver account
   for this agency.", a **Server address** field, **Email** and **Password**
   with an eye that shows and hides it. Type `$BASE`, `driver@example.com` and
   `driverpass123`, and tap **Sign in** (or use the auto-start arguments). The
   button reads **Signing in** beside a spinner until the server answers.
2. With exactly one assigned vehicle the app skips **Choose your vehicle**
   and opens the routes. Tap Back to see it: one tile, `bus-1` with `Bus 1`
   under it, under **All vehicles**. Tap the tile's star: the tile moves under
   **Favorites** and the star fills. Relaunch the app: the star is still
   filled. Tap the tile, then route **1 Straight**. **Choose a run** shows
   the day's runs as a board under **Vehicle bus-1 · Route 1**, with the
   service day in words, big start times, a green line at now and a **Now**
   or **Next** tag; the board opens at the run just gone. Here, before you tap
   a run, run Check 1c below, which carries on with Check 1 and leaves **Always
   on** and **North up** chosen. Tap the **8:00 AM** run (T1): a popover asks
   **Start the 8:00 AM run?** with "Route 1 to North on vehicle bus-1." Tap
   **Start trip**: the row shows a spinner, the other rows dim, and Back is
   hidden until the server answers.

**Expected outcome:** the Tracking screen appears. The map fills the screen
and shows the R1 shape drawn in the route colour (`0077C0`) with its three
stops. Before the first fix a grey status card at the top reads **Waiting for
GPS**, **From Stop ST1**, and the run's start time with `Bus 1`. The trip
sheet at the bottom shows the route badge `1`, the headsign "North", the
running time with **0 sent**, and **End trip**.

Check 1c, from the run screen, left **Always on** and **North up** chosen. Drive
the route backwards, which turns the map round unless north is up:

```bash
xcrun simctl location "$UDID" start --speed=8 --interval=1 \
  47.6090,-122.3300 47.6000,-122.3300
```

The map keeps north at the top, with `Stop ST3` above the vehicle, the vehicle
in the middle of what the status card and the trip sheet leave uncovered, and
its arrow pointing down. On an iPhone that isn't charging, the screen stays on
past its Auto-Lock time. Then stop the route (`xcrun simctl location "$UDID"
clear`), tap **End trip** and confirm, and tap **OK** on the sheet after a
driver's first trip. Under **During a trip** put **On while charging** and
**The way you drive** back, and start the run again for the checks that follow.

### Check 1b: A setup link fills in the server

Steps 1 to 4 need the sign-in screen, so run them on a fresh install, before
signing in at Check 1. They end with the server filled in for that sign-in.
Step 5 runs once Check 1 has signed in. Each `simctl openurl` first shows
iOS's own prompt, "Open in "OBA Vehicle Tracker"?": tap **Open**. The link
carries the server address percent-encoded:

```bash
LINK="obavehicletracker://setup?server=$(python3 -c 'import sys, urllib.parse; print(urllib.parse.quote(sys.argv[1], safe=""))' "$BASE")"
```

1. Open a link to an address with user info, which reads as `localhost` but
   goes to `evil.example`:

   ```bash
   xcrun simctl openurl "$UDID" "obavehicletracker://setup?server=http%3A%2F%2Flocalhost%40evil.example"
   ```

   **Expected outcome:** "This link does not contain a server address the app
   can use." The Server field doesn't change.

2. Set the server the way device management does, then relaunch. `defaults`
   has to name the app's preferences file by its path: given only the bundle
   id, it writes to the simulator's own preferences, which the app never
   reads. The path changes when the app is reinstalled, so look it up each
   time:

   ```bash
   PREFS="$(xcrun simctl get_app_container "$UDID" org.onebusaway.vehicletracker data)/Library/Preferences/org.onebusaway.vehicletracker"
   xcrun simctl terminate "$UDID" org.onebusaway.vehicletracker
   xcrun simctl spawn "$UDID" defaults write "$PREFS" \
     com.apple.configuration.managed -dict server_url "$BASE"
   xcrun simctl launch "$UDID" org.onebusaway.vehicletracker
   ```

   **Expected outcome:** the Server field shows `$BASE` greyed out, with "Set
   by your agency." under it. Opening `$LINK` gives "Your agency sets the
   server on this phone."

3. Remove the setting and relaunch:

   ```bash
   xcrun simctl terminate "$UDID" org.onebusaway.vehicletracker
   xcrun simctl spawn "$UDID" defaults delete "$PREFS" com.apple.configuration.managed
   xcrun simctl launch "$UDID" org.onebusaway.vehicletracker
   ```

   **Expected outcome:** the field can be edited again, and it is empty.

4. Open the link: `xcrun simctl openurl "$UDID" "$LINK"`.

   **Expected outcome:** an alert titled **"Use localhost?"** with "Only
   continue if your agency sent you this link." Tap **Use this server**: the
   Server field shows `$BASE`.

   Relaunch the app without signing in. The field is empty again: the address
   is saved only by a sign-in. Open `$LINK` and tap **Use this server** once
   more, then sign in as Check 1 says.

5. Once Check 1 has signed in, open `$LINK` again.

   **Expected outcome:** "This phone is signed in to localhost. The link was
   not used." Tap **OK**: the trip carries on.

### Check 1c: Sign out from any step

Run this at Check 1's run screen, before you tap **T1**. It ends signed in as
the same driver, so Check 1 carries on from there. First add a second driver
with no vehicle, and sign the first driver in once more with curl, which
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

1. On the run screen, tap the account button (the person at the top right).

   **Expected outcome:** **Settings** says **Not ready to report** and "The app
   asks for location when you start a trip." If location is allowed already,
   it says **Ready to report** with **Precise Location** on, and **Not ready to
   report** with it off ("Precise location is off for this app."). Then come
   `driver@example.com` and `localhost` beside **Sign out**. At the end is
   **Version** with the app's version. Tap the top of the page, or **Permission
   check**: each thing the app needs is there in order, and no trip starts.
   Each one allowed says **Allowed**, the one that stops a trip has a button
   that fixes it, and those after it, not reached yet, show neither. With
   Location Services off, the button there and at the top of **Settings** is
   **Try again**, as on **Before you start**. Go back. Under **During a trip**
   choose **Always on** and **North up**, and leave them for Check 1, which
   puts them back. Go back. Tap **Privacy**: what is sent, who gets it
   (`localhost`, and Apple Maps) and what stays on this phone, and no link to a
   privacy policy, as `PRIVACY_POLICY_URL` is unset. Go back. Tap **Licenses**,
   then **OneBusAway for iOS**: its license in full. Go back twice. Tap
   **Theme**, then **Dark**: the app is dark at once, with **Settings** still
   open. Put it back to **System**. Tap **Sign out**: "Sign out?" with "The
   next driver can sign in on this phone." Tap **Sign out** again: the sign-in
   screen appears with the server as one line, **Server localhost:8081
   Change**, the email empty, and the server log has the logout:

   ```bash
   grep '"path":"/api/v1/auth/logout"' /tmp/vt-server.log
   # ..."method":"POST","path":"/api/v1/auth/logout","status":204...
   ```

2. Before signing in, see what a failed sign-in says. Type
   `driver2@example.com` and the password `wrong`, and tap **Sign in**.

   **Expected outcome:** "Wrong email or password. Try again." under the
   password, which keeps what was typed. Typing in any field clears it.

   Tap **Change**, type `ftp://localhost:8081`, and tap **Sign in**.

   **Expected outcome:** "Check the address" under the server field, and a
   banner above the button: "Can't reach ftp://localhost:8081. Check your
   connection, or the server address." Nothing reached the server: the log
   has no new `/api/v1/auth/login` line. Type `$BASE` back in.
   (`localhost:8081` with no scheme isn't refused any more: the app tries it
   over `https://`, which this plain-http server can't answer.)

3. Sign in as `driver2@example.com` with `driverpass123`.

   **Expected outcome:** **Choose your vehicle** says **No vehicles are
   assigned to you** and **Ask your dispatcher to assign one, then check
   again.** with a **Check again** button. The logout deleted every refresh token the
   first driver had, so the other phone's is refused:

   ```bash
   curl -s -o /dev/null -w '%{http_code}\n' -X POST "$BASE/api/v1/auth/refresh" \
     -H 'Content-Type: application/json' -d "{\"refresh_token\":\"$OTHER_REFRESH\"}"
   # 401
   ```

   Tap the account button on **Choose your vehicle**, then **Sign out** in
   **Settings**.

4. Sign in as `driver@example.com` again. That driver has one vehicle.

   **Expected outcome:** the app goes straight to **Choose a route**, with
   **Vehicle bus-1** under the title. Tap
   Back: **Choose your vehicle** shows the `bus-1` tile and the account button,
   and it stays there. Pull down to refresh: it still stays. Tap the tile and carry on with
   Check 1.

### Check 2 — GPS playback drives the screen and the feed

1. Start the simulated route (step 5 above).
2. Watch the Tracking screen, then query the feed:

   ```bash
   curl -s "$BASE/gtfs-rt/vehicle-positions?format=json" | python3 -m json.tool
   ```

**Expected outcome:** the status card turns green **On time** (or the
deviation, see below) with **Next** and the next stop's name, then its
scheduled time and the distance to it; the "n sent" count on the trip bar
climbs (it stays on screen whatever the card says); the map follows the
vehicle (camera heading north, marker low on the screen, look-ahead centring)
and the **next stop** is drawn larger and labelled, advancing from `Stop ST2`
to `Stop ST3` as the vehicle passes ST2. 50 m before ST3, **You've reached the
last stop** comes up under the status card (Check 5c): tap **Keep going**.

The fixture's `T1` is scheduled at 08:00 Pacific, so unless you run this
around 08:00 the deviation is large and the card reads `N min late` (blue) or
`N min early` (red) over **Off schedule · Is this the right run?**. That is
correct: the `Off schedule` cut-off comes from the server's own thresholds
(±900 s early, ±5400 s late).

In the feed, exactly one entity, with `vehicle.id` `bus-1`, `trip.trip_id`
`T1`, and a latitude tracking the simulated position:

```json
"entity": [{"id": "bus-1", "vehicle": {
  "trip": {"tripId": "T1"}, "vehicle": {"id": "bus-1"},
  "position": {"latitude": 47.605793, "longitude": -122.33, "bearing": 0, "speed": 8},
  "timestamp": "1789461576"}}]
```

### Check 3: Losing the server shows a problem line, recovery clears it

1. Stop the server (`kill %1`, or kill the `go run` and its child binary).
2. Watch the Tracking screen for ~15 s.
3. Start the server again with the same environment and wait ~15 s.

**Expected outcome:** an ink line **No connection · Riders can't see you**
appears under the status card within about a reporting interval, and goes
away once the server is back. The card itself keeps its last schedule answer,
and its last line counts the reports kept on the phone in place of the next
stop's time and distance: **1 report to send when online**, then one more about
every 5 s. It goes back to the time and distance once they have been sent.
The trip bar keeps showing the "n sent" count throughout, with the cloud
symbol beside it in amber while the line shows. Fixes captured while offline
never reach the realtime feed; they are kept on the phone and uploaded for
location history once reports go through again, so the trip's trail in the
admin UI (Trips → the trip) has no gap for the outage. The server log shows a
`POST /api/v1/locations/history` right after the first report that succeeds,
and the "n sent" count catches up by as many as the server took: it ends at the
number of positions the server holds for the trip. Reports left over from an
earlier trip are uploaded too, but don't change this trip's count.

### Check 3b — The sign-in renews itself during a trip

The app trades its refresh token for a new access token a minute before the
access token expires, and again after a `401`. This check shortens the access
token's life to two minutes and makes the one in the app invalid, then watches
the app keep reporting without the driver doing anything.

1. With the trip still running, restart the server with two-minute access
   tokens and a **new** `JWT_SECRET`. The new secret makes the app's access
   token invalid at once. Refresh tokens live in the database, so the app's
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
`/api/v1/locations` is answered `201`, and there is no other `401`. No problem
line appears under the status card, and the "n sent" count keeps climbing. (A rare
`429` is the server's limit of one report per 5 seconds, #171; it turns up
with or without a refresh and is not part of this check.)

The rest of the checks run the same with two-minute tokens, and Check 4b needs
them, so leave `ACCESS_TOKEN_TTL` set.

### Check 4: A relaunch asks to resume the trip

1. Terminate the app (`xcrun simctl terminate "$UDID"
   org.onebusaway.vehicletracker`) and launch it again with no arguments.

**Expected outcome:** the app opens on **Resume your trip?** with "The app
closed while this trip was running. Reports are paused until you choose." and
a card: the route badge `1`, "North", "8:00 AM run", **Vehicle bus-1**, and
"Started N min ago, at" the time the trip began, which moves on once a
minute. Under it, **Resume trip** and **End trip**. iOS only lets the location
session start again from the foreground, which is why a relaunch asks rather
than resuming by itself.

2. Stop the server (`kill %1`), tap **End trip**, then start the server again.

**Expected outcome:** **End trip** reads **Ending trip** beside a spinner and
the screen stays put. Once the request fails, a banner under the card reads
"The server didn't confirm the trip ended. Try again, or end it on this phone
only.", and the buttons become **Try again**, **End on this phone** and
**Don't end the trip**. Tap **Don't end the trip**: the banner goes and
**Resume trip** and **End trip** come back. Nothing was ended.

3. Tap **Resume trip**.

**Expected outcome:** the Tracking screen appears for the same trip, reading
**Waiting for GPS** until the next fix, with no call to the server; then the
status card and the reports carry on. The trip bar's "n sent" carries on from
the count before the relaunch rather than starting again at 0. The line
**Location stopped · Tap
Resume** with a **Resume** button still appears when the location stream dies
mid-trip.

### Check 4b: A sign-in that can't be renewed is asked for from the card

The app asks for the password only when the server refuses its refresh token.
Deactivating the driver deletes their refresh tokens, so it reaches that state
within one two-minute access token from Check 3b.

1. With the trip reporting, deactivate the driver: open `$BASE/admin` in a
   browser and sign in as `admin@test.com` again (the new secret from Check 3b
   ended that session too), then on **Drivers and users** click **Deactivate**
   on the driver's row and confirm.

**Expected outcome:** within about two minutes, when the app's access token
runs out, the status card is replaced by the **Signed out** card (ink by day,
amber at night) reading "Reports have stopped. Your trip is still open." with
a **Sign in** button. Nothing opens over the map by itself. Deactivating
deleted the driver's refresh tokens, so in the token's last minute the log
from Check 3b shows each early refresh refused (`refresh: unknown token
presented`) while reports still get `201`. Once the token expires, a report
gets `401`, the refresh is refused once more, and every report after that
gets `401` with no refresh.

2. Tap **Sign in** on the card.

**Expected outcome:** the **Sign in again** sheet opens: a card with the route
badge `1`, "Your trip is still open" and "Reports stopped when your session
ended. Sign in to keep reporting on route 1.", then "As driver@example.com",
the server as one line with no **Change**, the email greyed out, and the
password field focused. Tap **Not now**: the sheet goes away without signing
in, the trip keeps running and the Signed out card stays.

3. Click **Activate** on the same row, then tap **Sign in** on the card and
   sign in on the sheet with the driver's password.

**Expected outcome:** the button reads **Signing in**, then the sheet closes,
the status card comes back on the same trip with no problem line, and reports
reach the server again. A wrong password instead shows "Wrong email or
password. Try again." under the password, and the sheet stays.

### Check 5 — Ending the trip drops the vehicle from the feed

1. Tap **End trip** on the trip bar. The alert **End this trip?** names
   route 1's 8:00 AM run and how many reports were sent; confirm with **End
   trip**.

**Expected outcome, immediately:** the app returns to the vehicle picker (the
token is still fresh, so no second sign-in), and the stored trip is gone —
a further relaunch goes to the picker, not to **Resume your trip?**. If the
vehicle has come to its last stop since the app was last opened, the app opens
**Choose a run** instead (Check 5c).

**Expected outcome, after the staleness window:** the feed serves only points
newer than `STALENESS_THRESHOLD` (5 m above), so the `bus-1` entity keeps
appearing until its last report ages past the threshold. Poll every 20-30 s:

```bash
curl -s "$BASE/gtfs-rt/vehicle-positions?format=json" | python3 -m json.tool
```

`entity` should become an empty list (the key is omitted) about five minutes
after the last report.

### Check 5b: An End Locally is sent before the next start

When End trip can't reach the server, **End on this phone** stops the trip
on the phone only, and the server still has it open. The app remembers the end
and sends it before the same driver's next start, which the server would
otherwise refuse with `driver already has an active trip`, or when that driver
signs out. This check starts trips of its own.

1. Start a run (route **1 Straight**, run **T1**), then stop the server:

   ```bash
   kill $(lsof -nP -iTCP:"$PORT" -sTCP:LISTEN -t)
   ```

   Tap **End trip** and confirm. When **Trip not ended yet** appears ("The
   server didn't confirm the end. Check your signal and try again, or stop
   reporting on this phone now."), tap **End on this phone**.

   **Expected outcome:** the app goes back to the vehicle picker at once, with
   **Couldn't load your vehicles** and a **Try again** button while the
   server is down.

2. Start the server again with the same environment, then pick `Bus 1`,
   route **1 Straight** and run **T1**:

   ```bash
   go run ./cmd/server > /tmp/vt-server.log 2>&1 &
   ```

   **Expected outcome:** the Tracking screen appears. The server log shows the
   old trip's end, then the new start, and no `409`:

   ```bash
   grep -E '"path":"/api/v1/trips/(start|end)"' /tmp/vt-server.log
   # {...,"msg":"request","method":"POST","path":"/api/v1/trips/end","status":200,...}
   # {...,"msg":"request","method":"POST","path":"/api/v1/trips/start","status":201,...}
   ```

3. End the new trip through the API, as an earlier end that got through would
   have, then tap **End trip** on the phone and confirm. The tokens from setup
   don't work after Check 3b's new `JWT_SECRET`, so sign in again first:

   ```bash
   login() {
     curl -s -X POST "$BASE/api/v1/auth/login" -H 'Content-Type: application/json' \
       -d "{\"email\":\"$1\",\"password\":\"$2\"}" \
       | python3 -c 'import sys,json;print(json.load(sys.stdin)["token"])'
   }
   ADMIN_TOKEN=$(login admin@test.com password123)
   DRIVER_TOKEN=$(login driver@example.com driverpass123)
   TRIP_ID=$(curl -s "$BASE/api/v1/admin/trips?status=active" -H "Authorization: Bearer $ADMIN_TOKEN" \
     | python3 -c 'import sys,json;print(json.load(sys.stdin)["trips"][0]["id"])')
   curl -s -X POST "$BASE/api/v1/trips/end" -H "Authorization: Bearer $DRIVER_TOKEN" \
     -H 'Content-Type: application/json' -d "{\"trip_id\":$TRIP_ID}"
   # {"status":"trip ended"}
   ```

   **Expected outcome:** the app's own end gets a `404` (no open trip under
   that id), and the app treats it as ended: it goes back to **Choose a
   route** for `bus-1`, with no **Trip not ended yet**.

4. Start run **T1** again, stop the server as in step 1, tap **End trip**,
   confirm, and tap **End on this phone**. Start the server again as in step
   2, then tap the account button and **Sign out** in **Settings**.

   **Expected outcome:** the sign-in screen appears. The server log has the
   trip's end before the logout, and the server has no active trip:

   ```bash
   grep -E '"path":"/api/v1/(trips/end|auth/logout)"' /tmp/vt-server.log
   # {...,"msg":"request","method":"POST","path":"/api/v1/trips/end","status":200,...}
   # {...,"msg":"request","method":"POST","path":"/api/v1/auth/logout","status":204,...}
   curl -s "$BASE/api/v1/admin/trips?status=active" -H "Authorization: Bearer $ADMIN_TOKEN" \
     | python3 -c 'import sys,json;print(len(json.load(sys.stdin)["trips"]))'
   # 0
   ```

   Sign in again as `driver@example.com`, so Check 6 starts signed in.

### Check 5c: The last stop offers End trip, then the next run

1. Stop the playback, and put the vehicle at its last stop before starting:

   ```bash
   xcrun simctl location "$UDID" set 47.6090,-122.3300
   ```

   Start run **T1** and wait for a report to be sent.

   **Expected outcome:** no card. The trip has yet to be driven.

2. Start the simulated route (step 5 of the setup) and let it run to ST3.

   **Expected outcome:** 50 m before ST3, **You've reached the last stop** comes
   up under the status card with **Keep going** and **End trip**, with no sound.
   The map does not move. VoiceOver reads the title out.

3. Tap **Keep going**. Go Home, and open the app again.

   **Expected outcome:** the card closes, and it stays closed.

4. Close the app as iOS does when the phone runs short of memory, open it again
   and tap **Resume trip**:

   ```bash
   xcrun simctl terminate "$UDID" org.onebusaway.vehicletracker
   ```

   **Expected outcome:** Tracking is back on **T1**, and the card stays closed.

5. Tap **End trip** on the trip bar and confirm.

   **Expected outcome:** **Choose a run** opens for route 1 and the same vehicle.
   Until 10:10 AM in Los Angeles **Next**, or **Now** from 10:00, is on the
   **10:00 AM** run (`T4`); after that no run is marked. **T1** is never marked.
   Back opens the routes, and Back again **Choose your vehicle**, which stays
   open with its one vehicle on it.

6. Start **T1** again, play the route to ST3, stop the server (`kill %1`), and
   tap **End trip** on the card.

   **Expected outcome:** nothing is asked first. **Trip not ended yet** comes up
   as from the trip bar, with the card behind it. Start the server again and tap
   **Try again**: the trip ends and **Choose a run** opens.

### Check 6: Location access is checked and named

Checks 5 and 5b ended their trips; this check starts its own. Start the GPS
playback from step 5 again first, so fixes keep coming during step 3.

1. Take location away and start a run:

   ```bash
   xcrun simctl privacy "$UDID" revoke location org.onebusaway.vehicletracker
   grep -cE '"path":"/api/v1/(gtfs/trips/|trips/start)' /tmp/vt-server.log
   ```

   Pick `Bus 1`, route **1 Straight**, run **T1**, tap **Start trip**, then
   run the `grep` again.

   **Expected outcome:** **Before you start** opens over the board: "The app
   needs these to report vehicle bus-1. iOS asks about each one next."
   **Location** reads "Location is needed to report" with **Open Settings**,
   which opens the app's page in Settings; **Precise location** and **Location
   services** are not reached yet, **Continue** is greyed out, and **Cancel**
   is at the top. Tap **Cancel**. The `grep` count is the same both times: no
   trip geometry was fetched and no trip was started on the server.

2. Let iOS ask again, then start the run:

   ```bash
   xcrun simctl privacy "$UDID" reset location org.onebusaway.vehicletracker
   ```

   Open the app again if the reset closed it, and start **T1** as before.

   **Expected outcome:** **Before you start** shows **Location** with
   **Next**, and no **Cancel**: swiping the sheet down does nothing. Tap
   **Continue**: iOS asks for location. Tap **Allow While Using App**:
   **Location** reads **Allowed**, the sheet closes by itself, and the
   Tracking screen appears with no problem line under the status card.

3. In the simulator's Settings app, open **Privacy & Security > Location
   Services > OBA Vehicle Tracker** and turn **Precise Location** off
   (`simctl` cannot change it). Go back to the app.

   **Expected outcome:** the line **Precise Location off · Tap to fix**
   appears under the status card, and reports stop reaching the server.
   Tapping the line opens the app's page in Settings. Turn Precise Location
   back on there: the next fix clears the line. If it reads **No GPS signal ·
   Position paused** instead, the simulator's playback stopped; start it
   again (step 5). End the trip afterwards.

4. Turn Location Services off for the whole phone, for an app that was never
   asked. In the simulator's Settings app, open **Privacy & Security >
   Location Services**, turn **Location Services** off and tap **Turn Off**.
   Then:

   ```bash
   xcrun simctl privacy "$UDID" reset location org.onebusaway.vehicletracker
   grep -cE '"path":"/api/v1/(gtfs/trips/|trips/start)' /tmp/vt-server.log
   ```

   Open the app again if the reset closed it, start **T1** as before, then
   run the `grep` again.

   **Expected outcome:** no iOS prompt appears. **Before you start** shows
   **Location services** with "Location must be on for the whole phone" and
   **Try again**; **Location** and **Precise location** are not reached,
   **Continue** is greyed out, and **Cancel** is at the top. The `grep` count
   is the same both times. Turn Location Services back on in Settings and go
   back to the app: **Location** reads **Next** and **Cancel** is gone. Tap
   **Continue**, then **Allow While Using App**: the run starts. End the trip
   afterwards.

### Check 6b: Change vehicle after a refused start

A 403 on a start means the driver's vehicles changed after the vehicle screen
loaded, so **Change vehicle** loads them again. Back does not.

1. Pick `Bus 1` and route **1 Straight**. On **Choose a run**, before tapping
   a run, take the assignment away:

   ```bash
   curl -s -o /dev/null -w '%{http_code}\n' -X DELETE \
     "$BASE/api/v1/admin/users/$USER_ID/vehicles/bus-1" \
     -H "Authorization: Bearer $ADMIN_TOKEN"
   ```

   Tap run **T1**, then **Start trip**.

   **Expected outcome:** a banner under the title reads **You're not assigned
   to vehicle bus-1.** with a **Change vehicle** button. At the largest text
   sizes (Settings > Accessibility > Display & Text Size > Larger Text, slider
   to the end) the banner is still under the title, above the board, with its
   button on screen. Tap it: **Choose your vehicle** loads again and says **No
   vehicles are assigned to you** with **Check again**; the `bus-1` tile is
   gone.

2. Give the assignment back (the `POST .../admin/assignments` from setup step
   3), then tap **Check again**.

   **Expected outcome:** with its one vehicle back, the app goes straight on
   to **Choose a route**, as a fresh sign-in does.

### Check 6c: Change password

Changing the password signs out every other phone signed in as the driver,
and this one stays signed in. Sign in once more with curl, as the other phone:

```bash
OTHER_REFRESH=$(curl -s -X POST "$BASE/api/v1/auth/login" \
  -H 'Content-Type: application/json' \
  -d '{"email":"driver@example.com","password":"driverpass123"}' \
  | python3 -c 'import sys,json;print(json.load(sys.stdin)["refresh_token"])')
```

1. Open **Settings** from the account button and tap **Change password**,
   under **Account**.

   **Expected outcome:** three password fields, each with an eye, under
   "At least 8 characters" and "Other phones signed in as you are signed
   out. This one stays signed in." **Change password** at the foot is grey
   until all three hold something.

2. Type `wrong-pass` as the current password, `newpass123` twice, and tap
   **Change password**.

   **Expected outcome:** "That's not your current password." under the first
   field. Type `driverpass123` there instead, `short` and `shorter` in the
   other two, and tap again: "Use at least 8 characters." and "The two new
   passwords don't match." under them, and nothing is sent.

3. Type `newpass123` in both new fields and tap **Change password**.

   **Expected outcome:** **Changing password** with a spinner while it is
   out, and no Back. Then the page goes back to **Settings**, with an alert:
   **Password changed**, "Other phones were signed out." The other phone is
   signed out, and this one is not: open **Privacy**, and the server log
   shows a `401` on `/api/v1/agency`, then a refresh and the same request
   again with `200`.

   ```bash
   curl -s -o /dev/null -w '%{http_code}\n' -X POST "$BASE/api/v1/auth/refresh" \
     -H 'Content-Type: application/json' -d "{\"refresh_token\":\"$OTHER_REFRESH\"}"
   # 401
   ```

4. Put the password back for the other checks: change it again from
   `newpass123` to `driverpass123`.

### Check 6d: My trips

Run this after Check 5, so the driver has ended a trip or two.

1. Open **Settings** from the account button and tap **My trips**, under
   **Account**.

   **Expected outcome:** the trips ended in the checks before, newest first
   under **Today**. Each row has the route's badge, the headsign, and when it
   started and ended in the phone's time zone with the vehicle, as "8:00 AM to
   8:10 AM · Vehicle bus-1". A tap on a row opens nothing, and a trip still
   running is not listed.

2. Give the driver more than a page of trips, each started and ended at once,
   with `login` from Check 5b, then pull the list down:

   ```bash
   DRIVER_TOKEN=$(login driver@example.com driverpass123)
   for i in $(seq 60); do
     ID=$(curl -s -X POST "$BASE/api/v1/trips/start" -H "Authorization: Bearer $DRIVER_TOKEN" \
       -H 'Content-Type: application/json' -d '{"vehicle_id":"bus-1","route_id":"R1","gtfs_trip_id":"T1"}' \
       | python3 -c 'import sys,json;print(json.load(sys.stdin)["id"])')
     curl -s -o /dev/null -X POST "$BASE/api/v1/trips/end" -H "Authorization: Bearer $DRIVER_TOKEN" \
       -H 'Content-Type: application/json' -d "{\"trip_id\":$ID}"
   done
   ```

   **Expected outcome:** the 60 new trips on top. Scroll to the end: a spinner,
   then the rest, with no trip twice. The server log shows two
   `GET /api/v1/trips`, the second as the list reached its end.

3. Stop the server as in Check 3 and pull the list down.

   **Expected outcome:** "Couldn't load your trips" with **Try again** over
   the list, which stays. Start the server again and tap **Try again**: the
   banner goes.

### Check 7: The Live Activity on the Lock Screen and in the Dynamic Island

Run it with a trip under way from Check 1 (or the debug auto-start) and GPS
playback running.

1. Lock the simulator (`⌘L`, or the side button), then wake it with the Home
   button (`⇧⌘H`).

   **Expected outcome:** a card at the bottom of the Lock Screen: the route
   badge `1`, **North**, and on the right the status card's answer in its
   colour (**On time** in green, or **6 min late** in blue); under it **Next
   Stop ST2 · 8:05 AM** in the agency's time, then **Reporting** with a cloud
   and a tick. The first time, iOS itself asks on the Lock Screen whether to
   allow Live Activities from OBA Vehicle Tracker, and later asks again with
   **Always Allow**; the app asks nothing. The Xcode 27 simulator draws the
   card on black in both appearances, and the iPhone SE simulator doesn't put
   it on the Lock Screen at all, so use an iPhone with a Dynamic Island.

2. Unlock and go to the Home Screen, then touch and hold the Dynamic Island.

   **Expected outcome:** the compact Island shows **1** on the left and the
   status symbol on the right, with the minutes (**6 min**) when late or
   early. Held, it expands: a vehicle symbol and **1**, the answer in large
   type, then the headsign and a dot with the next stop.

3. Stop the server as in Check 3 and wait about 15 seconds, then start it
   again.

   **Expected outcome:** the answer gives way to an amber cloud and **No
   connection**, and the last line reads **Riders can't see you**; in the
   Island the symbol turns amber. Once the server is back, the answer and
   **Reporting** return. No line on the card or in the Island says "Tap".

4. End the trip from the app, as in Check 5.

   **Expected outcome:** the card and the Island go at once.

### Check 7b: One card across a relaunch, a start from the car, and the driver's choice

1. During a trip, terminate the app (`xcrun simctl terminate "$UDID"
   org.onebusaway.vehicletracker`), launch it again and lock the simulator.

   **Expected outcome:** one card, not two, now reading amber **Location
   stopped** over **Open the app to keep reporting.** Unlock and tap **Resume
   trip**: the card carries on from **Waiting for GPS**.

2. Swipe the card away on the Lock Screen while the trip runs, and let a few
   fixes arrive.

   **Expected outcome:** it doesn't come back for that trip. End the trip and
   start another: the new trip has its card.

3. In Settings, turn off **Live Activities** for OBA Vehicle Tracker, then
   start a trip.

   **Expected outcome:** nothing shows and nothing is asked. Turn them back
   on during the trip and return to the app: the card appears.

4. With the CarPlay window open (see "CarPlay" below) and the phone app in the
   background, start a trip from the car.

   **Expected outcome:** iOS doesn't start a Live Activity for an app in the
   background, so there is no card yet. Open the app on the phone: the card
   appears.

### Check 7c: The card says so when the app stops updating it

1. During a trip, with GPS playback running, terminate the app
   (`xcrun simctl terminate "$UDID" org.onebusaway.vehicletracker`) and lock
   the simulator. Wait about two minutes, then wake it.

   **Expected outcome:** the card dims, and in place of **Reporting** an amber
   line at full strength reads **Reports paused · Open the app to keep
   reporting.** The compact Island shows an amber warning triangle in place
   of the route. While the app runs, in front or in the background for
   location, the card never goes stale: the app sends the same words again a
   minute after its last update while nothing changes.

## CarPlay

**Not yet run.** The steps and expected results below are written from
[`docs/superpowers/plans/2026-09-14-carplay.md`](superpowers/plans/2026-09-14-carplay.md)
(Task 1 Step 5, Task 2 Step 5, Task 3 Step 4). Every check in this section is
**to verify**, not confirmed behaviour.

Xcode 27.1 can't run them as written: it has no Simulator app. Device Hub
(`Contents/Applications/DeviceHub.app` inside Xcode) shows the simulators
instead, and it has no **I/O > External Displays > CarPlay** menu. Its CarPlay
Simulator plays the car for an iPhone; it has not been tried with a simulated
one.

With an earlier Xcode, confirm the Simulator.app that is actually running
belongs to the same Xcode as `$DEVELOPER_DIR` — a previous run on this machine
had Xcode 26's Simulator open while `DEVELOPER_DIR` pointed at Xcode 27. A
mismatch there is a plausible reason the CarPlay window fails to appear, so
rule it out before suspecting the app.

### Enable and open the CarPlay display (to verify)

```bash
defaults write com.apple.iphonesimulator CarPlayExtraOptions -bool YES
xcrun simctl boot "$UDID" 2>/dev/null; open -a Simulator
```

Build, install, grant location, and launch as in step 4 above (the debug
auto-start arguments work here too). Then open the CarPlay display from the
Simulator menu: **I/O > External Displays > CarPlay**. From a script:

```bash
osascript -e 'tell application "System Events" to tell process "Simulator" to click menu item "CarPlay" of menu 1 of menu item "External Displays" of menu 1 of menu bar item "I/O" of menu bar 1'
sleep 3
xcrun simctl io "$UDID" enumerate | grep -i -A3 display
xcrun simctl io "$UDID" screenshot --display=external /tmp/vt-carplay-idle.png
```

If `osascript` is refused, System Events needs Accessibility permission
granted to whatever runs it (Terminal, or this tool's shell); failing that,
open the CarPlay window by hand once per Simulator session and take
screenshots with the same `simctl io ... screenshot --display=external`
command.

### Four states to check (to verify)

1. **Idle / signed out.** `/tmp/vt-carplay-idle.png` should show the map
   with a "Sign in on iPhone" bar button — or, after a debug auto-start
   sign-in with no `-autoVehicle`/`-autoTrip`, "OBA Vehicle Tracker" and a
   "Start trip" bar button — and no crash.
2. **Active trip.** With GPS playback running (step 5 above) and a trip
   started, screenshot again. Expect the route line, the vehicle, a
   next-stop maneuver card saying what the phone's status card says ("Stop
   ST2 · 8:05 AM · On time", shortening to "Stop ST2 · On time" and then
   "Stop ST2" as space allows), an
   estimates bar coloured by adherence (green on time, orange late, red
   early, default (uncoloured) off route or off schedule, per
   `CarPlayTemplates.timeRemainingColor`), "End" and
   "Details" bar buttons, and three map buttons.
3. **Off route.** Drive GPS away from the shape until `isOnRoute` flips.
   Expect the route line at full colour, the vehicle's ring grey, the
   matched point on the shape with a dotted line to it from the vehicle,
   and an "Off route · 75 m" navigation alert with an "OK" button; the
   alert never times out
   on its own and dismissing it silences further alerts until the next
   off-route episode.
4. **Location off.** With a trip running, set **Privacy & Security >
   Location Services > OBA Vehicle Tracker** to **Never** in the simulator's
   Settings app, then click **Details** in the CarPlay window. Expect the
   **Reports** row to read **Location off · Fix on iPhone**, never "Tap to
   fix": the car can't open Settings. Set it back to **While Using the App**
   afterwards.

### Starting a trip from the car (to verify)

With the server running and the app signed in but idle (`-autoServer …
-autoEmail … -autoPassword …`, no `-autoVehicle`/`-autoTrip`), open the
CarPlay window and click **Start trip** in it — `osascript ... click at {x,
y}` on the Simulator process, with coordinates read from a screenshot.
Expect the phone's words: **Choose your vehicle** (skipped with one vehicle),
**Choose a route** with **Recent** and **All routes**, and **Choose a run**
opening at the run just gone, with **Now** or **Next** on the run after it.
Clicking a run asks **Start the 8:00 AM run? Route 1 to North on vehicle
bus-1.** with **Start trip** and **Cancel**; a refused start says the phone's
sentence, such as **You're not assigned to vehicle bus-1.**, with **OK**.
Screenshot the picker: `/tmp/vt-carplay-routes.png`. If clicking cannot be
scripted, say so; the picker's contents are covered by `CarPlayTemplatesTests`
instead.

### The Live Activity on the Dashboard (to verify)

With a trip running, open the CarPlay Dashboard, not the app's own screen.
Since iOS 26 every Live Activity also shows there, and an app can't keep it
off. Expect the trip on black in three short lines: **1** and the answer, the
headsign, then **Reporting** or the problem's second line, with no buttons and
no "Tap". Once the app stops updating it (Check 7c), the third line becomes an
amber **Reports paused**. Tapping it opens the app's CarPlay screen.

### Real car and background caveats

- A real car needs Apple's CarPlay navigation entitlement
  (`com.apple.developer.carplay-maps`) provisioned for the app and a real
  signing identity; the simulator only needs the entitlements file, with
  automatic signing.
- Core Location requires a new background activity session to be created
  while the app is in the foreground — the phone screen qualifies, but
  whether an active CarPlay scene alone counts is not documented by Apple
  and is only settled by actually running the CarPlay start (spec §5.3). If
  Core Location reports `insufficientlyInUse`, the reporting status shows
  "Open the app on iPhone" and the session stays active rather than failing
  outright.

## Cleanup

```bash
xcrun simctl location "$UDID" clear
kill %1                      # the go run started in step 1
docker rm -f vt-smoke-db     # or `docker compose down`, if you used compose
```
