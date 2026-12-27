package feedhealth

import (
	"fmt"
	"time"
)

// HealthSummary is the last hour as the Feed health page's tiles show it.
type HealthSummary struct {
	// Vehicles is how many vehicles reported in the last full minute, the
	// one before the minute in progress, which is still filling up.
	Vehicles int
	// VehiclesNote says which minute that was; "None in the last hour" when
	// no vehicle reported in any of them.
	VehiclesNote    string
	ReportsAccepted uint64
	// PerMinute is the accepted reports as a rate over the hour.
	PerMinute       string
	ReportsRejected uint64
	// ErrorRate is the share of reports rejected, as "2.5%"; empty when no
	// report came in, since a rate of nothing is not 0%.
	ErrorRate string
	// TopReason is the most common reason for a rejection; empty when
	// nothing was rejected.
	TopReason  string
	FeedServed uint64
	// LastFetch is the minute the newest fetch was served in, on the UTC
	// clock the page's minutes are on; empty when none was in the hour.
	LastFetch   string
	FeedRefused uint64
}

// LastServedMinute is the start of the latest minute with a served feed
// request, or the zero time if no request succeeded in the health window.
func (snap FeedHealthResponse) LastServedMinute() time.Time {
	for i := len(snap.Minutes) - 1; i >= 0; i-- {
		if minute := snap.Minutes[i]; minute.Feed.Served > 0 {
			return minute.Minute
		}
	}
	return time.Time{}
}

// NewHealthSummary is snap's last hour as the Feed health page's tiles show it.
func NewHealthSummary(snap FeedHealthResponse) HealthSummary {
	p := snap.LastHour
	s := HealthSummary{
		ReportsAccepted: p.Reports.Accepted,
		PerMinute:       "None in the last hour",
		ReportsRejected: p.Reports.Rejected(),
		ErrorRate:       errorRate(p.Reports),
		TopReason:       topReason(p.Reports),
		FeedServed:      p.Feed.Served,
		FeedRefused:     p.Feed.Refused,
	}
	switch perMinute := (p.Reports.Accepted + healthWindowMinutes/2) / healthWindowMinutes; {
	case perMinute > 0:
		s.PerMinute = fmt.Sprintf("About %d a minute", perMinute)
	case p.Reports.Accepted > 0:
		s.PerMinute = "Under 1 a minute"
	}
	if last := snap.LastServedMinute(); !last.IsZero() {
		s.LastFetch = last.UTC().Format("15:04")
	}
	for _, m := range snap.Minutes {
		if m.Vehicles > 0 {
			s.VehiclesNote = "Last full minute, at "
		}
	}
	if n := len(snap.Minutes); s.VehiclesNote == "" || n < 2 {
		s.VehiclesNote = "None in the last hour"
	} else {
		last := snap.Minutes[n-2]
		s.Vehicles = last.Vehicles
		s.VehiclesNote += last.Minute.UTC().Format("15:04") + " UTC"
	}
	return s
}

func errorRate(r ReportOutcomes) string {
	total := r.Total()
	if total == 0 {
		return ""
	}
	return fmt.Sprintf("%.1f%%", float64(r.Rejected())*100/float64(total))
}

// topReason names the most common rejection. A tie goes to the reason listed
// first, in the order the Feed health page lists them.
func topReason(r ReportOutcomes) string {
	reasons := []struct {
		label string
		count uint64
	}{
		{"invalid", r.Invalid},
		{"signed out or not allowed", r.Unauthorized},
		{"rate limited", r.RateLimited},
		{"server error", r.ServerError},
	}
	best, bestCount := "", uint64(0)
	for _, reason := range reasons {
		if reason.count > bestCount {
			best, bestCount = reason.label, reason.count
		}
	}
	return best
}
