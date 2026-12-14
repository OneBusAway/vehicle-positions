# Vehicle Positions performance benchmark

The `performance.yml` workflow runs the benchmark manually from GitHub Actions. It defaults to the documented 50, 100 and 200 vehicle scenarios, with a 10-second reporting interval and a 10-minute driving window.

## Run locally

Requirements: Go version from `go.mod`, Docker, `curl`, `openssl`, and Python 3.9 or newer.

```bash
LOAD_DIR="${RUNNER_TEMP:-/tmp}/vehicle-positions-performance"
mkdir -p "$LOAD_DIR/bin"
CGO_ENABLED=0 GOOS=linux go build -o "$LOAD_DIR/bin/vehicle-positions" ./cmd/server
CGO_ENABLED=0 GOOS=linux go build -o "$LOAD_DIR/bin/simulator" ./cmd/simulator

VEHICLES=50 \
INTERVAL=10s \
DURATION=1m \
LOAD_DIR="$LOAD_DIR" \
OUTPUT_DIR="$LOAD_DIR/results/50" \
bash scripts/performance/run.sh
```

Use `VEHICLES=100` or `VEHICLES=200` for the other documented load levels. The script also accepts `INTERVAL=5s`, `10s`, `15s`, or `30s`, and `DURATION=1m`, `5m`, or `10m`. `HOST_PORT` can override the default host port `8086` when it is already in use.

Each run starts a fresh PostgreSQL database and server. The application server and PostgreSQL containers are each limited to one CPU and 1 GiB of memory; the simulator runs separately as the workload generator. The script removes its containers, anonymous database volume, and network on exit. It keeps raw logs and measurements alongside `summary.json`, `summary.csv`, and `summary.md` in `OUTPUT_DIR`.

The workflow runs selected vehicle-count scenarios as independent matrix jobs, with up to three running in parallel (`max-parallel: 3`). Each job runs on its own GitHub-hosted runner. Selecting a single vehicle count runs only that scenario.

GitHub-hosted runner results are useful for comparing runs under similar conditions, but they are not a substitute for repeating the test on the target agency VM.
