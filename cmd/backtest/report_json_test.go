package main

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRun_EventsMachineReadableReport(t *testing.T) {
	file := writeEvents(t, "2026-09-02", "2026-09-03")
	extra, err := os.OpenFile(file, os.O_WRONLY|os.O_APPEND, 0)
	require.NoError(t, err)
	_, err = extra.WriteString(slowDay("2026-09-02"))
	require.NoError(t, err)
	require.NoError(t, extra.Close())

	out, err := backtest(t, "-events", file, "-timezone", "Africa/Nairobi", "-score-from", "2026-09-03", "-format", "json")
	require.NoError(t, err)
	var decoded struct {
		Source       string `json:"source"`
		Timezone     string `json:"timezone"`
		ScoreFrom    string `json:"score_from"`
		RunsReplayed int    `json:"runs_replayed"`
		Overall      struct {
			Predictions int `json:"predictions"`
			Timetable   struct {
				MeanSeconds float64 `json:"mean_seconds"`
			} `json:"timetable"`
		} `json:"overall"`
		Excluded struct {
			DuplicateStopEvents int `json:"duplicate_stop_events"`
		} `json:"excluded"`
		ByHorizon []struct {
			Predictions   int             `json:"predictions"`
			BeforeSeconds *int            `json:"before_seconds"`
			Learned       json.RawMessage `json:"learned"`
		} `json:"by_horizon"`
		ByWeek []struct {
			Week        int `json:"week"`
			Predictions int `json:"predictions"`
		} `json:"by_week"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &decoded), "stdout contains one JSON document")
	assert.Equal(t, "events", decoded.Source)
	assert.Equal(t, "Africa/Nairobi", decoded.Timezone)
	assert.Equal(t, "2026-09-03", decoded.ScoreFrom)
	assert.Equal(t, 2, decoded.RunsReplayed)
	assert.Equal(t, 5, decoded.Excluded.DuplicateStopEvents)
	assert.Equal(t, 10, decoded.Overall.Predictions)
	assert.Equal(t, 108.0, decoded.Overall.Timetable.MeanSeconds)
	require.Len(t, decoded.ByHorizon, 5)
	require.NotNil(t, decoded.ByHorizon[0].BeforeSeconds)
	assert.Equal(t, 300, *decoded.ByHorizon[0].BeforeSeconds)
	assert.Equal(t, 0, decoded.ByHorizon[0].Predictions)
	assert.JSONEq(t, "null", string(decoded.ByHorizon[0].Learned))
	assert.Nil(t, decoded.ByHorizon[4].BeforeSeconds)
	require.Len(t, decoded.ByWeek, 1)
	assert.Equal(t, 1, decoded.ByWeek[0].Week)
	assert.Equal(t, 10, decoded.ByWeek[0].Predictions)
}
