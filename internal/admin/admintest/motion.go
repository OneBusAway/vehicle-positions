package admintest

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/OneBusAway/vehicle-positions/web"
	"github.com/stretchr/testify/require"
)

// The admin's motion comes from one short scale of times and curves, set once
// in the stylesheet. These tests read the built stylesheet, which is the file a
// browser gets.
func BuiltStylesheet(t *testing.T) string {
	t.Helper()
	css, err := fs.ReadFile(web.Files, "static/css/admin.css")
	require.NoError(t, err)
	return string(css)
}

// WhereMotionIsWanted splits the stylesheet into the rules for someone who has
// not asked their computer for less motion, and all the rest.
func WhereMotionIsWanted(t *testing.T, css string) (wanted, always string) {
	t.Helper()
	const open = "@media (prefers-reduced-motion:no-preference){"
	var in, out strings.Builder
	for {
		at := strings.Index(css, open)
		if at < 0 {
			break
		}
		out.WriteString(css[:at])
		end := at + len(open)
		for depth := 1; depth > 0; end++ {
			require.Less(t, end, len(css), "a block that never closes")
			switch css[end] {
			case '{':
				depth++
			case '}':
				depth--
			}
		}
		in.WriteString(css[at+len(open) : end-1])
		css = css[end:]
	}
	out.WriteString(css)
	require.NotEmpty(t, in.String())
	return in.String(), out.String()
}

// SplitOutsideBrackets splits a value at the commas that are not inside
// brackets, so the commas of a cubic-bezier() stay with it.
func SplitOutsideBrackets(value string) []string {
	var parts []string
	depth, start := 0, 0
	for i, r := range value {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(value[start:i]))
				start = i + 1
			}
		}
	}
	return append(parts, strings.TrimSpace(value[start:]))
}
