package feedhealth

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestErrorRate(t *testing.T) {
	tests := []struct {
		name string
		r    ReportOutcomes
		want string
	}{
		{"no reports", ReportOutcomes{}, ""},
		{"none rejected", ReportOutcomes{Accepted: 10}, "0.0%"},
		{"all rejected", ReportOutcomes{Invalid: 3}, "100.0%"},
		{"every reason counts", ReportOutcomes{Accepted: 36, Invalid: 1, Unauthorized: 1, RateLimited: 1, ServerError: 1}, "10.0%"},
		{"rounded to one place", ReportOutcomes{Accepted: 2, ServerError: 1}, "33.3%"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, errorRate(tc.r))
		})
	}
}

func TestTopReason(t *testing.T) {
	tests := []struct {
		name string
		r    ReportOutcomes
		want string
	}{
		{"nothing rejected", ReportOutcomes{Accepted: 5}, ""},
		{"invalid", ReportOutcomes{Invalid: 2, Unauthorized: 1}, "invalid"},
		{"unauthorized", ReportOutcomes{Invalid: 1, Unauthorized: 2}, "signed out or not allowed"},
		{"rate limited", ReportOutcomes{RateLimited: 3, ServerError: 2}, "rate limited"},
		{"server error", ReportOutcomes{RateLimited: 2, ServerError: 3}, "server error"},
		{"a tie goes to the reason listed first", ReportOutcomes{Unauthorized: 2, ServerError: 2}, "signed out or not allowed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, topReason(tc.r))
		})
	}
}

func TestNewHealthSummary(t *testing.T) {
	at := func(minute int) time.Time { return healthTestStart.Add(time.Duration(minute) * time.Minute) }
	summary := NewHealthSummary(FeedHealthResponse{
		LastHour: HealthPeriod{
			Reports: ReportOutcomes{Accepted: 1490, Invalid: 6, RateLimited: 4},
			Feed:    FeedOutcomes{Served: 40, Refused: 7, Invalid: 2, ServerError: 1},
		},
		Minutes: []HealthMinute{
			{Minute: at(0), Feed: FeedOutcomes{Served: 3}, Vehicles: 9},
			{Minute: at(1), Feed: FeedOutcomes{Served: 1, Refused: 2}, Vehicles: 8},
			{Minute: at(2), Feed: FeedOutcomes{Refused: 5}, Vehicles: 2},
		},
	})
	assert.Equal(t, healthSummary{
		Vehicles:        8,
		VehiclesNote:    "Last full minute, at 09:16 UTC",
		ReportsAccepted: 1490,
		PerMinute:       "About 25 a minute",
		ReportsRejected: 10,
		ErrorRate:       "0.7%",
		TopReason:       "invalid",
		FeedServed:      40,
		LastFetch:       "09:16",
		FeedRefused:     7,
	}, summary, "the last fetch is the newest minute one was served in, not refused in; the vehicles are the last full minute's, not the one in progress")

	rate := func(accepted uint64) string {
		return NewHealthSummary(FeedHealthResponse{LastHour: HealthPeriod{Reports: ReportOutcomes{Accepted: accepted}}}).PerMinute
	}
	assert.Equal(t, "None in the last hour", rate(0))
	assert.Equal(t, "Under 1 a minute", rate(29))
	assert.Equal(t, "About 1 a minute", rate(30))
	assert.Equal(t, "About 2 a minute", rate(90))
	assert.Empty(t, NewHealthSummary(FeedHealthResponse{}).LastFetch)
}
