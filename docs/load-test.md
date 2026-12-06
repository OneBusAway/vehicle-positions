# Load test

How the server held up with 50, 100 and 200 vehicles reporting every 10
seconds, each level for 10 minutes, on the resources of a small agency VM: one
CPU and 1 GB of memory. Every number on this page was measured in the runs
described here.

## Setup

- **When and what:** 2026-12-05, `main` at commit `ec26fb0`.
- **Server:** built with the Dockerfile's flags, for Linux:
  `CGO_ENABLED=0 GOOS=linux go build` (Go 1.26.1), and run in an `alpine:3.21`
  container with `--cpus 1 --memory 1g`. Settings were at their defaults apart
  from the database address, `JWT_SECRET`, the bootstrap admin account and the
  GTFS schedule, which was the demo feed (`demo/gtfs.zip`, see
  [demo.md](demo.md)). So location retention, rider mode and feed API keys were
  off.
- **Postgres:** `postgres:17-alpine` with its default configuration, in its own
  container, also given `--cpus 1 --memory 1g`: a second small VM, or a small
  managed database. On one VM running both, add the two CPU figures together.
- **Load:** `cmd/simulator` as it is on `main`, with
  `-vehicles N -interval 10s -duration 10m`, in a container sharing the server's
  network the way the demo runs it. Reports went over loopback, with no TLS and
  no proxy. Each vehicle signs in as its own driver, starts a trip from the demo
  schedule and reports its position along that trip.
- **Each level** started from an empty database and a new server. The simulator
  first creates its drivers, vehicles and assignments, which took between 24
  seconds (50 vehicles) and 1 minute 34 seconds (200). The numbers below are
  from the 10 minutes of driving after that.
- **Measured:** report latency from the simulator's own log lines
  (`POST 201 (12ms)`); `docker stats` about every 2 seconds; each container's
  cgroup `cpu.stat`, for average CPU and for time held back by the CPU limit;
  the feed, fetched from the host every 10 seconds through the published port;
  the database and `location_points` sizes at the start and end of the window.
- **Host:** Docker Desktop on an Apple M1 laptop, its VM given 8 CPUs and
  7.7 GiB, with other projects' containers running at the same time. The
  laptop was on battery for the 200-vehicle level. Expect different numbers on
  a cloud VM.

## Results

Each item lists the levels in the same order: 50, 100 and 200 vehicles.

- **Errors:** none. 2,950, 5,900 and 11,800 reports, every one answered `201`,
  and no request failed.
- **Report latency, p50 / p95 / p99:** 19 / 32 / 73 ms, 9 / 23 / 29 ms,
  13 / 70 / 78 ms. The slowest single report in each run took 79, 52 and 84 ms.
- **Server CPU, `docker stats` mean and highest sample:** 0.5% and 6.7%,
  0.6% and 8.5%, 1.2% and 13.6% of its one CPU.
- **Postgres CPU, same:** 0.7% and 13.3%, 1.0% and 14.2%, 2.3% and 22.5%.
- **Memory, highest `docker stats` sample:** server 63, 71 and 69 MiB;
  Postgres 62, 56 and 59 MiB, out of 1 GB each.
- **Feed size:** 6,716, 13,416 and 26,815 bytes of protobuf, 134 bytes a
  vehicle. With `?format=json`: 20,146, 40,202 and 80,277 bytes.
- **Feed fetch time from the host, p50 / p95:** 3.3 / 5.0 ms, 4.1 / 5.4 ms,
  4.7 / 6.1 ms.
- **Postgres growth per hour** (each 10-minute window's growth times six): the
  database grew 8.0, 13.6 and 25.0 MiB an hour, almost all of it
  `location_points`, at 17,700, 35,400 and 70,800 rows an hour and 364 to 428
  bytes a row including its indexes.

## What limits first

Nothing ran out. At 200 vehicles every report was accepted, neither container
averaged more than 2.3% of its CPU, and neither used more than 71 MiB of its
1 GB at any level. In the order they would matter:

1. **Postgres CPU, during bursts.** The simulator starts every vehicle at the
   same moment, so each vehicle's report lands in the same second of every
   10-second cycle: in every run, all 50, 100 or 200 reports of a cycle were
   logged within one second of each other. During those bursts Postgres used
   up its one CPU and the kernel held it back, for 0.18, 0.05 and 8.63 seconds
   over the windows of the 50, the 100 and the 200, the last with the laptop
   on battery. The server was never held back. So the p95 and p99 above are what a
   report sees when it arrives together with every other vehicle's. Real
   phones start their trips at different times, so their reports spread out
   over the 10 seconds.
2. **Disk, over time.** Growth follows the number of reports: 364 to 428 bytes
   of `location_points` each, which was 25.0 MiB an hour at 200 vehicles. The
   server also logs one line for every request, 149 bytes for a report, which
   was 10.1 MiB an hour for the reports alone at 200 vehicles. Neither stops
   on its own. `LOCATION_RETENTION_PERIOD` bounds the table (see
   [configuration.md](configuration.md#location-retention)), and the log needs
   rotation in whatever collects it.
3. **The host, more than the load.** The 200-vehicle level's p95 of 70 ms is
   three times the 100's, and its Postgres was held back for 8.63 seconds
   where the 100's was for 0.05, while the laptop it shared with other work
   ran on battery. One run's tail on a shared machine says little, so repeat
   the test on the VM you will deploy to.

Not covered: more than 200 vehicles, so the point where something does run out
is still unknown; TLS, a reverse proxy and phones on mobile networks; admin UI
users, rider mode and feed API keys.

## How to repeat it

From a clone of this repository, with Docker and Go. `GOOS=linux` builds for
your machine's CPU, which is what Docker runs. Port 8086 is only an example.

```bash
OUT=$(mktemp -d)
CGO_ENABLED=0 GOOS=linux go build -o "$OUT/vehicle-positions" ./cmd/server
CGO_ENABLED=0 GOOS=linux go build -o "$OUT/simulator" ./cmd/simulator
PASSWORD=$(openssl rand -hex 16)

docker network create vp-load
docker run -d --name vp-load-db --network vp-load --cpus 1 --memory 1g \
  -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=vehicle_positions \
  postgres:17-alpine
until docker exec vp-load-db pg_isready -q -h 127.0.0.1 -U postgres; do sleep 1; done

docker run -d --name vp-load-server --network vp-load --cpus 1 --memory 1g \
  -p 127.0.0.1:8086:8080 \
  -v "$OUT/vehicle-positions:/usr/local/bin/vehicle-positions:ro" \
  -v "$PWD/demo/gtfs.zip:/demo/gtfs.zip:ro" \
  -e 'DATABASE_URL=postgres://postgres:postgres@vp-load-db:5432/vehicle_positions?sslmode=disable' \
  -e JWT_SECRET="$(openssl rand -hex 32)" -e GTFS_STATIC_URL=/demo/gtfs.zip \
  -e ADMIN_BOOTSTRAP_EMAIL=admin@load.example -e ADMIN_BOOTSTRAP_PASSWORD="$PASSWORD" \
  alpine:3.21 vehicle-positions
until curl -sf http://127.0.0.1:8086/health; do sleep 1; done

docker run --rm --network container:vp-load-server \
  -v "$OUT/simulator:/usr/local/bin/simulator:ro" \
  -e ADMIN_BOOTSTRAP_EMAIL=admin@load.example -e ADMIN_BOOTSTRAP_PASSWORD="$PASSWORD" \
  alpine:3.21 simulator -url http://localhost:8080 -vehicles 200 -interval 10s -duration 10m \
  >"$OUT/sim.log" 2>&1
```

The 10 minutes start when `starting simulator` appears in `$OUT/sim.log`. From
then until the run ends, in a second terminal:

```bash
docker stats vp-load-server vp-load-db
curl -s -o /dev/null -w '%{time_total}s %{size_download} bytes\n' \
  http://127.0.0.1:8086/gtfs-rt/vehicle-positions
```

At the start and at the end of the window, note the database size and how long
each container has been held back by its CPU limit (`throttled_usec`):

```bash
docker exec vp-load-db psql -U postgres -d vehicle_positions -Atc \
  "select pg_database_size(current_database()), pg_total_relation_size('location_points'), count(*) from location_points"
docker exec vp-load-db grep throttled_usec /sys/fs/cgroup/cpu.stat
docker exec vp-load-server grep throttled_usec /sys/fs/cgroup/cpu.stat
```

When the simulator exits, count the reports, list any that were not `201`, and
work out the latency percentiles from its log:

```bash
grep -c 'POST 201 (' "$OUT/sim.log"
grep -E 'POST [0-9]+ \(|POST failed' "$OUT/sim.log" | grep -v 'POST 201 ('
sed -n 's/.*POST 201 (\([0-9]*\)ms).*/\1/p' "$OUT/sim.log" | sort -n | awk '
  { v[NR] = $1 }
  END {
    split("50 95 99", p, " ")
    for (i = 1; i <= 3; i++) {
      k = NR * p[i] / 100
      if (k > int(k)) k = int(k) + 1
      printf "p%s %d ms\n", p[i], v[k]
    }
  }'
```

Then remove everything the run made:

```bash
docker rm -fv vp-load-server vp-load-db
docker network rm vp-load
rm -r "$OUT"
```

`docker rm -v` also removes the database's volume. For the next level, run it
all again with a different `-vehicles`.
