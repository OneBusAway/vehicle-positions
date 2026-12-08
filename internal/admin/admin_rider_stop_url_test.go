package admin

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseRiderStopURL(t *testing.T) {
	for _, raw := range []string{"", "   "} {
		got, err := ParseRiderStopURL(raw)
		require.NoError(t, err, "%q", raw)
		assert.Empty(t, got, "%q is no rider app", raw)
	}

	got, err := ParseRiderStopURL("  https://wayfinder.example.org/stops/1_{stop_id}\n")
	require.NoError(t, err)
	assert.Equal(t, RiderStopURL("https://wayfinder.example.org/stops/1_{stop_id}"), got)

	got, err = ParseRiderStopURL("https://oba.example.org/where/stop.action?id=1_{stop_id}")
	require.NoError(t, err)
	assert.Equal(t, RiderStopURL("https://oba.example.org/where/stop.action?id=1_{stop_id}"), got)

	refused := map[string]string{
		"http://wayfinder.example.org/stops/{stop_id}":        "must be an https URL with a host",
		"wayfinder.example.org/stops/{stop_id}":               "must be an https URL with a host",
		"https:///stops/{stop_id}":                            "must be an https URL with a host",
		"https://:8443/stops/{stop_id}":                       "must be an https URL with a host",
		"https://{stop_id}.example.org/":                      "is not a valid URL",
		"https://wayfinder.example.org/%zz/{stop_id}":         "is not a valid URL",
		"https://me:secret@wayfinder.example.org/s/{stop_id}": "must not carry a username or password",
		"https://wayfinder.example.org/stops/":                "must have {stop_id} where the stop's ID goes",
		"https://wayfinder.example.org/stops/{stopId}":        "must have {stop_id} where the stop's ID goes",
	}
	for raw, why := range refused {
		got, err := ParseRiderStopURL(raw)
		require.Error(t, err, raw)
		assert.Contains(t, err.Error(), why, raw)
		assert.NotContains(t, err.Error(), "secret", "the error never repeats the value")
		assert.Empty(t, got, raw)
	}
}

func TestRiderStopURL_For(t *testing.T) {
	part := RiderStopURL("https://wayfinder.example.org/stops/{stop_id}")
	prefixed := RiderStopURL("https://wayfinder.example.org/stops/1_{stop_id}")
	query := RiderStopURL("https://oba.example.org/where/stop.action?id=1_{stop_id}&mode=stop")
	hashRoute := RiderStopURL("https://rider.example.org/#/stops/{stop_id}")
	anchored := RiderStopURL("https://wayfinder.example.org/stops/{stop_id}#map")
	for _, tc := range []struct {
		name   string
		stops  RiderStopURL
		stopID string
		want   string
	}{
		{"an ID", prefixed, "75403", "https://wayfinder.example.org/stops/1_75403"},
		{"a space, a slash and a letter beyond ASCII stay inside the path's last part", prefixed, "Bay 4/North é", "https://wayfinder.example.org/stops/1_Bay%204%2FNorth%20%C3%A9"},
		{"in the query the ID cannot end its own value", query, "A&B c", "https://oba.example.org/where/stop.action?id=1_A%26B+c&mode=stop"},
		{"a part of the path that is only . is a step a browser takes, escaped or not", part, ".", ""},
		{"and so is ..", part, "..", ""},
		{"dots with more in their part of the path are a name", prefixed, "..", "https://wayfinder.example.org/stops/1_.."},
		{"dots in the query are only a value", query, "..", "https://oba.example.org/where/stop.action?id=1_..&mode=stop"},
		{"dots in the address as written are the app's own", RiderStopURL("https://wayfinder.example.org/./stops/{stop_id}"), "ST2", "https://wayfinder.example.org/./stops/ST2"},
		{"dots in the fragment are only the ID", hashRoute, "..", "https://rider.example.org/#/stops/.."},
		{"in a fragment after a query a space is escaped as in the path, not as in the query", RiderStopURL("https://rider.example.org/?lang=en#/stops/{stop_id}"), "Bay 4", "https://rider.example.org/?lang=en#/stops/Bay%204"},
		{"a fragment after the ID's part of the path does not hide a step", anchored, "..", ""},
		{"and is kept after an ID", anchored, "75403", "https://wayfinder.example.org/stops/75403#map"},
		{"an escaped dot written beside the ID makes a step with a dot ID", RiderStopURL("https://wayfinder.example.org/stops/%2e{stop_id}"), ".", ""},
		{"in either case, on either side", RiderStopURL("https://wayfinder.example.org/stops/{stop_id}%2E"), ".", ""},
		{"and with any other ID is part of a name", RiderStopURL("https://wayfinder.example.org/stops/%2e{stop_id}"), "ST2", "https://wayfinder.example.org/stops/%2eST2"},
		{"an ID that is %2E is escaped, so it is a name, not a step", part, "%2E", "https://wayfinder.example.org/stops/%252E"},
		{"no rider app, no address", "", "75403", ""},
	} {
		assert.Equal(t, tc.want, tc.stops.For(tc.stopID), tc.name)
	}
}
