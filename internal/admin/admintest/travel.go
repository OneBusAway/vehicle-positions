package admintest

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
)

// SelectorsThatSet returns every selector whose rule sets the declaration.
func SelectorsThatSet(css string, declaration *regexp.Regexp) []string {
	var selectors []string
	for _, rule := range regexp.MustCompile(`([^{}]+)\{([^{}]*)\}`).FindAllStringSubmatch(css, -1) {
		if declaration.MatchString(rule[2]) {
			selectors = append(selectors, SplitOutsideBrackets(rule[1])...)
		}
	}
	return selectors
}

// IsList is the list inside the :is() of the one rule whose selector starts
// with prefix.
func IsList(t *testing.T, css, prefix string) []string {
	t.Helper()
	rule := regexp.MustCompile(regexp.QuoteMeta(prefix)+`:is\(([^{}]*)\)\{`).FindAllStringSubmatch(css, -1)
	require.Len(t, rule, 1, "%s:is(...)", prefix)
	return SplitOutsideBrackets(rule[0][1])
}
