package notices

import (
	"regexp"
	"strings"

	"golang.org/x/text/language"
)

// MaxTranslations bounds the number of extra copies an operator can add.
const MaxTranslations = 3

// MaxLanguageTagLength is the most characters accepted in a notice language.
const MaxLanguageTagLength = 63

var languageTagPattern = regexp.MustCompile(`^[A-Za-z]+(-[A-Za-z0-9]+)*$`)

// Translation is a localized copy of the main notice text.
type Translation struct {
	Language    string `json:"language"`
	Header      string `json:"header"`
	Description string `json:"description"`
}

func canonicalLanguage(raw string) string {
	if len(raw) > MaxLanguageTagLength || !languageTagPattern.MatchString(raw) {
		return ""
	}
	tag, err := language.Parse(raw)
	if err != nil || tag == language.Und {
		return ""
	}
	return tag.String()
}

func normalizeTranslations(d *Draft, scheduleLanguage string) error {
	d.Language = strings.TrimSpace(d.Language)
	if len(d.Translations) > MaxTranslations {
		return fieldError("translations", "a notice can have up to %d translations", MaxTranslations)
	}
	if d.Language == "" && len(d.Translations) > 0 {
		d.Language = canonicalLanguage(scheduleLanguage)
		if d.Language == "" {
			return fieldError("language", "enter the main notice language when adding translations")
		}
	}
	if d.Language != "" {
		tag := canonicalLanguage(d.Language)
		if tag == "" {
			return fieldError("language", "the main notice language must be a BCP 47 tag such as en or es-MX")
		}
		d.Language = tag
	}
	if len(d.Translations) == 0 {
		return nil
	}

	seen := map[string]bool{d.Language: true}
	translations := make([]Translation, 0, len(d.Translations))
	for i, translation := range d.Translations {
		tag := canonicalLanguage(strings.TrimSpace(translation.Language))
		if tag == "" {
			return fieldError("translations", "translation %d needs a BCP 47 language tag such as es-MX", i+1)
		}
		if seen[tag] {
			return fieldError("translations", "the language %s is already used", tag)
		}
		header, description, err := normalizeNoticeText(translation.Header, translation.Description)
		if err != nil {
			return fieldError("translations", "translation %s: %s", tag, err)
		}
		seen[tag] = true
		translations = append(translations, Translation{Language: tag, Header: header, Description: description})
	}
	d.Translations = translations
	return nil
}
