package admintest

import (
	"regexp"
)

// RawAPIKeyPattern matches a raw key as GenerateAPIKey makes it: 32 random
// bytes, hex-encoded.
var RawAPIKeyPattern = regexp.MustCompile(`[0-9a-f]{64}`)
