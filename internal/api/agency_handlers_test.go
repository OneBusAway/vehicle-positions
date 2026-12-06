package api

import (
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParsePrivacyPolicyURL(t *testing.T) {
	for _, raw := range []string{"", "   ", "\n"} {
		got, err := ParsePrivacyPolicyURL(raw)
		require.NoError(t, err)
		assert.Nil(t, got, "%q is not set", raw)
	}
	for _, raw := range []string{apitest.TestPolicyURL, "  " + apitest.TestPolicyURL + "\n"} {
		got, err := ParsePrivacyPolicyURL(raw)
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, apitest.TestPolicyURL, *got, "as it is, without the spaces around it")
	}

	rejected := []struct {
		name    string
		raw     string
		wantErr string
	}{
		{"plain http", "http://transit.example.org/privacy", "must be an https URL with a host"},
		{"no scheme", "transit.example.org/privacy", "must be an https URL with a host"},
		{"a script", "javascript:alert(1)", "must be an https URL with a host"},
		{"a file", "file:///srv/privacy.html", "must be an https URL with a host"},
		{"no host", "https:///privacy", "must be an https URL with a host"},
		{"a port but no host", "https://:8080/privacy", "must be an https URL with a host"},
		{"not a URL", "https://transit.example.org/%zz", "is not a valid URL"},
		{"a username and password", "https://agency:hunter2@transit.example.org/privacy", "must not carry a username or password"},
		{"a username alone", "https://agency@transit.example.org/privacy", "must not carry a username or password"},
	}
	for _, tt := range rejected {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParsePrivacyPolicyURL(tt.raw)
			require.Error(t, err)
			assert.Nil(t, got)
			assert.ErrorContains(t, err, "PRIVACY_POLICY_URL "+tt.wantErr)
		})
	}
}

// The error goes into the startup log, so neither a password nor a token in the
// query may go with it, whichever check refuses the value.
func TestParsePrivacyPolicyURL_KeepsCredentialsOutOfTheError(t *testing.T) {
	for _, raw := range []string{
		"http://agency:hunter2@transit.example.org/privacy",
		"https://agency:hunter2@transit.example.org/%zz",
		"https://agency:hunter2@transit.example.org:abc/privacy",
		"http://transit.example.org/privacy?sig=hunter2",
	} {
		_, err := ParsePrivacyPolicyURL(raw)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "hunter2", raw)
	}
}
