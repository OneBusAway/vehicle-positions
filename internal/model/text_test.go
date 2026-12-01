package model

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestStorableText(t *testing.T) {
	tests := []struct {
		name string
		text string
		want bool
	}{
		{"empty", "", true},
		{"ASCII", "Route 12", true},
		{"Devanagari", "बस", true},
		{"a replacement character, which is valid", "\uFFFD", true},
		{"a tab and a newline", "a\tb\n", true},
		{"a NUL", "a\x00b", false},
		{"a byte that starts no character", "\xff", false},
		{"a character cut short", "\xe0\xa4", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, StorableText(tt.text))
		})
	}
}
