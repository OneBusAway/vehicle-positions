package alerting_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// shellAlertVariables are what a developer might export: every threshold the
// alerts read, a public address and a webhook secret, none of them a default.
var shellAlertVariables = []string{
	"ALERT_QUIET_AFTER=1m", "ALERT_STOPPED_AFTER=1m", "ALERT_OFF_ROUTE_DISTANCE=5",
	"ALERT_OFF_ROUTE_AFTER=1m", "ALERT_NOT_STARTED_AFTER=1m", "ALERT_BUNCHED_AFTER=1m",
	"PUBLIC_URL=https://tracker.example.org", "ALERT_WEBHOOK_SECRET=a-secret",
}

// The settings the alert tests share are worked out when alertingtest loads,
// so this runs the test binary again with the shell's variables set from the
// start, and checks there that the settings are still the defaults.
func TestAlertingTest_SettingsIgnoreTheShellsAlertVariables(t *testing.T) {
	if os.Getenv("VP_ALERTINGTEST_SHELL") == "1" {
		defaults := alerting.DefaultAlertSettings(rider.DefaultThresholds().MaxShapeDistance)
		require.NotEqual(t, defaults, alerting.AlertSettingsFromEnv(rider.DefaultThresholds().MaxShapeDistance), "the server reads the shell's")
		assert.Equal(t, defaults, alertingtest.BunchedSettings)
		assert.Equal(t, defaults.QuietAfter, alertingtest.Settings.QuietAfter)
		assert.Equal(t, defaults.OffRouteAfter, alertingtest.OffRouteSettings.OffRouteAfter)
		assert.Equal(t, defaults.NotStartedAfter, alertingtest.NotStartedSettings.NotStartedAfter)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestAlertingTest_SettingsIgnoreTheShellsAlertVariables$", "-test.count=1")
	cmd.Env = append(append(os.Environ(), shellAlertVariables...), "VP_ALERTINGTEST_SHELL=1")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
}

// The webhook's settings in the tests carry no link and no signature unless
// a test sets them, whatever the shell exports.
func TestAlertingTest_WebhookConfigIgnoresTheShell(t *testing.T) {
	for _, kv := range shellAlertVariables {
		key, value, _ := strings.Cut(kv, "=")
		t.Setenv(key, value)
	}
	cfg := alertingtest.WebhookConfigAt(t, "https://hooks.example.org/alerts")
	assert.Empty(t, cfg.PublicURL)
	assert.Nil(t, cfg.Secret)
}
