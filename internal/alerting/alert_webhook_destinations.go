package alerting

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// Provisional configuration-design constants for issue #1580 (multiple named
// webhook destinations). These limits and the environment contract are a
// prototype for maintainer feedback, not approved project decisions.
const (
	// LegacyAlertWebhookDestinationName is the name assigned to the legacy
	// ALERT_WEBHOOK_URL destination when configured.
	LegacyAlertWebhookDestinationName = "main"

	// MaxAlertWebhookDestinations is the provisional cap on total configured
	// destinations, including the legacy destination when configured.
	MaxAlertWebhookDestinations = 16

	// MaxAlertWebhookDestinationNameLength is the provisional cap on a
	// destination name's length in ASCII characters.
	MaxAlertWebhookDestinationNameLength = 64

	// MaxAlertWebhookDestinationsJSONBytes is the provisional cap on the
	// ALERT_WEBHOOK_DESTINATIONS JSON input size (64 KiB).
	MaxAlertWebhookDestinationsJSONBytes = 64 * 1024
)

// AlertWebhookDestination pairs a destination name with its AlertWebhookConfig.
// It is a configuration-design prototype for issue #1580 and is not wired into
// application startup or delivery.
type AlertWebhookDestination struct {
	Name   string
	Config AlertWebhookConfig
}

type alertWebhookDestinationJSON struct {
	Name   *string   `json:"name"`
	URL    *string   `json:"url"`
	Secret *string   `json:"secret"`
	Kinds  *[]string `json:"kinds"`
}

// AlertWebhookDestinationsFromEnv parses the proposed multi-destination webhook
// configuration from ALERT_WEBHOOK_URL, ALERT_WEBHOOK_SECRET,
// ALERT_WEBHOOK_KINDS, PUBLIC_URL, and ALERT_WEBHOOK_DESTINATIONS.
//
// It preserves AlertWebhookConfigFromEnv semantics for the optional legacy
// "main" destination and PUBLIC_URL validation, and returns nil, nil when no
// destinations are configured.
func AlertWebhookDestinationsFromEnv() ([]AlertWebhookDestination, error) {
	legacyCfg, err := AlertWebhookConfigFromEnv()
	if err != nil {
		return nil, err
	}

	rawJSON := os.Getenv("ALERT_WEBHOOK_DESTINATIONS")
	if len(rawJSON) > MaxAlertWebhookDestinationsJSONBytes {
		return nil, fmt.Errorf("ALERT_WEBHOOK_DESTINATIONS exceeds maximum size of %d bytes", MaxAlertWebhookDestinationsJSONBytes)
	}

	trimmedJSON := strings.TrimSpace(rawJSON)
	if trimmedJSON == "" {
		return legacyOnlyDestinations(legacyCfg), nil
	}

	baseCount := 0
	if legacyCfg != nil {
		baseCount = 1
	}

	rawEntries, err := decodeDestinationJSONArray(trimmedJSON, baseCount)
	if err != nil {
		return nil, err
	}
	if len(rawEntries) == 0 {
		return legacyOnlyDestinations(legacyCfg), nil
	}

	var publicURL string
	if legacyCfg != nil {
		publicURL = legacyCfg.PublicURL
	} else {
		publicURL, err = parsePublicURL(os.Getenv("PUBLIC_URL"))
		if err != nil {
			return nil, err
		}
	}

	destinations := make([]AlertWebhookDestination, 0, baseCount+len(rawEntries))
	seen := make(map[string]struct{}, baseCount+len(rawEntries))
	if legacyCfg != nil {
		destinations = append(destinations, AlertWebhookDestination{
			Name:   LegacyAlertWebhookDestinationName,
			Config: *legacyCfg,
		})
		seen[LegacyAlertWebhookDestinationName] = struct{}{}
	}

	for i, rawEntry := range rawEntries {
		dest, err := parseDestinationJSONEntry(i, rawEntry, publicURL, legacyCfg != nil, seen)
		if err != nil {
			return nil, err
		}
		destinations = append(destinations, dest)
	}

	return destinations, nil
}

func legacyOnlyDestinations(legacyCfg *AlertWebhookConfig) []AlertWebhookDestination {
	if legacyCfg == nil {
		return nil
	}
	return []AlertWebhookDestination{{
		Name:   LegacyAlertWebhookDestinationName,
		Config: *legacyCfg,
	}}
}

func decodeDestinationJSONArray(trimmedJSON string, baseCount int) ([]json.RawMessage, error) {
	dec := json.NewDecoder(strings.NewReader(trimmedJSON))
	tok, err := dec.Token()
	if err != nil {
		return nil, errors.New("ALERT_WEBHOOK_DESTINATIONS is not valid JSON")
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '[' {
		return nil, errors.New("ALERT_WEBHOOK_DESTINATIONS must be a JSON array")
	}

	var rawEntries []json.RawMessage
	for dec.More() {
		if baseCount+len(rawEntries) >= MaxAlertWebhookDestinations {
			return nil, fmt.Errorf("total webhook destinations must not exceed %d", MaxAlertWebhookDestinations)
		}
		var rawEntry json.RawMessage
		if err := dec.Decode(&rawEntry); err != nil {
			return nil, errors.New("ALERT_WEBHOOK_DESTINATIONS is not valid JSON")
		}
		rawEntries = append(rawEntries, rawEntry)
	}

	endTok, err := dec.Token()
	if err != nil {
		return nil, errors.New("ALERT_WEBHOOK_DESTINATIONS is not valid JSON")
	}
	if endDelim, ok := endTok.(json.Delim); !ok || endDelim != ']' {
		return nil, errors.New("ALERT_WEBHOOK_DESTINATIONS must be a JSON array")
	}

	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("ALERT_WEBHOOK_DESTINATIONS must contain a single JSON array without trailing data")
	}

	return rawEntries, nil
}

func parseDestinationJSONEntry(
	index int,
	rawEntry json.RawMessage,
	publicURL string,
	hasLegacy bool,
	seen map[string]struct{},
) (AlertWebhookDestination, error) {
	trimmed := bytes.TrimSpace(rawEntry)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return AlertWebhookDestination{}, fmt.Errorf("ALERT_WEBHOOK_DESTINATIONS[%d] must be a JSON object", index)
	}

	var entry alertWebhookDestinationJSON
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&entry); err != nil {
		return AlertWebhookDestination{}, redactDestinationJSONError(index, err)
	}

	if entry.Name == nil || !isValidDestinationName(*entry.Name) {
		return AlertWebhookDestination{}, fmt.Errorf(
			"ALERT_WEBHOOK_DESTINATIONS[%d].name must be 1-%d lowercase ASCII letters, digits, underscores, or hyphens",
			index, MaxAlertWebhookDestinationNameLength,
		)
	}
	name := *entry.Name
	if _, exists := seen[name]; exists {
		if hasLegacy && name == LegacyAlertWebhookDestinationName {
			return AlertWebhookDestination{}, fmt.Errorf(
				"ALERT_WEBHOOK_DESTINATIONS[%d].name duplicates configured legacy destination %q",
				index, LegacyAlertWebhookDestinationName,
			)
		}
		return AlertWebhookDestination{}, fmt.Errorf("ALERT_WEBHOOK_DESTINATIONS[%d].name duplicates an earlier destination", index)
	}
	seen[name] = struct{}{}

	if entry.URL == nil {
		return AlertWebhookDestination{}, fmt.Errorf("ALERT_WEBHOOK_DESTINATIONS[%d].url is required", index)
	}
	rawURL := strings.TrimSpace(*entry.URL)
	if rawURL == "" {
		return AlertWebhookDestination{}, fmt.Errorf("ALERT_WEBHOOK_DESTINATIONS[%d].url is required", index)
	}

	kinds, err := parseDestinationKinds(index, entry.Kinds)
	if err != nil {
		return AlertWebhookDestination{}, err
	}

	var secret string
	if entry.Secret != nil {
		secret = *entry.Secret
	}

	cfg, err := buildAlertWebhookConfig(
		fmt.Sprintf("ALERT_WEBHOOK_DESTINATIONS[%d].url", index),
		rawURL,
		secret,
		kinds,
		publicURL,
	)
	if err != nil {
		return AlertWebhookDestination{}, err
	}

	return AlertWebhookDestination{
		Name:   name,
		Config: cfg,
	}, nil
}

func redactDestinationJSONError(index int, err error) error {
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		return fmt.Errorf("ALERT_WEBHOOK_DESTINATIONS[%d] has a wrong field type", index)
	}
	if strings.HasPrefix(err.Error(), "json: unknown field ") {
		return fmt.Errorf("ALERT_WEBHOOK_DESTINATIONS[%d] contains an unknown field", index)
	}
	return fmt.Errorf("ALERT_WEBHOOK_DESTINATIONS[%d] is malformed JSON", index)
}

func isValidDestinationName(name string) bool {
	if len(name) == 0 || len(name) > MaxAlertWebhookDestinationNameLength {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if !isLower && !isDigit && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func parseDestinationKinds(index int, rawKinds *[]string) (map[string]struct{}, error) {
	if rawKinds == nil {
		return nil, nil
	}
	if len(*rawKinds) == 0 {
		return nil, fmt.Errorf("ALERT_WEBHOOK_DESTINATIONS[%d].kinds must not be empty", index)
	}
	kinds := make(map[string]struct{}, len(*rawKinds))
	for _, value := range *rawKinds {
		kind := strings.TrimSpace(value)
		if !isSupportedAlertKind(kind) {
			return nil, fmt.Errorf(
				"ALERT_WEBHOOK_DESTINATIONS[%d].kinds must contain alert kinds: %s, %s, %s, %s, %s",
				index, AlertQuiet, AlertNotMoving, AlertOffRoute, AlertNotStarted, AlertBunched,
			)
		}
		kinds[kind] = struct{}{}
	}
	return kinds, nil
}
