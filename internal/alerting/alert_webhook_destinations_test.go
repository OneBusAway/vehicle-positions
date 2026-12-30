package alerting

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setDestinationTestEnv(t *testing.T, url, secret, kinds, publicURL, destinations string) {
	t.Helper()
	t.Setenv("ALERT_WEBHOOK_URL", url)
	t.Setenv("ALERT_WEBHOOK_SECRET", secret)
	t.Setenv("ALERT_WEBHOOK_KINDS", kinds)
	t.Setenv("PUBLIC_URL", publicURL)
	t.Setenv("ALERT_WEBHOOK_DESTINATIONS", destinations)
}

func TestAlertWebhookDestinationsFromEnv_LegacyAndEmptyBehavior(t *testing.T) {
	const slack = "https://hooks.slack.com/services/T000/B000/XyZ0webhookToken"

	tests := []struct {
		name         string
		url          string
		secret       string
		kinds        string
		publicURL    string
		destinations string
		want         []AlertWebhookDestination
	}{
		{
			name: "all unset is disabled",
			want: nil,
		},
		{
			name:         "legacy off ignores legacy secret kinds and whitespace destinations",
			secret:       "legacy-secret",
			kinds:        "unknown",
			publicURL:    "https://tracker.example.org/",
			destinations: "   ",
			want:         nil,
		},
		{
			name:         "legacy off with empty JSON array is disabled",
			destinations: "[]",
			want:         nil,
		},
		{
			name:      "legacy only",
			url:       slack,
			secret:    "legacy-secret",
			kinds:     "quiet, bunched",
			publicURL: "https://tracker.example.org/",
			want: []AlertWebhookDestination{
				{
					Name: LegacyAlertWebhookDestinationName,
					Config: AlertWebhookConfig{
						url:       slack,
						Host:      "hooks.slack.com",
						Secret:    []byte("legacy-secret"),
						PublicURL: "https://tracker.example.org",
						kinds:     map[string]struct{}{AlertQuiet: {}, AlertBunched: {}},
					},
				},
			},
		},
		{
			name:         "legacy with empty JSON array keeps legacy only",
			url:          slack,
			destinations: "[]",
			want: []AlertWebhookDestination{
				{
					Name: LegacyAlertWebhookDestinationName,
					Config: AlertWebhookConfig{
						url:  slack,
						Host: "hooks.slack.com",
					},
				},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setDestinationTestEnv(t, tc.url, tc.secret, tc.kinds, tc.publicURL, tc.destinations)
			got, err := AlertWebhookDestinationsFromEnv()
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestAlertWebhookDestinationsFromEnv_JSONAndCombined(t *testing.T) {
	const (
		slackURL  = "https://hooks.slack.com/services/T000/B000/XyZ0legacyToken"
		gchatURL  = "https://CHAT.GOOGLEAPIS.COM/v1/spaces/AAA/messages?key=k&token=XyZ0chatToken"
		customURL = "http://10.0.0.5:9000/hook/XyZ0customToken"
	)

	t.Run("json only allows main name and shares public url", func(t *testing.T) {
		setDestinationTestEnv(
			t,
			"",
			"legacy-secret-ignored",
			"quiet",
			"https://tracker.example.org/fleet/",
			`[
				{"name":"main","url":"`+gchatURL+`","secret":"chat-secret","kinds":["off_route"," off_route ","not_started"]},
				{"name":"ops_1-a","url":"  `+customURL+`  ","secret":"","kinds":null}
			]`,
		)

		got, err := AlertWebhookDestinationsFromEnv()
		require.NoError(t, err)
		assert.Equal(t, []AlertWebhookDestination{
			{
				Name: "main",
				Config: AlertWebhookConfig{
					url:       gchatURL,
					Host:      "CHAT.GOOGLEAPIS.COM",
					Secret:    []byte("chat-secret"),
					TextOnly:  true,
					PublicURL: "https://tracker.example.org/fleet",
					kinds:     map[string]struct{}{AlertOffRoute: {}, AlertNotStarted: {}},
				},
			},
			{
				Name: "ops_1-a",
				Config: AlertWebhookConfig{
					url:       customURL,
					Host:      "10.0.0.5:9000",
					TextOnly:  false,
					PublicURL: "https://tracker.example.org/fleet",
				},
			},
		}, got)
	})

	t.Run("combined legacy and additional destinations do not inherit secret or kinds", func(t *testing.T) {
		setDestinationTestEnv(
			t,
			slackURL,
			"legacy-secret",
			"quiet",
			"https://tracker.example.org/",
			`[
				{"name":"gchat","url":"`+gchatURL+`"},
				{"name":"dispatch","url":"`+customURL+`","secret":"dispatch-secret","kinds":["bunched","not_moving"]}
			]`,
		)

		got, err := AlertWebhookDestinationsFromEnv()
		require.NoError(t, err)
		assert.Equal(t, []AlertWebhookDestination{
			{
				Name: LegacyAlertWebhookDestinationName,
				Config: AlertWebhookConfig{
					url:       slackURL,
					Host:      "hooks.slack.com",
					Secret:    []byte("legacy-secret"),
					TextOnly:  false,
					PublicURL: "https://tracker.example.org",
					kinds:     map[string]struct{}{AlertQuiet: {}},
				},
			},
			{
				Name: "gchat",
				Config: AlertWebhookConfig{
					url:       gchatURL,
					Host:      "CHAT.GOOGLEAPIS.COM",
					Secret:    nil,
					TextOnly:  true,
					PublicURL: "https://tracker.example.org",
					kinds:     nil,
				},
			},
			{
				Name: "dispatch",
				Config: AlertWebhookConfig{
					url:       customURL,
					Host:      "10.0.0.5:9000",
					Secret:    []byte("dispatch-secret"),
					TextOnly:  false,
					PublicURL: "https://tracker.example.org",
					kinds:     map[string]struct{}{AlertBunched: {}, AlertNotMoving: {}},
				},
			},
		}, got)
	})
}

func TestAlertWebhookDestinationsFromEnv_ProvisionalLimits(t *testing.T) {
	makeEntries := func(count int) string {
		entries := make([]string, 0, count)
		for i := range count {
			entries = append(entries, fmt.Sprintf(`{"name":"dest-%d","url":"https://hooks.example.com/%d"}`, i, i))
		}
		return "[" + strings.Join(entries, ",") + "]"
	}

	t.Run("16 json destinations without legacy succeeds", func(t *testing.T) {
		setDestinationTestEnv(t, "", "", "", "", makeEntries(MaxAlertWebhookDestinations))
		got, err := AlertWebhookDestinationsFromEnv()
		require.NoError(t, err)
		assert.Len(t, got, MaxAlertWebhookDestinations)
	})

	t.Run("17 json destinations without legacy fails", func(t *testing.T) {
		setDestinationTestEnv(t, "", "", "", "", makeEntries(MaxAlertWebhookDestinations+1))
		got, err := AlertWebhookDestinationsFromEnv()
		assert.EqualError(t, err, "total webhook destinations must not exceed 16")
		assert.Nil(t, got)
	})

	t.Run("legacy plus 15 json destinations succeeds", func(t *testing.T) {
		setDestinationTestEnv(t, "https://hooks.example.com/legacy", "", "", "", makeEntries(MaxAlertWebhookDestinations-1))
		got, err := AlertWebhookDestinationsFromEnv()
		require.NoError(t, err)
		assert.Len(t, got, MaxAlertWebhookDestinations)
		assert.Equal(t, LegacyAlertWebhookDestinationName, got[0].Name)
	})

	t.Run("legacy plus 16 json destinations fails", func(t *testing.T) {
		setDestinationTestEnv(t, "https://hooks.example.com/legacy", "", "", "", makeEntries(MaxAlertWebhookDestinations))
		got, err := AlertWebhookDestinationsFromEnv()
		assert.EqualError(t, err, "total webhook destinations must not exceed 16")
		assert.Nil(t, got)
	})

	t.Run("64 char name succeeds and 65 char name fails", func(t *testing.T) {
		okName := strings.Repeat("a", MaxAlertWebhookDestinationNameLength)
		setDestinationTestEnv(t, "", "", "", "", fmt.Sprintf(`[{"name":%q,"url":"https://hooks.example.com/ok"}]`, okName))
		got, err := AlertWebhookDestinationsFromEnv()
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, okName, got[0].Name)

		tooLongName := strings.Repeat("a", MaxAlertWebhookDestinationNameLength+1)
		setDestinationTestEnv(t, "", "", "", "", fmt.Sprintf(`[{"name":%q,"url":"https://hooks.example.com/bad"}]`, tooLongName))
		got, err = AlertWebhookDestinationsFromEnv()
		assert.EqualError(t, err, "ALERT_WEBHOOK_DESTINATIONS[0].name must be 1-64 lowercase ASCII letters, digits, underscores, or hyphens")
		assert.Nil(t, got)
		assert.NotContains(t, err.Error(), tooLongName)
	})

	t.Run("64 KiB JSON limit boundary", func(t *testing.T) {
		exact := "[]" + strings.Repeat(" ", MaxAlertWebhookDestinationsJSONBytes-2)
		require.Len(t, exact, MaxAlertWebhookDestinationsJSONBytes)
		setDestinationTestEnv(t, "", "", "", "", exact)
		got, err := AlertWebhookDestinationsFromEnv()
		require.NoError(t, err)
		assert.Nil(t, got)

		over := "[]" + strings.Repeat(" ", MaxAlertWebhookDestinationsJSONBytes-1)
		require.Len(t, over, MaxAlertWebhookDestinationsJSONBytes+1)
		setDestinationTestEnv(t, "", "", "", "", over)
		got, err = AlertWebhookDestinationsFromEnv()
		assert.EqualError(t, err, "ALERT_WEBHOOK_DESTINATIONS exceeds maximum size of 65536 bytes")
		assert.Nil(t, got)
	})
}

func TestAlertWebhookDestinationsFromEnv_ValidationAndRedaction(t *testing.T) {
	const secretMarker = "XyZ0secretMarker"

	tests := []struct {
		name         string
		url          string
		publicURL    string
		destinations string
		wantErr      string
	}{
		{
			name:         "invalid public url with no destinations",
			publicURL:    "ftp://tracker.example.org/" + secretMarker,
			destinations: "",
			wantErr:      "PUBLIC_URL must start with http:// or https://",
		},
		{
			name:         "invalid public url with json destinations",
			publicURL:    "https://admin:" + secretMarker + "@tracker.example.org",
			destinations: `[{"name":"ops","url":"https://hooks.example.com/1"}]`,
			wantErr:      "PUBLIC_URL must not carry a username or password: it is sent in every alert",
		},
		{
			name:         "malformed json",
			destinations: `[{"name":"ops","url":"https://hooks.example.com/` + secretMarker + `"`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS is not valid JSON",
		},
		{
			name:         "top-level null rejected",
			destinations: `null`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS must be a JSON array",
		},
		{
			name:         "top-level object rejected",
			destinations: `{"name":"ops","url":"https://hooks.example.com/` + secretMarker + `"}`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS must be a JSON array",
		},
		{
			name:         "top-level string rejected",
			destinations: `"` + secretMarker + `"`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS must be a JSON array",
		},
		{
			name:         "trailing json rejected",
			destinations: `[{"name":"ops","url":"https://hooks.example.com/1"}] {"extra":"` + secretMarker + `"}`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS must contain a single JSON array without trailing data",
		},
		{
			name:         "null array element rejected",
			destinations: `[{"name":"ops","url":"https://hooks.example.com/1"}, null]`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS[1] must be a JSON object",
		},
		{
			name:         "non-object array element rejected",
			destinations: `["https://hooks.example.com/` + secretMarker + `"]`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS[0] must be a JSON object",
		},
		{
			name:         "unknown field rejected without echoing field name",
			destinations: `[{"name":"ops","url":"https://hooks.example.com/1","` + secretMarker + `":"val"}]`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS[0] contains an unknown field",
		},
		{
			name:         "wrong field type for name",
			destinations: `[{"name":123,"url":"https://hooks.example.com/` + secretMarker + `"}]`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS[0] has a wrong field type",
		},
		{
			name:         "wrong field type for secret",
			destinations: `[{"name":"ops","url":"https://hooks.example.com/1","secret":true}]`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS[0] has a wrong field type",
		},
		{
			name:         "wrong field type for kinds",
			destinations: `[{"name":"ops","url":"https://hooks.example.com/1","kinds":"` + secretMarker + `"}]`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS[0] has a wrong field type",
		},
		{
			name:         "missing name",
			destinations: `[{"url":"https://hooks.example.com/` + secretMarker + `"}]`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS[0].name must be 1-64 lowercase ASCII letters, digits, underscores, or hyphens",
		},
		{
			name:         "uppercase name rejected",
			destinations: `[{"name":"Ops_` + secretMarker + `","url":"https://hooks.example.com/1"}]`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS[0].name must be 1-64 lowercase ASCII letters, digits, underscores, or hyphens",
		},
		{
			name:         "non-ascii name rejected",
			destinations: `[{"name":"ops-é","url":"https://hooks.example.com/` + secretMarker + `"}]`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS[0].name must be 1-64 lowercase ASCII letters, digits, underscores, or hyphens",
		},
		{
			name:         "duplicate name in json rejected",
			destinations: `[{"name":"ops","url":"https://hooks.example.com/1"},{"name":"ops","url":"https://hooks.example.com/` + secretMarker + `"}]`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS[1].name duplicates an earlier destination",
		},
		{
			name:         "collision with legacy main rejected",
			url:          "https://hooks.example.com/legacy",
			destinations: `[{"name":"main","url":"https://hooks.example.com/` + secretMarker + `"}]`,
			wantErr:      `ALERT_WEBHOOK_DESTINATIONS[0].name duplicates configured legacy destination "main"`,
		},
		{
			name:         "missing url",
			destinations: `[{"name":"ops","secret":"` + secretMarker + `"}]`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS[0].url is required",
		},
		{
			name:         "blank url",
			destinations: `[{"name":"ops","url":"   ","secret":"` + secretMarker + `"}]`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS[0].url is required",
		},
		{
			name:         "invalid url scheme",
			destinations: `[{"name":"ops","url":"ftp://hooks.example.com/` + secretMarker + `"}]`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS[0].url must start with http:// or https://",
		},
		{
			name:         "url missing host",
			destinations: `[{"name":"ops","url":"https:///` + secretMarker + `"}]`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS[0].url has no host",
		},
		{
			name:         "unparseable url",
			destinations: `[{"name":"ops","url":"https://[::1/` + secretMarker + `"}]`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS[0].url is not a valid URL",
		},
		{
			name:         "empty kinds array rejected",
			destinations: `[{"name":"ops","url":"https://hooks.example.com/` + secretMarker + `","kinds":[]}]`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS[0].kinds must not be empty",
		},
		{
			name:         "unknown kind rejected without echoing value",
			destinations: `[{"name":"ops","url":"https://hooks.example.com/1","kinds":["quiet","` + secretMarker + `"]}]`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS[0].kinds must contain alert kinds: quiet, not_moving, off_route, not_started, bunched",
		},
		{
			name:         "empty string kind element rejected",
			destinations: `[{"name":"ops","url":"https://hooks.example.com/` + secretMarker + `","kinds":[""]}]`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS[0].kinds must contain alert kinds: quiet, not_moving, off_route, not_started, bunched",
		},
		{
			name:         "no partial configuration returned when later entry fails",
			destinations: `[{"name":"first","url":"https://hooks.example.com/1","secret":"` + secretMarker + `"},{"name":"second","url":"https:///bad"}]`,
			wantErr:      "ALERT_WEBHOOK_DESTINATIONS[1].url has no host",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setDestinationTestEnv(t, tc.url, "", "", tc.publicURL, tc.destinations)
			got, err := AlertWebhookDestinationsFromEnv()
			require.EqualError(t, err, tc.wantErr)
			assert.Nil(t, got)
			assert.NotContains(t, err.Error(), secretMarker)
		})
	}
}
