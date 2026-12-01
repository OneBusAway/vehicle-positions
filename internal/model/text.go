package model

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// StorableText reports whether Postgres can hold s as text: it refuses a NUL,
// and bytes that are not UTF-8, with an error.
func StorableText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

// ValidateStorable refuses value, a request's field called name, when Postgres
// can't hold it.
func ValidateStorable(name, value string) error {
	if !StorableText(value) {
		return fmt.Errorf("%s has a character that can't be saved", name)
	}
	return nil
}
