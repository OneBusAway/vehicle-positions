package main

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRun_RejectsUnconfirmedExpectedArrival(t *testing.T) {
	var endCalls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/rider/register", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"token":"rider-token"}`))
	})
	mux.HandleFunc("POST /api/v1/rider/rides", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ride_id":"test-ride","state":"pending","report_interval_seconds":5,"max_batch_size":10}`))
	})
	mux.HandleFunc("POST /api/v1/rider/rides/test-ride/positions", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"state":"verified","accepted":1}`))
	})
	mux.HandleFunc("POST /api/v1/rider/rides/test-ride/end", func(w http.ResponseWriter, _ *http.Request) {
		endCalls.Add(1)
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"ride ended"}`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	cfg := &config{interval: time.Millisecond, speed: 1_000_000, duration: 5 * time.Second}
	err := run(server.URL, "../../internal/rider/testdata/fixture.zip", "20260902", "arrived", []string{"T1"}, 0, 1, cfg)

	require.EqualValues(t, 1, endCalls.Load())
	require.ErrorContains(t, err, "1 of 1 rides did not end as expected")
}
