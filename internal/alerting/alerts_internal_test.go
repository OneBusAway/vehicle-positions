package alerting

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestAlertSettingsFromEnv_BunchedAfter(t *testing.T) {
	tests := []struct {
		value string
		want  time.Duration
	}{
		{"", defaultAlertBunchedAfter},
		{"5m", 5 * time.Minute},
		{"90s", 90 * time.Second},
		{"0s", defaultAlertBunchedAfter},
		{"-1m", defaultAlertBunchedAfter},
		{"soon", defaultAlertBunchedAfter},
	}
	for _, tc := range tests {
		t.Run("ALERT_BUNCHED_AFTER="+tc.value, func(t *testing.T) {
			t.Setenv("ALERT_BUNCHED_AFTER", tc.value)
			assert.Equal(t, tc.want, AlertSettingsFromEnv(60).BunchedAfter)
		})
	}
}

func TestAlertSettingsFromEnv_NotStartedAfter(t *testing.T) {
	tests := []struct {
		value string
		want  time.Duration
	}{
		{"", defaultAlertNotStartedAfter},
		{"3m", 3 * time.Minute},
		{"90s", 90 * time.Second},
		{"0s", defaultAlertNotStartedAfter},
		{"-1m", defaultAlertNotStartedAfter},
		{"late", defaultAlertNotStartedAfter},
	}
	for _, tc := range tests {
		t.Run("ALERT_NOT_STARTED_AFTER="+tc.value, func(t *testing.T) {
			t.Setenv("ALERT_NOT_STARTED_AFTER", tc.value)
			assert.Equal(t, tc.want, AlertSettingsFromEnv(60).NotStartedAfter)
		})
	}
}

func TestJudgeDistance(t *testing.T) {
	const limit = 60.0
	tests := []struct {
		name     string
		distance float64
		accuracy float64
		want     shapeSide
	}{
		{"on the shape", 0, 0, sideNear},
		{"at the distance", 60, 0, sideNear},
		{"just past it", 60.5, 0, sideOff},
		{"at the distance plus accuracy", 80, 20, sideUnknown},
		{"just past the distance plus accuracy", 80.5, 20, sideOff},
		{"accuracy reaches the distance exactly", 40, 20, sideNear},
		{"accuracy reaches just past it", 40.5, 20, sideUnknown},
		{"negative accuracy counts as none", 50, -50, sideNear},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, judgeDistance(tc.distance, tc.accuracy, limit))
		})
	}
}

func TestAlertSettingsFromEnv(t *testing.T) {
	const maxShapeDistance = 75.0

	t.Run("defaults", func(t *testing.T) {
		for _, key := range []string{"ALERT_QUIET_AFTER", "ALERT_STOPPED_AFTER", "ALERT_OFF_ROUTE_DISTANCE", "ALERT_OFF_ROUTE_AFTER", "ALERT_NOT_STARTED_AFTER", "ALERT_BUNCHED_AFTER"} {
			t.Setenv(key, "")
		}
		assert.Equal(t, AlertSettings{
			QuietAfter:       defaultAlertQuietAfter,
			StoppedAfter:     defaultAlertStoppedAfter,
			OffRouteDistance: maxShapeDistance,
			OffRouteAfter:    defaultAlertOffRouteAfter,
			NotStartedAfter:  defaultAlertNotStartedAfter,
			BunchedAfter:     defaultAlertBunchedAfter,
		}, AlertSettingsFromEnv(maxShapeDistance))
		assert.Equal(t, AlertSettingsFromEnv(maxShapeDistance), DefaultAlertSettings(maxShapeDistance), "the tests start from what the server reads with nothing set")
	})

	distances := []struct {
		value string
		want  float64
	}{
		{"120", 120},
		{"42.5", 42.5},
		{"0", maxShapeDistance},
		{"-10", maxShapeDistance},
		{"NaN", maxShapeDistance},
		{"Inf", maxShapeDistance},
		{"far", maxShapeDistance},
	}
	for _, tc := range distances {
		t.Run("ALERT_OFF_ROUTE_DISTANCE="+tc.value, func(t *testing.T) {
			t.Setenv("ALERT_OFF_ROUTE_DISTANCE", tc.value)
			assert.Equal(t, tc.want, AlertSettingsFromEnv(maxShapeDistance).OffRouteDistance)
		})
	}

	durations := []struct {
		value string
		want  time.Duration
	}{
		{"2m", 2 * time.Minute},
		{"90s", 90 * time.Second},
		{"0s", defaultAlertOffRouteAfter},
		{"-1m", defaultAlertOffRouteAfter},
		{"soon", defaultAlertOffRouteAfter},
	}
	for _, tc := range durations {
		t.Run("ALERT_OFF_ROUTE_AFTER="+tc.value, func(t *testing.T) {
			t.Setenv("ALERT_OFF_ROUTE_AFTER", tc.value)
			assert.Equal(t, tc.want, AlertSettingsFromEnv(maxShapeDistance).OffRouteAfter)
		})
	}

	t.Run("the existing two still read", func(t *testing.T) {
		t.Setenv("ALERT_QUIET_AFTER", "4m")
		t.Setenv("ALERT_STOPPED_AFTER", "15m")
		got := AlertSettingsFromEnv(maxShapeDistance)
		assert.Equal(t, 4*time.Minute, got.QuietAfter)
		assert.Equal(t, 15*time.Minute, got.StoppedAfter)
	})
}
