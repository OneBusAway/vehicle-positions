package model

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestValidServiceDate(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"20260902", true},
		{"20240229", true}, // leap year
		{"20260229", false},
		{"20260230", false},
		{"20261399", false},
		{"20260001", false},
		{"2026-09-02", false},
		{"", false},
		{"20260902 ", false},
		{"x", false},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, ValidServiceDate(tc.in), "input=%q", tc.in)
	}
}
