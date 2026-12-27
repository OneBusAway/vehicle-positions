package main

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
)

type replayExclusions struct {
	DuplicateStopEvents  int `json:"duplicate_stop_events"`
	UnknownScheduleTrips int `json:"unknown_schedule_trips"`
	UnmatchedServiceDays int `json:"unmatched_service_days"`
}

type jsonMisses struct {
	MeanSeconds float64 `json:"mean_seconds"`
	P90Seconds  float64 `json:"p90_seconds"`
}

type jsonScores struct {
	Predictions              int         `json:"predictions"`
	Timetable                *jsonMisses `json:"timetable"`
	WithDelay                *jsonMisses `json:"with_delay"`
	Learned                  *jsonMisses `json:"learned"`
	LearnedCloser            int         `json:"learned_closer"`
	DelayOverOneMinuteCloser int         `json:"delay_over_one_minute_closer"`
}

type jsonHorizon struct {
	FromSeconds   int  `json:"from_seconds"`
	BeforeSeconds *int `json:"before_seconds"`
	jsonScores
}

type jsonWeek struct {
	Week int `json:"week"`
	jsonScores
}

type jsonReport struct {
	Source           string           `json:"source"`
	Timezone         string           `json:"timezone"`
	ScoreFrom        string           `json:"score_from,omitempty"`
	RunsReplayed     int              `json:"runs_replayed"`
	StretchesLearned int              `json:"stretches_learned"`
	Excluded         replayExclusions `json:"excluded"`
	Overall          jsonScores       `json:"overall"`
	ByHorizon        []jsonHorizon    `json:"by_horizon"`
	ByWeek           []jsonWeek       `json:"by_week"`
}

func writeJSONReport(w io.Writer, report *arrivals.Report, source, timezone, scoreFrom string, excluded replayExclusions) error {
	out := jsonReport{
		Source: source, Timezone: timezone, ScoreFrom: scoreFrom,
		RunsReplayed: report.Runs, StretchesLearned: report.Stretches, Excluded: excluded,
		Overall:   toJSONScores(&report.All),
		ByHorizon: make([]jsonHorizon, len(report.ByHorizon)),
		ByWeek:    make([]jsonWeek, len(report.ByWeek)),
	}
	bounds := arrivals.Horizons()
	for i := range report.ByHorizon {
		band := jsonHorizon{jsonScores: toJSONScores(&report.ByHorizon[i])}
		if i > 0 {
			band.FromSeconds = int(bounds[i-1].Seconds())
		}
		if i < len(bounds) {
			end := int(bounds[i].Seconds())
			band.BeforeSeconds = &end
		}
		out.ByHorizon[i] = band
	}
	for i := range report.ByWeek {
		out.ByWeek[i] = jsonWeek{Week: i + 1, jsonScores: toJSONScores(&report.ByWeek[i])}
	}
	if err := json.NewEncoder(w).Encode(out); err != nil {
		return fmt.Errorf("write backtest JSON: %w", err)
	}
	return nil
}

func toJSONScores(s *arrivals.Scores) jsonScores {
	return jsonScores{
		Predictions: s.Learned.Count(), LearnedCloser: s.LearnedCloser, DelayOverOneMinuteCloser: s.DelayMuchCloser,
		Timetable: toJSONMisses(&s.Timetable),
		WithDelay: toJSONMisses(&s.Delay),
		Learned:   toJSONMisses(&s.Learned),
	}
}

func toJSONMisses(t *arrivals.Tally) *jsonMisses {
	if t.Count() == 0 {
		return nil
	}
	return &jsonMisses{MeanSeconds: t.Mean().Seconds(), P90Seconds: t.Within(0.9).Seconds()}
}
