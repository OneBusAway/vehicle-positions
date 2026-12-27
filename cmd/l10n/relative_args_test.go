package main

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAndroidRelativePlaceholders(t *testing.T) {
	const text = "%2$s, then %<s, before %s"
	assert.Equal(t, []string{"2:string", "2:string", "1:string"}, placeholders(android, text))
	assert.Equal(t, "%2, then %2, before %1", comparable(android, text))
	assert.Equal(t, "%2$@, then %2$@, before %1$@", toIOS(text, "%@ and %@"))
}

func TestCheck_RejectsNewArgumentWhenAndroidSourceReusesOne(t *testing.T) {
	root := fixture(t,
		replace(androidSource, "reach %1$s", "reach %2$s, then %&lt;s"),
		replace(androidHindi, "%1$s तक", "%2$s और %1$s तक"),
	)
	var out, errOut bytes.Buffer
	assert.Equal(t, 1, run([]string{"check", "-root", root}, &out, &errOut))
	assert.Contains(t, out.String(), "error [placeholders] login_error_unreachable (hi)")
}
