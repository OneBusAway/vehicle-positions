package alerting

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAheadWords says a bunched vehicle's gap and its stop's headway to the
// second. In whole minutes, a vehicle 1 min 50 s behind on a route every
// 7 min 30 s read "1 min behind, every 7 min", and one 40 s behind "40s".
func TestAheadWords(t *testing.T) {
	tests := []struct {
		name  string
		ahead AlertAhead
		want  string
	}{
		{"a gap and a headway to the second", AlertAhead{VehicleID: "bus-12", VehicleLabel: "Bus 12", SpacingS: 110, ScheduledGapS: 450}, "1 min 50 s behind Bus 12, every 7 min 30 s"},
		{"under a minute", AlertAhead{VehicleID: "bus-12", VehicleLabel: "Bus 12", SpacingS: 40, ScheduledGapS: 300}, "40 s behind Bus 12, every 5 min"},
		{"level with the vehicle ahead", AlertAhead{VehicleID: "bus-12", VehicleLabel: "Bus 12", SpacingS: 0, ScheduledGapS: 600}, "0 s behind Bus 12, every 10 min"},
		{"whole minutes", AlertAhead{VehicleID: "bus-12", VehicleLabel: "Bus 12", SpacingS: 120, ScheduledGapS: 600}, "2 min behind Bus 12, every 10 min"},
		{"a vehicle ahead with no label", AlertAhead{VehicleID: "bus-12", SpacingS: 75, ScheduledGapS: 600}, "1 min 15 s behind bus-12, every 10 min"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, AheadWords(&tc.ahead))
		})
	}
}

func TestAlertWebhookConfigFromEnv(t *testing.T) {
	const slack = "https://hooks.slack.com/services/T000/B000/XyZ0webhookToken"
	tests := []struct {
		name      string
		url       string
		secret    string
		publicURL string
		want      *AlertWebhookConfig
		err       string
	}{
		{name: "unset is off", want: nil},
		{name: "unset is off, secret and all", secret: "s", publicURL: "https://tracker.example.org", want: nil},
		{name: "slack", url: slack, want: &AlertWebhookConfig{url: slack, Host: "hooks.slack.com"}},
		{name: "spaces trimmed", url: "  " + slack + " ", want: &AlertWebhookConfig{url: slack, Host: "hooks.slack.com"}},
		{name: "plain http with a port", url: "http://10.0.0.5:9000/hook", want: &AlertWebhookConfig{url: "http://10.0.0.5:9000/hook", Host: "10.0.0.5:9000"}},
		{name: "signed", url: slack, secret: "webhook-signing-secret",
			want: &AlertWebhookConfig{url: slack, Host: "hooks.slack.com", Secret: []byte("webhook-signing-secret")}},
		{name: "google chat is sent text only", url: "https://chat.googleapis.com/v1/spaces/AAA/messages?key=k&token=t",
			want: &AlertWebhookConfig{url: "https://chat.googleapis.com/v1/spaces/AAA/messages?key=k&token=t", Host: "chat.googleapis.com", TextOnly: true}},
		{name: "public URL", url: slack, publicURL: "https://tracker.example.org/",
			want: &AlertWebhookConfig{url: slack, Host: "hooks.slack.com", PublicURL: "https://tracker.example.org"}},
		{name: "public URL with a path", url: slack, publicURL: " https://example.org/fleet/ ",
			want: &AlertWebhookConfig{url: slack, Host: "hooks.slack.com", PublicURL: "https://example.org/fleet"}},

		{name: "not http", url: "ftp://hooks.example.org/XyZ0webhookToken", err: "ALERT_WEBHOOK_URL must start with http:// or https://"},
		{name: "no scheme", url: "hooks.slack.com/services/T000/B000/XyZ0webhookToken", err: "ALERT_WEBHOOK_URL must start with http:// or https://"},
		{name: "no host", url: "https:///services/T000/B000/XyZ0webhookToken", err: "ALERT_WEBHOOK_URL has no host"},
		{name: "unparseable", url: "https://[::1/XyZ0webhookToken", err: "ALERT_WEBHOOK_URL is not a valid URL"},
		{name: "public URL not http", url: slack, publicURL: "tracker.example.org/XyZ0webhookToken", err: "PUBLIC_URL must start with http:// or https://"},
		{name: "public URL with no host", url: slack, publicURL: "https:///XyZ0webhookToken", err: "PUBLIC_URL has no host"},
		{name: "public URL with a password", url: slack, publicURL: "https://admin:XyZ0webhookToken@tracker.example.org", err: "PUBLIC_URL must not carry a username or password: it is sent in every alert"},
		{name: "public URL with a query", url: slack, publicURL: "https://tracker.example.org/?token=XyZ0webhookToken", err: "PUBLIC_URL must not have a query"},
		{name: "public URL with a fragment", url: slack, publicURL: "https://tracker.example.org/#XyZ0webhookToken", err: "PUBLIC_URL must not have a fragment"},
		{name: "public URL unparseable", url: slack, publicURL: "https://[::1/XyZ0webhookToken", err: "PUBLIC_URL is not a valid URL"},
		{name: "bad public URL with the webhook off", publicURL: "ftp://tracker.example.org/XyZ0webhookToken", err: "PUBLIC_URL must start with http:// or https://"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ALERT_WEBHOOK_URL", tc.url)
			t.Setenv("ALERT_WEBHOOK_SECRET", tc.secret)
			t.Setenv("PUBLIC_URL", tc.publicURL)

			got, err := AlertWebhookConfigFromEnv()
			if tc.err != "" {
				// The error goes to the startup log: it names what is wrong,
				// never the value.
				assert.EqualError(t, err, tc.err)
				assert.NotContains(t, err.Error(), "XyZ0webhookToken")
				assert.Nil(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		value string
		want  time.Duration
	}{
		{name: "delay seconds", value: "30", want: 30 * time.Second},
		{name: "HTTP date", value: now.Add(2 * time.Minute).Format(http.TimeFormat), want: 2 * time.Minute},
		{name: "caps at 24 hours", value: "90000", want: 24 * time.Hour},
		{name: "past date falls back", value: now.Add(-time.Minute).Format(http.TimeFormat)},
		{name: "negative falls back", value: "-2"},
		{name: "malformed falls back", value: "soon"},
		{name: "missing falls back", value: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, parseRetryAfter(tc.value, now, 24*time.Hour))
		})
	}
}
