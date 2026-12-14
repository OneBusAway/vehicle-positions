#!/usr/bin/env bash
set -Eeuo pipefail

# ---------------------------------------------------------------------------
# Required configuration
# ---------------------------------------------------------------------------

: "${VEHICLES:?VEHICLES must be set}"
: "${INTERVAL:?INTERVAL must be set}"
: "${DURATION:?DURATION must be set}"
: "${LOAD_DIR:?LOAD_DIR must be set}"
: "${OUTPUT_DIR:?OUTPUT_DIR must be set}"

case "$VEHICLES" in
  50|100|200) ;;
  *) echo "Unsupported vehicle count: $VEHICLES" >&2; exit 2 ;;
esac

case "$INTERVAL" in
  5s|10s|15s|30s) ;;
  *) echo "Unsupported reporting interval: $INTERVAL" >&2; exit 2 ;;
esac

case "$DURATION" in
  1m|5m|10m) ;;
  *) echo "Unsupported duration: $DURATION" >&2; exit 2 ;;
esac

# ---------------------------------------------------------------------------
# Python interpreter (validate before starting Docker resources)
# ---------------------------------------------------------------------------

# Python 3.9+ is required by report.py. On Git Bash, prefer the Windows
# Python Launcher (`py -3`) before `python3`, which may resolve to the
# Microsoft Store execution-alias stub when Python is not installed.
PYTHON_CMD=()
PYTHON_VERSION_CHECK='import sys; raise SystemExit(0 if sys.version_info >= (3, 9) else 1)'
PLATFORM="$(uname -s)"

if [[ "$PLATFORM" == MINGW* || "$PLATFORM" == MSYS* || "$PLATFORM" == CYGWIN* ]]; then
  if command -v py >/dev/null 2>&1 && py -3 -c "$PYTHON_VERSION_CHECK" >/dev/null 2>&1; then
    PYTHON_CMD=(py -3)
  fi
fi

if [[ "${#PYTHON_CMD[@]}" -eq 0 ]]; then
  for candidate in python3 python; do
    if command -v "$candidate" >/dev/null 2>&1 && \
      "$candidate" -c "$PYTHON_VERSION_CHECK" >/dev/null 2>&1; then
      PYTHON_CMD=("$candidate")
      break
    fi
  done
fi

if [[ "${#PYTHON_CMD[@]}" -eq 0 ]] && command -v py >/dev/null 2>&1; then
  if py -3 -c "$PYTHON_VERSION_CHECK" >/dev/null 2>&1; then
    PYTHON_CMD=(py -3)
  fi
fi

if [[ "${#PYTHON_CMD[@]}" -eq 0 ]]; then
  echo "Python 3.9 or newer is required to generate the performance report." >&2
  if [[ "$PLATFORM" == MINGW* || "$PLATFORM" == MSYS* || "$PLATFORM" == CYGWIN* ]]; then
    echo "On Windows, install Python 3.9+ and the Python Launcher, then verify with: py -3 --version" >&2
    echo "Alternatively, disable the Microsoft Store python/python3 app execution aliases if they shadow an installed interpreter." >&2
  else
    echo "Install Python 3.9+ and make either python3 or python available on PATH." >&2
  fi
  exit 127
fi

PYTHON_VERSION="$("${PYTHON_CMD[@]}" --version 2>&1)"
echo "Using $PYTHON_VERSION for benchmark reporting."

# ---------------------------------------------------------------------------
# Paths and Docker compatibility
# ---------------------------------------------------------------------------

ROOT="$(git rev-parse --show-toplevel)"
BIN_DIR="$LOAD_DIR/bin"
GTFS_FILE="$ROOT/demo/gtfs.zip"

mkdir -p "$OUTPUT_DIR"

# Do not let files from an earlier run appear to be current measurements or
# diagnostics when a later run fails before recreating them.
rm -f \
  "$OUTPUT_DIR/summary.json" \
  "$OUTPUT_DIR/summary.csv" \
  "$OUTPUT_DIR/summary.md" \
  "$OUTPUT_DIR/environment.txt" \
  "$OUTPUT_DIR/simulator.log" \
  "$OUTPUT_DIR/simulator-state.json" \
  "$OUTPUT_DIR/simulator-exit-code.txt" \
  "$OUTPUT_DIR/server.log" \
  "$OUTPUT_DIR/postgres.log" \
  "$OUTPUT_DIR/docker-stats.psv" \
  "$OUTPUT_DIR/feed-stats.csv" \
  "$OUTPUT_DIR/database-start.psv" \
  "$OUTPUT_DIR/database-end.psv" \
  "$OUTPUT_DIR/server-cpu-start.txt" \
  "$OUTPUT_DIR/server-cpu-end.txt" \
  "$OUTPUT_DIR/postgres-cpu-start.txt" \
  "$OUTPUT_DIR/postgres-cpu-end.txt" \
  "$OUTPUT_DIR/simulator-inspect.json" \
  "$OUTPUT_DIR/simulator-container.log" \
  "$OUTPUT_DIR/simulator-container-id.txt"

for binary in vehicle-positions simulator; do
  if [[ ! -s "$BIN_DIR/$binary" ]]; then
    echo "Missing binary: $BIN_DIR/$binary (run the build step first)" >&2
    exit 1
  fi
done

if [[ ! -s "$GTFS_FILE" ]]; then
  echo "Missing demo GTFS schedule: $GTFS_FILE" >&2
  exit 1
fi

# Disable Git Bash/MSYS automatic argument path conversion for Docker.
# This preserves Linux container paths such as /bench and /sys/fs/cgroup.
docker_cmd() {
  MSYS_NO_PATHCONV=1 docker "$@"
}

# Docker Desktop on Windows needs Windows-style absolute host paths.
# GitHub's Ubuntu runners can use their normal POSIX paths.
docker_mount_path() {
  local path="$1"

  if command -v cygpath >/dev/null 2>&1; then
    cygpath -am "$path"
  else
    printf '%s\n' "$path"
  fi
}

BIN_DIR_MOUNT="$(docker_mount_path "$BIN_DIR")"
GTFS_FILE_MOUNT="$(docker_mount_path "$GTFS_FILE")"

# ---------------------------------------------------------------------------
# Container names
# ---------------------------------------------------------------------------

# Include PID to prevent collisions between repeated local runs.
RUN_SUFFIX="${GITHUB_RUN_ID:-local}-${GITHUB_RUN_ATTEMPT:-1}-${VEHICLES}-$$"

NETWORK="vp-performance-${RUN_SUFFIX}"
DB="${NETWORK}-db"
SERVER="${NETWORK}-server"
SIMULATOR="${NETWORK}-simulator"

HOST_PORT="${HOST_PORT:-8086}"

RESOURCE_PID=""
FEED_PID=""

# ---------------------------------------------------------------------------
# Output files
# ---------------------------------------------------------------------------

SIM_LOG="$OUTPUT_DIR/simulator.log"
STATS_FILE="$OUTPUT_DIR/docker-stats.psv"
FEED_FILE="$OUTPUT_DIR/feed-stats.csv"

DB_START="$OUTPUT_DIR/database-start.psv"
DB_END="$OUTPUT_DIR/database-end.psv"

SERVER_CPU_START="$OUTPUT_DIR/server-cpu-start.txt"
SERVER_CPU_END="$OUTPUT_DIR/server-cpu-end.txt"

DB_CPU_START="$OUTPUT_DIR/postgres-cpu-start.txt"
DB_CPU_END="$OUTPUT_DIR/postgres-cpu-end.txt"

# ---------------------------------------------------------------------------
# Cleanup
# ---------------------------------------------------------------------------

cleanup() {
  local exit_code=$?

  trap - EXIT
  set +e

  echo "Cleaning up performance benchmark..."

  # Stop background monitoring processes. The simulator itself is a detached
  # Docker container and is managed with docker stop/wait, not a host PID.
  for pid in "$RESOURCE_PID" "$FEED_PID"; do
    if [[ -n "$pid" ]]; then
      kill "$pid" 2>/dev/null || true
    fi
  done

  # Stop the simulator if it is still running, then preserve its final state
  # and logs before removing the container.
  if docker_cmd inspect "$SIMULATOR" >/dev/null 2>&1; then
    docker_cmd stop --time 5 "$SIMULATOR" >/dev/null 2>&1 || true
    # Save lifecycle details only. Full docker inspect output includes Config.Env,
    # which contains the temporary simulator credentials.
    docker_cmd inspect "$SIMULATOR" --format '{{json .State}}' \
      > "$OUTPUT_DIR/simulator-state.json" 2>&1 || true
    docker_cmd logs "$SIMULATOR" \
      > "$SIM_LOG" 2>&1 || true
  fi

  # Reap background monitoring processes.
  for pid in "$RESOURCE_PID" "$FEED_PID"; do
    if [[ -n "$pid" ]]; then
      wait "$pid" 2>/dev/null || true
    fi
  done

  # Preserve application and database logs before removing their containers.
  docker_cmd logs "$SERVER" \
    > "$OUTPUT_DIR/server.log" 2>&1 || true

  docker_cmd logs "$DB" \
    > "$OUTPUT_DIR/postgres.log" 2>&1 || true

  # Remove simulator, server and database containers.
  # -v removes associated anonymous volumes.
  docker_cmd rm -fv "$SIMULATOR" "$SERVER" "$DB" \
    >/dev/null 2>&1 || true

  # Remove the isolated Docker network.
  docker_cmd network rm "$NETWORK" >/dev/null 2>&1 || true

  echo "Cleanup completed."
  exit "$exit_code"
}

trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

# ---------------------------------------------------------------------------
# Initialize measurement files
# ---------------------------------------------------------------------------

printf 'timestamp|container|cpu_percent|memory_usage|memory_percent\n' \
  > "$STATS_FILE"

printf 'timestamp,http_status,latency_seconds,payload_bytes\n' \
  > "$FEED_FILE"

# ---------------------------------------------------------------------------
# Capture environment information
# ---------------------------------------------------------------------------

{
  printf 'started_at=%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  printf 'runner_os=%s\n' "$(uname -srm)"

  if command -v nproc >/dev/null 2>&1; then
    runner_cpus="$(nproc)"
  else
    runner_cpus="unavailable"
  fi

  if [[ -r /proc/meminfo ]]; then
    memory_kib="$(awk '/MemTotal:/ {print $2}' /proc/meminfo)"
  else
    memory_kib="unavailable"
  fi

  printf 'runner_cpus=%s\n' "$runner_cpus"
  printf 'runner_memory_kib=%s\n' "$memory_kib"

  docker_cmd version \
    --format 'docker_client={{.Client.Version}} docker_server={{.Server.Version}}' \
    2>/dev/null || true

} > "$OUTPUT_DIR/environment.txt"

echo "Creating isolated Docker network and database..."

# ---------------------------------------------------------------------------
# Start PostgreSQL
# ---------------------------------------------------------------------------

docker_cmd network create "$NETWORK" >/dev/null

docker_cmd run -d \
  --name "$DB" \
  --network "$NETWORK" \
  --cpus 1 \
  --memory 1g \
  -e POSTGRES_USER=postgres \
  -e POSTGRES_PASSWORD=postgres \
  -e POSTGRES_DB=vehicle_positions \
  postgres:17-alpine >/dev/null

DB_READY=0

for _ in $(seq 1 60); do
  if docker_cmd exec "$DB" pg_isready \
    -q -h 127.0.0.1 -U postgres; then
    DB_READY=1
    break
  fi

  sleep 1
done

if [[ "$DB_READY" != 1 ]]; then
  docker_cmd logs "$DB" || true
  echo "PostgreSQL did not become ready within 60 seconds" >&2
  exit 1
fi

echo "PostgreSQL is ready."

# ---------------------------------------------------------------------------
# Generate temporary credentials
# ---------------------------------------------------------------------------

ADMIN_EMAIL="admin@load.example"
ADMIN_PASSWORD="$(openssl rand -hex 16)"
JWT_SECRET="$(openssl rand -hex 32)"

if [[ "${GITHUB_ACTIONS:-}" == "true" ]]; then
  echo "::add-mask::$ADMIN_PASSWORD"
  echo "::add-mask::$JWT_SECRET"
fi

# ---------------------------------------------------------------------------
# Start application server
# ---------------------------------------------------------------------------

echo "Starting application server..."

docker_cmd run -d \
  --name "$SERVER" \
  --network "$NETWORK" \
  --cpus 1 \
  --memory 1g \
  -p "127.0.0.1:${HOST_PORT}:8080" \
  --mount "type=bind,source=${BIN_DIR_MOUNT},target=/bench,readonly" \
  --mount "type=bind,source=${GTFS_FILE_MOUNT},target=/demo/gtfs.zip,readonly" \
  -e "DATABASE_URL=postgres://postgres:postgres@${DB}:5432/vehicle_positions?sslmode=disable" \
  -e "JWT_SECRET=$JWT_SECRET" \
  -e GTFS_STATIC_URL=/demo/gtfs.zip \
  -e "ADMIN_BOOTSTRAP_EMAIL=$ADMIN_EMAIL" \
  -e "ADMIN_BOOTSTRAP_PASSWORD=$ADMIN_PASSWORD" \
  alpine:3.21 /bench/vehicle-positions >/dev/null

# ---------------------------------------------------------------------------
# Wait for application readiness
# ---------------------------------------------------------------------------

SERVER_READY=0

for _ in $(seq 1 120); do
  if curl -fsS --max-time 2 \
    "http://127.0.0.1:${HOST_PORT}/health" \
    >/dev/null 2>&1; then
    SERVER_READY=1
    break
  fi

  if [[ "$(docker_cmd inspect -f '{{.State.Running}}' "$SERVER" 2>/dev/null || echo false)" != true ]]; then
    docker_cmd logs "$SERVER" || true
    echo "Application server exited before becoming healthy" >&2
    exit 1
  fi

  sleep 1
done

if [[ "$SERVER_READY" != 1 ]]; then
  docker_cmd logs "$SERVER" || true
  echo "Application server did not become healthy within 120 seconds" >&2
  exit 1
fi

echo "Application server is healthy."

# ---------------------------------------------------------------------------
# Database metrics
# ---------------------------------------------------------------------------

read_database_metrics() {
  docker_cmd exec "$DB" psql \
    -U postgres \
    -d vehicle_positions \
    -AtF '|' \
    -c "SELECT
          pg_database_size(current_database()),
          pg_total_relation_size('location_points'),
          count(*)
        FROM location_points"
}

capture_database_metrics() {
  local destination="$1"

  if ! read_database_metrics > "$destination"; then
    echo "Could not read PostgreSQL database metrics" >&2
    return 1
  fi
}

# ---------------------------------------------------------------------------
# CPU throttling metrics
# ---------------------------------------------------------------------------

read_cpu_stats() {
  local container="$1"
  local destination="$2"

  if ! docker_cmd exec "$container" \
    sh -c 'cat /sys/fs/cgroup/cpu.stat' \
    > "$destination" 2>/dev/null; then

    printf 'unavailable\n' > "$destination"
  fi
}

# ---------------------------------------------------------------------------
# Run simulator
# ---------------------------------------------------------------------------

echo "Starting simulator for $VEHICLES vehicles..."
echo "Interval: $INTERVAL"
echo "Driving duration: $DURATION"

# The simulator shares the server's network namespace so it can use
# http://localhost:8080 without sending credentials over a remote HTTP link.
#
# Use a named container so it can be stopped and cleaned up independently
# if the benchmark is interrupted.

docker_cmd run -d --name "$SIMULATOR" \
  --network "container:$SERVER" \
  --mount "type=bind,source=${BIN_DIR_MOUNT},target=/bench,readonly" \
  -e "ADMIN_BOOTSTRAP_EMAIL=$ADMIN_EMAIL" \
  -e "ADMIN_BOOTSTRAP_PASSWORD=$ADMIN_PASSWORD" \
  alpine:3.21 /bench/simulator \
    -url http://localhost:8080 \
    -vehicles "$VEHICLES" \
    -interval "$INTERVAL" \
    -duration "$DURATION" \
    >/dev/null

# ---------------------------------------------------------------------------
# Wait for provisioning to finish
# ---------------------------------------------------------------------------

# The simulator provisions its drivers and vehicles before it logs this marker.
# The measured driving duration begins immediately after that marker.

SIM_STARTED=0
SIM_CONTAINER_STATE="unknown"

for _ in $(seq 1 240); do
  SIM_CONTAINER_STATE="$(
    docker_cmd inspect \
      --format '{{.State.Status}}' "$SIMULATOR" 2>/dev/null || echo missing
  )"

  # Refresh the local copy of the simulator output while provisioning runs.
  docker_cmd logs "$SIMULATOR" > "$SIM_LOG" 2>&1 || true

  # The simulator emits this marker only after all drivers have been provisioned.
  if grep -q 'starting simulator:' "$SIM_LOG"; then
    SIM_STARTED=1
    break
  fi

  case "$SIM_CONTAINER_STATE" in
    running)
      ;;
    created|restarting)
      # Allow Docker a short moment to finish creating or restarting the task.
      ;;
    exited|dead|removing|missing)
      echo "Simulator container stopped or disappeared: $SIM_CONTAINER_STATE" >&2
      break
      ;;
    *)
      echo "Unexpected simulator container state: $SIM_CONTAINER_STATE" >&2
      break
      ;;
  esac

  sleep 1
done

if [[ "$SIM_STARTED" != 1 ]]; then
  echo "========== SIMULATOR DIAGNOSTICS =========="

  echo "Simulator container state:"
  docker_cmd inspect \
    --format 'status={{.State.Status}} oom_killed={{.State.OOMKilled}} exit_code={{.State.ExitCode}} error={{.State.Error}}' \
    "$SIMULATOR" || true

  echo "Simulator resource utilization:"
  docker_cmd stats --no-stream "$SIMULATOR" || true

  echo "Simulator processes:"
  docker_cmd top "$SIMULATOR" || true

  echo "Application server state:"
  docker_cmd inspect \
    --format 'status={{.State.Status}} oom_killed={{.State.OOMKilled}} exit_code={{.State.ExitCode}}' \
    "$SERVER" || true

  echo "Docker resource utilization:"
  docker_cmd stats --no-stream "$SERVER" "$DB" || true

  echo "Application server processes:"
  docker_cmd top "$SERVER" || true

  echo "PostgreSQL non-idle sessions:"
  docker_cmd exec "$DB" psql \
    -U postgres \
    -d vehicle_positions \
    -c "
      SELECT
        pid,
        state,
        wait_event_type,
        wait_event,
        now() - query_start AS query_age,
        left(query, 200) AS query
      FROM pg_stat_activity
      WHERE datname = current_database()
        AND pid != pg_backend_pid()
        AND state <> 'idle'
      ORDER BY query_start NULLS LAST;
    " || true

  echo "Recent application server logs:"
  docker_cmd logs --tail 100 "$SERVER" || true

  echo "Recent simulator logs:"
  docker_cmd logs --tail 200 "$SIMULATOR" || true

  echo "========== END DIAGNOSTICS =========="
  echo "Simulator did not start the driving window within the provisioning timeout." >&2

  # Stop a still-running simulator and retrieve its real container exit code.
  docker_cmd stop --time 5 "$SIMULATOR" >/dev/null 2>&1 || true

  set +e
  SIM_EXIT_CODE="$(docker_cmd wait "$SIMULATOR" 2>/dev/null)"
  SIM_WAIT_STATUS=$?
  set -e

  docker_cmd logs "$SIMULATOR" > "$SIM_LOG" 2>&1 || true

  if [[ "$SIM_WAIT_STATUS" -ne 0 || ! "$SIM_EXIT_CODE" =~ ^[0-9]+$ ]]; then
    echo "Could not retrieve simulator container exit code." >&2
    SIM_EXIT_CODE=unknown
  fi

  printf '%s\n' "$SIM_EXIT_CODE" > "$OUTPUT_DIR/simulator-exit-code.txt"
  cat "$SIM_LOG" >&2 || true

  echo "Simulator exited before the driving window started (exit $SIM_EXIT_CODE)." >&2
  exit 1
fi

echo "Simulator provisioning completed."
echo "Driving measurement window has started."

# ---------------------------------------------------------------------------
# Capture initial measurements
# ---------------------------------------------------------------------------

capture_database_metrics "$DB_START"

read_cpu_stats "$SERVER" "$SERVER_CPU_START"
read_cpu_stats "$DB" "$DB_CPU_START"

# ---------------------------------------------------------------------------
# Docker resource monitoring
# ---------------------------------------------------------------------------

monitor_docker_stats() {
  while true; do
    local timestamp

    timestamp="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

    docker_cmd stats --no-stream \
      --format '{{.Name}}|{{.CPUPerc}}|{{.MemUsage}}|{{.MemPerc}}' \
      "$SERVER" "$DB" 2>/dev/null \
      | while IFS='|' read -r container cpu memory mem_percent; do
          printf '%s|%s|%s|%s|%s\n' \
            "$timestamp" \
            "$container" \
            "$cpu" \
            "$memory" \
            "$mem_percent" >> "$STATS_FILE"
        done || true

    sleep 2
  done
}

# ---------------------------------------------------------------------------
# GTFS-RT feed monitoring
# ---------------------------------------------------------------------------

monitor_feed() {
  while true; do
    local timestamp response status latency payload

    timestamp="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

    # curl reports HTTP 000 for connection and timeout failures.
    # HTTP status is captured independently of curl's process exit code.
    response="$(curl --silent --show-error --max-time 5 \
      --output /dev/null \
      --write-out '%{http_code}|%{time_total}|%{size_download}' \
      "http://127.0.0.1:${HOST_PORT}/gtfs-rt/vehicle-positions" \
      2>/dev/null || true)"

    if [[ -n "$response" ]]; then
      IFS='|' read -r status latency payload <<< "$response"

      printf '%s,%s,%s,%s\n' \
        "$timestamp" \
        "$status" \
        "$latency" \
        "$payload" >> "$FEED_FILE"
    fi

    sleep 10
  done
}

# ---------------------------------------------------------------------------
# Start monitoring
# ---------------------------------------------------------------------------

monitor_docker_stats &
RESOURCE_PID=$!

monitor_feed &
FEED_PID=$!

echo "Performance monitoring started."

# ---------------------------------------------------------------------------
# Wait for simulator
# ---------------------------------------------------------------------------

set +e
SIM_EXIT_CODE="$(docker_cmd wait "$SIMULATOR")"
SIM_WAIT_STATUS=$?
set -e

docker_cmd logs "$SIMULATOR" > "$SIM_LOG" 2>&1 || true

if [[ "$SIM_WAIT_STATUS" -ne 0 || ! "$SIM_EXIT_CODE" =~ ^[0-9]+$ ]]; then
  echo "Failed to retrieve simulator container exit code." >&2
  exit 1
fi

echo "Simulator completed with exit code $SIM_EXIT_CODE."

# ---------------------------------------------------------------------------
# Stop monitoring
# ---------------------------------------------------------------------------

for pid in "$RESOURCE_PID" "$FEED_PID"; do
  if [[ -n "$pid" ]]; then
    kill "$pid" 2>/dev/null || true
  fi
done

for pid in "$RESOURCE_PID" "$FEED_PID"; do
  if [[ -n "$pid" ]]; then
    wait "$pid" 2>/dev/null || true
  fi
done

RESOURCE_PID=""
FEED_PID=""

# ---------------------------------------------------------------------------
# Capture final measurements
# ---------------------------------------------------------------------------

capture_database_metrics "$DB_END"

read_cpu_stats "$SERVER" "$SERVER_CPU_END"
read_cpu_stats "$DB" "$DB_CPU_END"

printf '%s\n' "$SIM_EXIT_CODE" \
  > "$OUTPUT_DIR/simulator-exit-code.txt"

# ---------------------------------------------------------------------------
# Generate benchmark reports
# ---------------------------------------------------------------------------

echo "Generating benchmark reports..."

if "${PYTHON_CMD[@]}" "$ROOT/scripts/performance/report.py" \
  "$OUTPUT_DIR" \
  --vehicles "$VEHICLES" \
  --interval "$INTERVAL" \
  --duration "$DURATION" \
  --commit "${GITHUB_SHA:-local}"; then
  REPORT_EXIT_CODE=0
else
  REPORT_EXIT_CODE=$?
fi

# ---------------------------------------------------------------------------
# Final result
# ---------------------------------------------------------------------------

if [[ "$SIM_EXIT_CODE" -ne 0 ]]; then
  echo "Simulator exited with status $SIM_EXIT_CODE" >&2
  exit "$SIM_EXIT_CODE"
fi

if [[ "$REPORT_EXIT_CODE" -ne 0 ]]; then
  if [[ -s "$OUTPUT_DIR/summary.json" ]]; then
    echo "The report was generated, but benchmark validation found failed or missing position reports." >&2
    echo "Inspect $OUTPUT_DIR/summary.md and $SIM_LOG for the request failures." >&2
  else
    echo "Report generation failed before summary files were written. Check the Python error above." >&2
  fi
  exit "$REPORT_EXIT_CODE"
fi

echo "Performance benchmark completed successfully."
echo "Results: $OUTPUT_DIR"
