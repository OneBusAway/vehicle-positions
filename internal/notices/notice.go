// Package notices holds rider notices: what an agency tells riders about its
// service, such as a detour, a closed stop or no service on a route. The
// notices in force are published as the GTFS-RT Service Alerts feed.
package notices

import "time"

// Choice is one value of a GTFS-RT enum an admin can pick, with its name in
// words.
type Choice struct {
	// Value is the enum's name in the GTFS-RT spec, as it is stored.
	Value string
	Label string
}

// Effects are the effects a notice can have, in the order the form offers
// them. They are the spec's, without UNKNOWN_EFFECT: apps sort and colour a
// notice by its effect, so one is always chosen.
var Effects = []Choice{
	{"NO_SERVICE", "No service"},
	{"REDUCED_SERVICE", "Reduced service"},
	{"SIGNIFICANT_DELAYS", "Significant delays"},
	{"DETOUR", "Detour"},
	{"ADDITIONAL_SERVICE", "Extra service"},
	{"MODIFIED_SERVICE", "Changed service"},
	{"STOP_MOVED", "Stop moved"},
	{"ACCESSIBILITY_ISSUE", "Accessibility"},
	{"OTHER_EFFECT", "Something else"},
	{"NO_EFFECT", "Information only"},
}

// UnknownCause is the cause of a notice that gives none.
const UnknownCause = "UNKNOWN_CAUSE"

// NoService is the effect apps act on hardest: some show its stop as closed,
// and some take its trips as cancelled.
const NoService = "NO_SERVICE"

// Causes are the causes a notice can give, in the order the form offers them.
var Causes = []Choice{
	{UnknownCause, "Not given"},
	{"CONSTRUCTION", "Construction"},
	{"MAINTENANCE", "Maintenance"},
	{"ACCIDENT", "Accident"},
	{"WEATHER", "Weather"},
	{"TECHNICAL_PROBLEM", "Technical problem"},
	{"POLICE_ACTIVITY", "Police activity"},
	{"MEDICAL_EMERGENCY", "Medical emergency"},
	{"DEMONSTRATION", "Demonstration"},
	{"STRIKE", "Strike"},
	{"HOLIDAY", "Holiday"},
	{"OTHER_CAUSE", "Other"},
}

// Label is value's name in words among choices, and value itself when it is
// not one of them.
func Label(choices []Choice, value string) string {
	for _, c := range choices {
		if c.Value == value {
			return c.Label
		}
	}
	return value
}

func isChoice(choices []Choice, value string) bool {
	for _, c := range choices {
		if c.Value == value {
			return true
		}
	}
	return false
}

// Target is one thing a notice covers: a route, a stop, a route at one stop,
// or, with neither id, the whole network. The ids are the schedule's.
type Target struct {
	RouteID string
	StopID  string
}

// Network reports whether t is the whole network.
func (t Target) Network() bool { return t.RouteID == "" && t.StopID == "" }

// Draft is a notice as an admin writes it.
type Draft struct {
	Effect string
	Cause  string
	// Header is the one line a rider sees first; Description is the rest,
	// with its line breaks. Both are plain text.
	Header      string
	Description string
	// Language tags the main text when provided. Without an explicit tag,
	// legacy notices use the schedule language.
	Language     string
	Translations []Translation
	// URL is a page with more, or "".
	URL string
	// StartsAt and EndsAt are when service is affected. A nil EndsAt is
	// "until further notice".
	StartsAt time.Time
	EndsAt   *time.Time
	Targets  []Target
}

// Notice is a stored notice.
type Notice struct {
	ID int64
	Draft
	CreatedAt time.Time
	UpdatedAt time.Time
	// EndedAt is when an admin ended the notice by hand, nil for one that
	// runs, or ran, to its EndsAt.
	EndedAt *time.Time
}

// The states of a notice. A notice is in the feed while it is Coming or
// Live, so riders hear of it before it starts.
const (
	StateComing = "coming" // service is not affected yet
	StateLive   = "live"   // service is affected now
	StateEnded  = "ended"  // by hand, or its end has passed
)

// State is which of the states n is in at now.
func (n Notice) State(now time.Time) string {
	switch {
	case n.Over(now):
		return StateEnded
	case now.Before(n.StartsAt):
		return StateComing
	default:
		return StateLive
	}
}

// Over reports whether n has ended at now: by hand, or because its end has
// passed. The end is exclusive, as a GTFS-RT TimeRange's is.
func (n Notice) Over(now time.Time) bool {
	return n.EndedAt != nil || (n.EndsAt != nil && !now.Before(*n.EndsAt))
}
