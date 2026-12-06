#!/usr/bin/env bash
# Seeds a fresh benchmark server with the driver the benchmarks sign in as and the six vehicles they pick from.
# Run it once, after the server has started with ADMIN_BOOTSTRAP_EMAIL and ADMIN_BOOTSTRAP_PASSWORD set.
set -euo pipefail

SERVER=${SERVER:-http://127.0.0.1:8083}
: "${ADMIN_EMAIL:?set ADMIN_EMAIL to the server's ADMIN_BOOTSTRAP_EMAIL}"
: "${ADMIN_PASSWORD:?set ADMIN_PASSWORD to the server's ADMIN_BOOTSTRAP_PASSWORD}"
DRIVER_EMAIL=${DRIVER_EMAIL:-driver@bench.test}
DRIVER_PASSWORD=${DRIVER_PASSWORD:-bench-driver-1}

post() {
    curl -sSf -X POST "$SERVER$1" -H 'Content-Type: application/json' ${token:+-H "Authorization: Bearer $token"} -d "$2"
}

# jq writes the JSON, so a quote or a backslash in a password reaches the server as typed.
token=$(post /api/v1/auth/login "$(jq -n --arg email "$ADMIN_EMAIL" --arg password "$ADMIN_PASSWORD" \
    '{email: $email, password: $password}')" | jq -r .access_token)
driver=$(post /api/v1/admin/users "$(jq -n --arg email "$DRIVER_EMAIL" --arg password "$DRIVER_PASSWORD" \
    '{name: "Bench Driver", email: $email, password: $password, role: "driver"}')" | jq -r .id)
for vehicle in 4317 4318 4322 4401 4523 4567; do
    post /api/v1/admin/vehicles "{\"id\":\"$vehicle\",\"label\":\"Vehicle $vehicle\"}" >/dev/null
    post /api/v1/admin/assignments "{\"user_id\":$driver,\"vehicle_id\":\"$vehicle\"}" >/dev/null
done
echo "Seeded $DRIVER_EMAIL (user $driver) with vehicles 4317 4318 4322 4401 4523 4567"
