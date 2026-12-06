// Package api is the server's JSON API: the driver apps' endpoints, the admin
// API under /api/v1/admin, the rider API, the driver catalog of the schedule,
// and /metrics. Each handler takes the small store interface it needs; the app
// package puts them on the mux behind the auth middleware.
package api
