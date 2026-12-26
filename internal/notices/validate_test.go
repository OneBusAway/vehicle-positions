package notices

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

var validateNow = time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

// goodDraft is a draft with nothing wrong, over the fixture schedule: route
// R1 calls at ST1, ST2 and ST3, and route R2 at LP1, LP2 and LP3.
func goodDraft() Draft {
	return Draft{
		Effect:      "DETOUR",
		Cause:       "CONSTRUCTION",
		Header:      "Route 1: diverted between Stop ST1 and Stop ST3",
		Description: "Board at Stop ST1 instead.\nAllow 10 more minutes.",
		URL:         "https://example.org/detour",
		StartsAt:    validateNow.Add(-time.Hour),
		EndsAt:      ptr(validateNow.Add(48 * time.Hour)),
		Targets:     []Target{{RouteID: "R1"}, {RouteID: "R1", StopID: "ST2"}, {StopID: "LP1"}},
	}
}

func TestValidate_KeepsAGoodDraft(t *testing.T) {
	ix := ridertest.PlainFixtureIndex(t)
	got, err := Validate(goodDraft(), ix, validateNow)
	require.NoError(t, err)
	assert.Equal(t, goodDraft(), got)
}

func TestValidate_ReturnsTheDraftAsItIsStored(t *testing.T) {
	ix := ridertest.PlainFixtureIndex(t)
	d := goodDraft()
	d.Cause = ""
	d.Header = "  Stop ST1 has moved  "
	d.Description = "\r\nBoard across the road.\r\nIt is signed.\r\n"
	d.URL = " https://example.org/a "
	d.StartsAt = validateNow.Add(1500 * time.Millisecond)
	d.EndsAt = ptr(validateNow.Add(time.Hour + 900*time.Millisecond))
	d.Targets = []Target{{StopID: "ST1"}, {RouteID: "R1"}, {StopID: "ST1"}}

	got, err := Validate(d, ix, validateNow)
	require.NoError(t, err)
	assert.Equal(t, UnknownCause, got.Cause)
	assert.Equal(t, "Stop ST1 has moved", got.Header)
	assert.Equal(t, "Board across the road.\nIt is signed.", got.Description)
	assert.Equal(t, "https://example.org/a", got.URL)
	assert.Equal(t, validateNow.Add(time.Second), got.StartsAt)
	require.NotNil(t, got.EndsAt)
	assert.Equal(t, validateNow.Add(time.Hour), *got.EndsAt)
	assert.Equal(t, []Target{{StopID: "ST1"}, {RouteID: "R1"}}, got.Targets, "named twice, kept once, in the order chosen")
}

func TestValidate_AcceptsTheEdges(t *testing.T) {
	ix := ridertest.PlainFixtureIndex(t)
	hundred := make([]Target, 0, MaxTargets)
	for range MaxTargets / 4 {
		hundred = append(hundred, Target{RouteID: "R1"}, Target{StopID: "ST1"}, Target{StopID: "ST2"}, Target{StopID: "ST3"})
	}
	cases := map[string]func(*Draft){
		"no end":                       func(d *Draft) { d.EndsAt = nil },
		"no link":                      func(d *Draft) { d.URL = "" },
		"a start in the future":        func(d *Draft) { d.StartsAt = validateNow.Add(24 * time.Hour) },
		"an end one second from now":   func(d *Draft) { d.EndsAt = ptr(validateNow.Add(time.Second)) },
		"the whole network":            func(d *Draft) { d.Targets = []Target{{}} },
		"the whole network twice":      func(d *Draft) { d.Targets = []Target{{}, {}} },
		"many targets, four different": func(d *Draft) { d.Targets = hundred },
		"a header of 120 characters":   func(d *Draft) { d.Header = strings.Repeat("é", MaxHeaderLength) },
		"a description of 1,200":       func(d *Draft) { d.Description = strings.Repeat("x", MaxDescriptionLength) },
		"a less-than sign":             func(d *Draft) { d.Header = "Wait < 5 min at Stop ST1 > platform 2" },
		"a link of 500 characters":     func(d *Draft) { d.URL = "https://example.org/" + strings.Repeat("a", MaxURLLength-20) },
		"an http link":                 func(d *Draft) { d.URL = "http://example.org" },
		"an IPv6 link with a port":     func(d *Draft) { d.URL = "https://[::1]:8080/detour" },
		"a start at the Unix epoch":    func(d *Draft) { d.StartsAt = time.Unix(0, 0).UTC() },
		"every effect":                 func(d *Draft) { d.Effect = Effects[len(Effects)-1].Value },
		"every cause":                  func(d *Draft) { d.Cause = Causes[len(Causes)-1].Value },
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			d := goodDraft()
			edit(&d)
			_, err := Validate(d, ix, validateNow)
			assert.NoError(t, err)
		})
	}
}

func TestValidate_NamesTheFieldAtFault(t *testing.T) {
	ix := ridertest.PlainFixtureIndex(t)
	// The fixture has fewer than a hundred routes and stops, so these are not
	// in it: the count is checked before the schedule is.
	tooMany := make([]Target, 0, MaxTargets+1)
	for i := range MaxTargets + 1 {
		tooMany = append(tooMany, Target{StopID: fmt.Sprintf("S%d", i)})
	}
	cases := []struct {
		name    string
		edit    func(*Draft)
		field   string
		message string
	}{
		{"no effect", func(d *Draft) { d.Effect = "" }, "effect", "effect must be one of the effects a notice can have"},
		{"an effect the form does not offer", func(d *Draft) { d.Effect = "UNKNOWN_EFFECT" }, "effect", "effect must be one of the effects a notice can have"},
		{"an effect in words", func(d *Draft) { d.Effect = "Detour" }, "effect", "effect must be one of the effects a notice can have"},
		{"a cause that is not one", func(d *Draft) { d.Cause = "ROADWORKS" }, "cause", "cause must be one of the causes a notice can give"},

		{"no targets", func(d *Draft) { d.Targets = nil }, "targets", "a notice covers the whole network, or at least one route or stop"},
		{"a route not in the schedule", func(d *Draft) { d.Targets = []Target{{RouteID: "R9"}} }, "targets", "route R9 is not in the schedule"},
		{"a stop not in the schedule", func(d *Draft) { d.Targets = []Target{{StopID: "ST9"}} }, "targets", "stop ST9 is not in the schedule"},
		{"a route at a stop it does not call at", func(d *Draft) { d.Targets = []Target{{RouteID: "R2", StopID: "ST1"}} }, "targets", "route R2 does not call at stop ST1"},
		{"a route not in the schedule, at a stop", func(d *Draft) { d.Targets = []Target{{RouteID: "R9", StopID: "ST1"}} }, "targets", "route R9 is not in the schedule"},
		{"101 targets", func(d *Draft) { d.Targets = tooMany }, "targets", "a notice covers at most 100 routes and stops"},
		{"100 targets, the last not in the schedule", func(d *Draft) { d.Targets = tooMany[1:] }, "targets", "stop S1 is not in the schedule"},
		{"the network with a route", func(d *Draft) { d.Targets = []Target{{RouteID: "R1"}, {}} }, "targets", "the whole network already covers every route and stop"},

		{"no start", func(d *Draft) { d.StartsAt = time.Time{} }, "starts_at", "starts_at is required"},
		{"a start before 1970", func(d *Draft) { d.StartsAt = time.Date(1969, 12, 31, 23, 59, 59, 999_999_999, time.UTC) }, "starts_at", "starts_at must not be before 1970-01-01"},
		{"an end at the start", func(d *Draft) { d.EndsAt = ptr(d.StartsAt) }, "ends_at", "ends_at must be after starts_at"},
		{"an end before the start", func(d *Draft) { d.EndsAt = ptr(d.StartsAt.Add(-time.Minute)) }, "ends_at", "ends_at must be after starts_at"},
		{"an end within the start's second", func(d *Draft) { d.EndsAt = ptr(d.StartsAt.Add(900 * time.Millisecond)) }, "ends_at", "ends_at must be after starts_at"},
		{"an end that is now", func(d *Draft) { d.EndsAt = ptr(validateNow) }, "ends_at", "ends_at has already passed"},
		{"an end in the past", func(d *Draft) { d.EndsAt = ptr(validateNow.Add(-time.Minute)) }, "ends_at", "ends_at has already passed"},

		{"no header", func(d *Draft) { d.Header = " \t " }, "header", "header is required"},
		{"a header of 121 characters", func(d *Draft) { d.Header = strings.Repeat("é", MaxHeaderLength+1) }, "header", "header must be at most 120 characters"},
		{"a header of two lines", func(d *Draft) { d.Header = "Route 1\ndiverted" }, "header", "header must be one line"},
		{"a header with a tab", func(d *Draft) { d.Header = "Route 1\tdiverted" }, "header", "header has a character that apps cannot show"},
		{"a header with a tag", func(d *Draft) { d.Header = "Route 1 <b>diverted</b>" }, "header", "header must be plain text: apps show a tag as it is written"},
		{"a header with a NUL", func(d *Draft) { d.Header = "Route 1\x00" }, "header", "header has a character that can't be saved"},
		{"a header that is not UTF-8", func(d *Draft) { d.Header = "Route 1\xff" }, "header", "header has a character that can't be saved"},

		{"no description", func(d *Draft) { d.Description = "\n\n" }, "description", "description is required"},
		{"a description of 1,201", func(d *Draft) { d.Description = strings.Repeat("x", MaxDescriptionLength+1) }, "description", "description must be at most 1200 characters"},
		{"a description with a link tag", func(d *Draft) { d.Description = `See <a href="https://example.org">the map</a>.` }, "description", "description must be plain text: apps show a tag as it is written"},
		{"a description with a closing tag", func(d *Draft) { d.Description = "Line one</p>" }, "description", "description must be plain text: apps show a tag as it is written"},
		{"a description with an escape", func(d *Draft) { d.Description = "Board at \x1b[1mStop ST1" }, "description", "description has a character that apps cannot show"},

		{"a link with no scheme", func(d *Draft) { d.URL = "example.org/detour" }, "url", "url must be an http or https link"},
		{"a link that is a script", func(d *Draft) { d.URL = "javascript:alert(1)" }, "url", "url must be an http or https link"},
		{"a link that is not to a web page", func(d *Draft) { d.URL = "ftp://example.org/detour" }, "url", "url must be an http or https link"},
		{"a link with no host", func(d *Draft) { d.URL = "https:///detour" }, "url", "url must be an http or https link"},
		{"a link with a port and no host", func(d *Draft) { d.URL = "https://:8080/detour" }, "url", "url must be an http or https link"},
		{"a link with a space", func(d *Draft) { d.URL = "https://example.org/a b" }, "url", "url must be an http or https link"},
		{"a link that is not UTF-8", func(d *Draft) { d.URL = "https://example.org/\xff" }, "url", "url must be an http or https link"},
		{"a link of 501 characters", func(d *Draft) { d.URL = "https://example.org/" + strings.Repeat("a", MaxURLLength-19) }, "url", "url must be at most 500 characters"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := goodDraft()
			tc.edit(&d)
			_, err := Validate(d, ix, validateNow)
			var fe *FieldError
			require.ErrorAs(t, err, &fe)
			assert.Equal(t, tc.field, fe.Field)
			assert.Equal(t, tc.message, fe.Message)
		})
	}
}

func TestValidate_ChecksInTheFormsOrder(t *testing.T) {
	ix := ridertest.PlainFixtureIndex(t)
	d := Draft{}
	order := []struct {
		field string
		fix   func()
	}{
		{"effect", func() { d.Effect = "DETOUR" }},
		{"targets", func() { d.Targets = []Target{{}} }},
		{"starts_at", func() { d.StartsAt = validateNow }},
		{"header", func() { d.Header = "Stop ST1 has moved" }},
		{"description", func() { d.Description = "Board across the road." }},
	}
	for _, step := range order {
		_, err := Validate(d, ix, validateNow)
		var fe *FieldError
		require.ErrorAs(t, err, &fe)
		assert.Equal(t, step.field, fe.Field)
		step.fix()
	}
	_, err := Validate(d, ix, validateNow)
	assert.NoError(t, err)
}

func TestNotice_Over(t *testing.T) {
	end := validateNow
	n := Notice{Draft: Draft{EndsAt: &end}}
	assert.False(t, n.Over(end.Add(-time.Nanosecond)))
	assert.True(t, n.Over(end), "the end is exclusive")
	assert.False(t, Notice{}.Over(end), "no end runs until it is ended")
	assert.True(t, Notice{EndedAt: &end}.Over(end.Add(-time.Hour)), "ended by hand, whatever the planned end")
}

func TestNotice_State(t *testing.T) {
	start, end := validateNow, validateNow.Add(time.Hour)
	n := Notice{Draft: Draft{StartsAt: start, EndsAt: &end}}
	assert.Equal(t, StateComing, n.State(start.Add(-time.Nanosecond)))
	assert.Equal(t, StateLive, n.State(start), "the start is inclusive")
	assert.Equal(t, StateLive, n.State(end.Add(-time.Nanosecond)))
	assert.Equal(t, StateEnded, n.State(end))
	n.EndedAt = &start
	assert.Equal(t, StateEnded, n.State(start.Add(-time.Hour)), "ended by hand before it started")
}

func TestLabel(t *testing.T) {
	assert.Equal(t, "Extra service", Label(Effects, "ADDITIONAL_SERVICE"))
	assert.Equal(t, "Not given", Label(Causes, UnknownCause))
	assert.Equal(t, "SOMETHING_NEW", Label(Effects, "SOMETHING_NEW"))
}

func TestValidate_RefusesEveryDraftWithNoScheduleLoaded(t *testing.T) {
	for _, targets := range [][]Target{{{}}, {{RouteID: "R1"}}} {
		d := goodDraft()
		d.Targets = targets
		_, err := Validate(d, nil, validateNow)
		var fe *FieldError
		require.ErrorAs(t, err, &fe)
		assert.Equal(t, "targets", fe.Field)
		assert.Equal(t, "no schedule is loaded, so there is nothing for a notice to cover", fe.Message)
		assert.ErrorIs(t, err, ErrNoSchedule, "the admin API tells it from a draft at fault")
	}

	// A draft the rules refuse with a schedule loaded is not this one.
	d := goodDraft()
	d.Targets = nil
	_, err := Validate(d, ridertest.PlainFixtureIndex(t), validateNow)
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrNoSchedule)
}

func TestValidate_NoticeLanguageDefaultsToScheduleForTranslations(t *testing.T) {
	ix := ridertest.FixtureIndexEdited(t, func(name string, contents []byte) []byte {
		if name == "agency.txt" {
			return []byte("agency_id,agency_name,agency_url,agency_timezone,agency_lang\nA,Test,http://example.com,America/Los_Angeles,en\n")
		}
		return contents
	})
	draft := goodDraft()
	draft.Translations = []Translation{{Language: " es-mx ", Header: " Desvío ", Description: "Primera línea.\r\nSegunda línea."}}
	got, err := Validate(draft, ix, validateNow)
	require.NoError(t, err)
	assert.Equal(t, "en", got.Language)
	assert.Equal(t, []Translation{{Language: "es-MX", Header: "Desvío", Description: "Primera línea.\nSegunda línea."}}, got.Translations)
	assert.Equal(t, " es-mx ", draft.Translations[0].Language, "validating does not change the input slice")

	noDefault := ridertest.PlainFixtureIndex(t)
	_, err = Validate(draft, noDefault, validateNow)
	require.ErrorContains(t, err, "main notice language")
	draft.Language = "en"
	draft.Translations = append(draft.Translations, Translation{Language: "ES-MX", Header: "Otro desvío", Description: "Use otra parada."})
	_, err = Validate(draft, noDefault, validateNow)
	require.ErrorContains(t, err, "language es-MX is already used")
}
