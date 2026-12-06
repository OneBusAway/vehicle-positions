package api

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth/feedhealthtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMetricsTokenFromEnv(t *testing.T) {
	tests := []struct {
		name      string
		enabled   string
		token     string
		wantToken string
		wantErr   string
	}{
		{name: "unset is off"},
		{name: "false is off, whatever the token", enabled: "false", token: apitest.TestMetricsToken},
		{name: "a token alone does not turn it on", token: apitest.TestMetricsToken},
		{name: "not a boolean", enabled: "yes", token: apitest.TestMetricsToken, wantErr: "METRICS_ENABLED must be true or false"},
		{name: "on without a token", enabled: "true", wantErr: "METRICS_TOKEN must be set"},
		{name: "on with a short token", enabled: "true", token: strings.Repeat("a", metricsTokenMinLength-1), wantErr: "at least 32 characters"},
		{name: "on with a token of exactly the minimum", enabled: "true", token: strings.Repeat("a", metricsTokenMinLength), wantToken: strings.Repeat("a", metricsTokenMinLength)},
		{name: "on", enabled: "1", token: apitest.TestMetricsToken, wantToken: apitest.TestMetricsToken},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("METRICS_ENABLED", tc.enabled)
			t.Setenv("METRICS_TOKEN", tc.token)

			token, err := metricsTokenFromEnv()

			if tc.wantErr != "" {
				assert.ErrorContains(t, err, tc.wantErr)
				assert.Empty(t, token)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantToken, token)
		})
	}
}

// A setting that cannot be used leaves /metrics off, the direction that
// exposes nothing, and says why in the log.
func TestMetricsSettingFromEnv(t *testing.T) {
	tests := []struct {
		name, enabled, token string
		wantToken            string
		wantLog              string
	}{
		{name: "unset is off and quiet"},
		{name: "not a boolean", enabled: "yes", token: apitest.TestMetricsToken, wantLog: "level=ERROR msg=\"metrics disabled: invalid configuration\""},
		{name: "on without a token", enabled: "true", wantLog: "level=ERROR msg=\"metrics disabled: invalid configuration\""},
		{name: "on with a short token", enabled: "true", token: "short", wantLog: "level=ERROR msg=\"metrics disabled: invalid configuration\""},
		{name: "on", enabled: "true", token: apitest.TestMetricsToken, wantToken: apitest.TestMetricsToken, wantLog: "level=INFO msg=\"metrics enabled at /metrics; scrapers must send the METRICS_TOKEN bearer token\""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			t.Setenv("METRICS_ENABLED", tc.enabled)
			t.Setenv("METRICS_TOKEN", tc.token)

			assert.Equal(t, tc.wantToken, MetricsSettingFromEnv())

			if tc.wantLog == "" {
				assert.Empty(t, logs.String())
			} else {
				assert.Contains(t, logs.String(), tc.wantLog)
			}
			if tc.token != "" {
				assert.NotContains(t, logs.String(), tc.token, "the token must not be logged")
			}
		})
	}
}

func TestMetricLabelEscaping(t *testing.T) {
	assert.Equal(t, `name="plain"`, metricLabel("name", "plain"))
	assert.Equal(t, `name="a\\b\"c\nd"`, metricLabel("name", "a\\b\"c\nd"))
}

func TestMetricsTokenCheck_DoesNotReachTheHandlerWhenRefused(t *testing.T) {
	reached := false
	h := RequireMetricsToken(apitest.TestMetricsToken, false)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
	}))

	apitest.GetMetrics(h, "Bearer wrong")
	assert.False(t, reached)

	apitest.GetMetrics(h, "Bearer "+apitest.TestMetricsToken)
	assert.True(t, reached)
}

func TestMetricsRefusalLog(t *testing.T) {
	logs := captureLogs(t)
	clock := feedhealthtest.NewHealthTestClock(feedhealthtest.HealthTestStart)
	log := newMetricsRefusalLog(time.Minute, clock.Now)
	lines := func() []string {
		var out []string
		for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
			if strings.Contains(line, "metrics request refused") {
				out = append(out, line)
			}
		}
		return out
	}

	log.refused("no bearer token", "198.51.100.1")
	require.Len(t, lines(), 1, "the first refusal is logged at once")
	assert.Contains(t, lines()[0], `level=WARN msg="metrics request refused" reason="no bearer token" ip=198.51.100.1 suppressed=0`)

	for range 3 {
		clock.Advance(10 * time.Second)
		log.refused("wrong token", "198.51.100.2")
	}
	clock.Advance(29 * time.Second)
	log.refused("wrong token", "198.51.100.3")
	assert.Len(t, lines(), 1, "nothing more within the minute")

	clock.Advance(time.Second)
	log.refused("wrong token", "198.51.100.4")
	require.Len(t, lines(), 2, "a minute after the last line, the next refusal is logged")
	assert.Contains(t, lines()[1], `reason="wrong token" ip=198.51.100.4 suppressed=4`, "with the count of those left out")

	clock.Advance(59 * time.Second)
	log.refused("wrong token", "198.51.100.5")
	clock.Advance(time.Second)
	log.refused("wrong token", "198.51.100.6")
	require.Len(t, lines(), 3)
	assert.Contains(t, lines()[2], `ip=198.51.100.6 suppressed=1`, "the count starts again after each line")
}

// TestMetricsRefusalLog_Concurrent counts every refusal exactly once, logged
// or left out, when scrapes arrive together. Run with -race.
func TestMetricsRefusalLog_Concurrent(t *testing.T) {
	logs := captureLogs(t)
	clock := feedhealthtest.NewHealthTestClock(feedhealthtest.HealthTestStart)
	log := newMetricsRefusalLog(time.Minute, clock.Now)
	h := requireMetricsTokenWith(apitest.TestMetricsToken, false, log)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	var wg sync.WaitGroup
	for range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			apitest.GetMetrics(h, "Bearer wrong")
		}()
	}
	wg.Wait()
	clock.Advance(time.Minute)
	log.refused("wrong token", "198.51.100.9")

	out := logs.String()
	assert.Equal(t, 2, strings.Count(out, "metrics request refused"), out)
	assert.Contains(t, out, "ip=198.51.100.9 suppressed=39")
}
