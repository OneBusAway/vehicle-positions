package app

import (
	"io/fs"
	"regexp"
	"testing"

	"github.com/OneBusAway/vehicle-positions/web"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Sheets are hidden on screen and shown in print, where the result around
// them is not.
func TestAdminCSS_PrintAllSheets(t *testing.T) {
	css, err := fs.ReadFile(web.Files, "static/css/admin.css")
	require.NoError(t, err)
	assert.Contains(t, string(css), ".sheets{display:none}")
	prints := regexp.MustCompile(`@media print\{(?:[^{}]*\{[^}]*\})*`).FindAllString(string(css), -1)
	var print string
	for _, p := range prints {
		print += p
	}
	assert.Contains(t, print, ".sheets{display:block}")
	assert.Contains(t, print, ".no-print")
}
