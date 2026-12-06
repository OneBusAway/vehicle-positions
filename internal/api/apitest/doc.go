// Package apitest has what the tests of the API and the tests of the server
// that serves it share: fake stores, the rider test environment's fakes and
// requests, helpers that send requests and read error answers, and a reader of
// openapi.yaml. It does not import api, so the api package's own tests use it
// too.
package apitest
