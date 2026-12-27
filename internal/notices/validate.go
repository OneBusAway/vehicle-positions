package notices

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// The most a notice can hold. A header is one line an app may cut short, and
// a description is read on a phone; a notice that needs more belongs on the
// page its link gives.
const (
	MaxHeaderLength      = 120
	MaxDescriptionLength = 1200
	MaxURLLength         = 500
	MaxTargets           = 100
)

// FieldError is what is wrong with one field of a draft. Field is the
// field's name as the API spells it.
type FieldError struct {
	Field   string
	Message string
}

func (e *FieldError) Error() string { return e.Message }

func fieldError(field, format string, args ...any) *FieldError {
	return &FieldError{Field: field, Message: fmt.Sprintf(format, args...)}
}

// ErrNoSchedule refuses every draft while no schedule is loaded. It is a
// *FieldError as any refusal is, so the form says it at what the notice
// covers. The admin API tells it apart: nothing the request holds is wrong,
// and the request may succeed once a schedule is loaded. It is looked for
// before the times and the texts are checked, so a draft with those at fault
// is refused for them only then.
var ErrNoSchedule = fieldError("targets", "no schedule is loaded, so there is nothing for a notice to cover")

// htmlTag matches an opening or closing tag. No app that shows a notice
// reads markup, so a rider would see the tag as it is written.
var htmlTag = regexp.MustCompile(`</?[A-Za-z][^<>]*>`)

// Validate checks a draft against the rules of a notice and the schedule ix,
// and returns it as it is stored: texts trimmed, times to the second, a
// missing cause as UnknownCause and a target named twice kept once. The error
// is a *FieldError naming the first field at fault, in the form's order.
func Validate(d Draft, ix *rider.Index, now time.Time) (Draft, error) {
	if !isChoice(Effects, d.Effect) {
		return d, fieldError("effect", "effect must be one of the effects a notice can have")
	}

	if ix == nil {
		return d, ErrNoSchedule
	}
	targets, err := validTargets(d.Targets, ix)
	if err != nil {
		return d, err
	}
	d.Targets = targets

	if d.StartsAt.IsZero() {
		return d, fieldError("starts_at", "starts_at is required")
	}
	// A feed's times are whole seconds.
	d.StartsAt = d.StartsAt.Truncate(time.Second)
	if d.StartsAt.Unix() < 0 {
		return d, fieldError("starts_at", "starts_at must not be before 1970-01-01")
	}
	if d.EndsAt != nil {
		end := d.EndsAt.Truncate(time.Second)
		switch {
		case !end.After(d.StartsAt):
			return d, fieldError("ends_at", "ends_at must be after starts_at")
		case !end.After(now):
			return d, fieldError("ends_at", "ends_at has already passed")
		}
		d.EndsAt = &end
	}

	d.Header, d.Description, err = normalizeNoticeText(d.Header, d.Description)
	if err != nil {
		return d, err
	}
	if err := normalizeTranslations(&d, ix.Language()); err != nil {
		return d, err
	}

	if d.Cause == "" {
		d.Cause = UnknownCause
	}
	if !isChoice(Causes, d.Cause) {
		return d, fieldError("cause", "cause must be one of the causes a notice can give")
	}

	d.URL = strings.TrimSpace(d.URL)
	if err := validURL(d.URL); err != nil {
		return d, err
	}
	return d, nil
}

// validTargets checks each target against the schedule and returns them with
// one named twice kept once.
func validTargets(targets []Target, ix *rider.Index) ([]Target, error) {
	out := make([]Target, 0, len(targets))
	for _, t := range targets {
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	switch {
	case len(out) == 0:
		return nil, fieldError("targets", "a notice covers the whole network, or at least one route or stop")
	case len(out) > MaxTargets:
		return nil, fieldError("targets", "a notice covers at most %d routes and stops", MaxTargets)
	case len(out) > 1 && slices.ContainsFunc(out, Target.Network):
		return nil, fieldError("targets", "the whole network already covers every route and stop")
	}
	for _, t := range out {
		if err := checkTarget(t, ix); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// checkTarget checks the schedule ix has t's route and stop and, for a route
// at a stop, that the route calls there.
func checkTarget(t Target, ix *rider.Index) error {
	if t.RouteID != "" {
		if _, ok := ix.Route(t.RouteID); !ok {
			return fieldError("targets", "route %s is not in the schedule", t.RouteID)
		}
	}
	if t.StopID == "" {
		return nil
	}
	stop, ok := ix.StopOrStation(t.StopID)
	if !ok {
		return fieldError("targets", "stop %s is not in the schedule", t.StopID)
	}
	if t.RouteID != "" && !slices.Contains(stop.Routes, t.RouteID) {
		return fieldError("targets", "route %s does not call at stop %s", t.RouteID, t.StopID)
	}
	return nil
}

func normalizeNoticeText(header, description string) (string, string, error) {
	header = strings.TrimSpace(header)
	if strings.ContainsAny(header, "\r\n") {
		return header, description, fieldError("header", "header must be one line")
	}
	if err := validText("header", header, MaxHeaderLength); err != nil {
		return header, description, err
	}
	description = strings.TrimSpace(strings.ReplaceAll(description, "\r\n", "\n"))
	return header, description, validText("description", description, MaxDescriptionLength)
}

// validText checks a required plain text of at most limit characters. A line
// break is the only control character it may hold.
func validText(field, text string, limit int) error {
	switch {
	case text == "":
		return fieldError(field, "%s is required", field)
	case !model.StorableText(text):
		return fieldError(field, "%s has a character that can't be saved", field)
	case utf8.RuneCountInString(text) > limit:
		return fieldError(field, "%s must be at most %d characters", field, limit)
	case strings.ContainsFunc(text, func(r rune) bool { return r != '\n' && unicode.IsControl(r) }):
		return fieldError(field, "%s has a character that apps cannot show", field)
	case htmlTag.MatchString(text):
		return fieldError(field, "%s must be plain text: apps show a tag as it is written", field)
	}
	return nil
}

// validURL checks the optional link.
func validURL(link string) error {
	if link == "" {
		return nil
	}
	if utf8.RuneCountInString(link) > MaxURLLength {
		return fieldError("url", "url must be at most %d characters", MaxURLLength)
	}
	u, err := url.Parse(link)
	if err != nil || !model.StorableText(link) || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		strings.ContainsFunc(link, unicode.IsSpace) {
		return fieldError("url", "url must be an http or https link")
	}
	return nil
}
