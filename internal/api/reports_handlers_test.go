package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func getServiceReport(t *testing.T, r *reporting.ServiceReporter, query string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/reports/service"+query, nil)
	rec := httptest.NewRecorder()
	HandleServiceReport(r).ServeHTTP(rec, req)
	return rec
}

func TestHandleServiceReport_JSON(t *testing.T) {
	r, _, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)

	rec := getServiceReport(t, r, "?date=2026-09-02")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))

	var body struct {
		Date         string `json:"date"`
		Timezone     string `json:"timezone"`
		OnTimeEarlyS int    `json:"on_time_early_s"`
		OnTimeLateS  int    `json:"on_time_late_s"`
		Routes       []struct {
			RouteID        string   `json:"route_id"`
			TripsScheduled int      `json:"trips_scheduled"`
			TripsRun       int      `json:"trips_run"`
			OnTimePercent  *float64 `json:"on_time_percent"`
			UnknownPercent *float64 `json:"unknown_percent"`
			Trips          []struct {
				GtfsTripID          string            `json:"gtfs_trip_id"`
				ScheduledDeparture  string            `json:"scheduled_departure"`
				Runs                []json.RawMessage `json:"runs"`
				DepartureDeviationS *int              `json:"departure_deviation_s"`
			} `json:"trips"`
		} `json:"routes"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "2026-09-02", body.Date)
	assert.Equal(t, "America/Los_Angeles", body.Timezone)
	assert.Equal(t, 60, body.OnTimeEarlyS)
	assert.Equal(t, 300, body.OnTimeLateS)
	require.Len(t, body.Routes, 3)
	r1 := body.Routes[1]
	assert.Equal(t, "R1", r1.RouteID)
	assert.Equal(t, 7, r1.TripsScheduled)
	assert.Equal(t, 5, r1.TripsRun)
	require.NotNil(t, r1.OnTimePercent)
	assert.Equal(t, 64.3, *r1.OnTimePercent)
	assert.Equal(t, "2026-09-02T08:00:00-07:00", r1.Trips[0].ScheduledDeparture, "times on the agency's clock")
	assert.Contains(t, rec.Body.String(), `"runs":[]`, "a trip not run has an empty list of runs")
	assert.Contains(t, rec.Body.String(), `"departure_deviation_s":null`)
}

func TestHandleServiceReport_CSVMatchesJSON(t *testing.T) {
	r, _, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)

	jsonRec := getServiceReport(t, r, "?date=2026-09-02")
	require.Equal(t, http.StatusOK, jsonRec.Code)
	var rep reporting.ServiceReport
	require.NoError(t, json.Unmarshal(jsonRec.Body.Bytes(), &rep))

	rec := getServiceReport(t, r, "?date=2026-09-02&format=csv")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "text/csv", rec.Header().Get("Content-Type"))
	assert.Equal(t, `attachment; filename="service-report-2026-09-02.csv"`, rec.Header().Get("Content-Disposition"))

	records, err := csv.NewReader(rec.Body).ReadAll()
	require.NoError(t, err)
	require.Len(t, records, 1+len(rep.Routes))
	assert.Equal(t, serviceReportCSVHeader, records[0])
	assert.Equal(t, []string{"2026-09-02", "R1", "1", "Straight", "7", "5", "9", "3", "2", "1", "64.3", "6.7"}, records[2])
	for i, route := range rep.Routes {
		assert.Equal(t, csvRow(rep.Date, route), records[i+1], "row %d", i+1)
	}
}

func TestHandleServiceReport_PeriodExports(t *testing.T) {
	r, _, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	for _, tc := range []struct {
		days  int
		first string
	}{
		{7, "2026-08-27"},
		{28, "2026-08-06"},
	} {
		t.Run(strconv.Itoa(tc.days)+" days", func(t *testing.T) {
			rec := getServiceReport(t, r, "?date=2026-09-02&format=csv&days="+strconv.Itoa(tc.days))
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Equal(t, `attachment; filename="service-report-`+tc.first+`-to-2026-09-02.csv"`, rec.Header().Get("Content-Disposition"))
			records, err := csv.NewReader(rec.Body).ReadAll()
			require.NoError(t, err)
			require.Greater(t, len(records), 1)
			assert.Equal(t, append(append([]string(nil), serviceReportCSVHeader...), "gaps_judged", "bunched", "long_gaps", "gaps_unknown", "extra_wait_s"), records[0])
			assert.Equal(t, tc.first, records[1][0])
			assert.Equal(t, "2026-09-02", records[len(records)-1][0])
			var route []string
			for _, row := range records[1:] {
				if row[0] == "2026-09-02" && row[1] == "R1" {
					route = row
				}
			}
			require.NotNil(t, route)
			assert.Equal(t, []string{"2026-09-02", "R1", "1", "Straight", "7", "5", "9", "3", "2", "1", "64.3", "6.7"}, route[:12])

			jsonRec := getServiceReport(t, r, "?date=2026-09-02&format=json&days="+strconv.Itoa(tc.days))
			require.Equal(t, http.StatusOK, jsonRec.Code, jsonRec.Body.String())
			var period struct {
				FirstDate string           `json:"first_date"`
				Date      string           `json:"date"`
				Days      int              `json:"days"`
				Rows      []map[string]any `json:"rows"`
			}
			require.NoError(t, json.Unmarshal(jsonRec.Body.Bytes(), &period))
			assert.Equal(t, tc.first, period.FirstDate)
			assert.Equal(t, "2026-09-02", period.Date)
			assert.Equal(t, tc.days, period.Days)
			require.Len(t, period.Rows, len(records)-1)
			for i, row := range period.Rows {
				assert.Equal(t, records[i+1][0], row["date"])
				assert.Equal(t, records[i+1][1], row["route_id"])
				if row["date"] == period.Date && row["route_id"] == "R1" {
					assert.Equal(t, float64(7), row["trips_scheduled"])
					assert.Equal(t, float64(5), row["trips_run"])
					assert.Equal(t, float64(9), row["stops_on_time"])
					assert.Contains(t, row, "extra_wait_s")
				}
			}
		})
	}
	for _, query := range []string{"?days=8&format=csv", "?days=7", "?days=999999999&format=csv"} {
		assert.Equal(t, http.StatusBadRequest, getServiceReport(t, r, query).Code, query)
	}
}

func TestHandleServiceReport_PeriodExportsIncludeStoredGaps(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	day := time.Date(2026, time.August, 31, 0, 0, 0, 0, time.UTC)
	date := day.Format(reporting.ReportDateLayout)
	settings := reportertest.Settings
	stored := reporting.NewDayTotals(&reporting.ServiceReport{Date: date}, settings)
	stored.Routes = []reporting.RouteDayTotals{{
		RouteID: "R-stored", ShortName: "=1", LongName: "Stored frequent service",
		Hours: []reporting.HourTotals{{Hour: 8, Scheduled: 10, Run: 9}},
		Gaps: []reporting.DirectionGapTotals{{Hours: []reporting.GapHourTotals{{Hour: 8, GapCounts: reporting.GapCounts{
			Gaps: 3, Bunched: 1, LongGaps: 1, Unknown: 2,
			SumGapS: 1800, SumGapSq: 1260000, SumScheduledS: 1800, SumScheduledSq: 1080000,
		}}}}},
	}}
	store.Days = map[string]reporting.StoredServiceDay{
		date: {Date: day, OnTimeEarly: settings.OnTimeEarly, OnTimeLate: settings.OnTimeLate, Totals: stored},
	}
	jsonRec := getServiceReport(t, r, "?date=2026-09-02&format=json&days=7")
	require.Equal(t, http.StatusOK, jsonRec.Code, jsonRec.Body.String())
	var period servicePeriodReport
	require.NoError(t, json.Unmarshal(jsonRec.Body.Bytes(), &period))
	var saved *servicePeriodRow
	for i := range period.Rows {
		if period.Rows[i].Date == date && period.Rows[i].RouteID == "R-stored" {
			saved = &period.Rows[i]
			break
		}
	}
	require.NotNil(t, saved, "the JSON omitted the day already kept in the database")
	assert.Equal(t, "=1", saved.ShortName)
	assert.Equal(t, 3, saved.GapsJudged)
	require.NotNil(t, saved.ExtraWaitS)
	assert.Equal(t, 50, *saved.ExtraWaitS)

	rec := getServiceReport(t, r, "?date=2026-09-02&format=csv&days=7")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	rows, err := csv.NewReader(rec.Body).ReadAll()
	require.NoError(t, err)
	for _, row := range rows[1:] {
		if row[0] == date {
			assert.Equal(t, []string{date, "R-stored", "'=1", "Stored frequent service", "10", "9", "0", "0", "0", "0", "", "", "3", "1", "1", "2", "50"}, row)
			return
		}
	}
	t.Fatal("the CSV omitted the day already kept in the database")
}

// csvRow is a JSON route row as the CSV should have it.
func csvRow(date string, r reporting.RouteReport) []string {
	percent := func(p *float64) string {
		if p == nil {
			return ""
		}
		return strconv.FormatFloat(*p, 'f', 1, 64)
	}
	return []string{date, r.RouteID, r.ShortName, r.LongName,
		strconv.Itoa(r.TripsScheduled), strconv.Itoa(r.TripsRun),
		strconv.Itoa(r.StopsOnTime), strconv.Itoa(r.StopsEarly), strconv.Itoa(r.StopsLate), strconv.Itoa(r.StopsUnknown),
		percent(r.OnTimePercent), percent(r.UnknownPercent)}
}

func TestHandleServiceReport_CSVEscapesFormulas(t *testing.T) {
	ix := ridertest.FixtureIndexEdited(t, func(name string, body []byte) []byte {
		if name == "routes.txt" {
			return []byte(strings.Replace(string(body), "R1,A,1,Straight", "R1,A,=1,@Straight", 1))
		}
		return body
	})
	r := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return ix }, reportertest.Settings)

	rec := getServiceReport(t, r, "?date=2026-09-02&format=csv")
	require.Equal(t, http.StatusOK, rec.Code)
	records, err := csv.NewReader(rec.Body).ReadAll()
	require.NoError(t, err)
	var r1 []string
	for _, rec := range records {
		if rec[1] == "R1" {
			r1 = rec
		}
	}
	require.NotNil(t, r1)
	assert.Equal(t, "'=1", r1[2])
	assert.Equal(t, "'@Straight", r1[3])
}

func TestHandleServiceReport_EmptyDay(t *testing.T) {
	r, _, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow.AddDate(0, 0, 10))

	rec := getServiceReport(t, r, "?date=2026-09-06")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"routes":[]`)

	rec = getServiceReport(t, r, "?date=2026-09-06&format=csv")
	require.Equal(t, http.StatusOK, rec.Code)
	records, err := csv.NewReader(rec.Body).ReadAll()
	require.NoError(t, err)
	assert.Equal(t, [][]string{serviceReportCSVHeader}, records)
}

func TestHandleServiceReport_DefaultsToYesterday(t *testing.T) {
	r, _, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)

	rec := getServiceReport(t, r, "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"date":"2026-09-03"`)
}

func stoppedServiceReporter(t *testing.T) *reporting.ServiceReporter {
	t.Helper()
	r, _, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	require.NoError(t, r.Stop(context.Background()))
	return r
}

func TestHandleServiceReport_Errors(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	cases := []struct {
		name    string
		r       *reporting.ServiceReporter
		query   string
		status  int
		message string
	}{
		{"a date not in YYYY-MM-DD", r, "?date=2026-9-2", http.StatusBadRequest, "date must be YYYY-MM-DD"},
		{"a date that does not exist", r, "?date=2026-02-30", http.StatusBadRequest, "date must be YYYY-MM-DD"},
		{"a year too far out to read the days around", r, "?date=9999-12-31", http.StatusBadRequest, "date must be YYYY-MM-DD"},
		{"an unknown format", r, "?date=2026-09-02&format=xml", http.StatusBadRequest, "format must be json or csv"},
		{"no schedule loaded", reporting.NewServiceReporter(store, func() *rider.Index { return nil }, reportertest.Settings), "?date=2026-09-02", http.StatusServiceUnavailable, "schedule data unavailable"},
		{"reporter is stopping", stoppedServiceReporter(t), "?date=2026-09-02", http.StatusServiceUnavailable, "service reporter is shutting down"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := getServiceReport(t, tc.r, tc.query)
			require.Equal(t, tc.status, rec.Code)
			var body map[string]string
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			assert.Equal(t, tc.message, body["error"])
		})
	}

	t.Run("a database error", func(t *testing.T) {
		errReporter, errStore, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
		t.Cleanup(func() { require.NoError(t, errReporter.Stop(context.Background())) })
		errStore.SetErr(errors.New("database down"))
		rec := getServiceReport(t, errReporter, "?date=2026-09-02")
		require.Equal(t, http.StatusInternalServerError, rec.Code)
		assert.NotContains(t, rec.Body.String(), "database down")
	})
}

func getDriverReport(t *testing.T, r *reporting.ServiceReporter, query string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/reports/drivers"+query, nil)
	rec := httptest.NewRecorder()
	HandleDriverReport(r).ServeHTTP(rec, req)
	return rec
}

func TestHandleDriverReport_JSON(t *testing.T) {
	r, _, _ := reportertest.NewDriverReporter(t)

	rec := getDriverReport(t, r, "?date=2026-09-03&days=28")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))

	var body reporting.DriverPeriodReport
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "2026-08-07", body.FirstDate)
	assert.Equal(t, "2026-09-03", body.Date)
	assert.Equal(t, 28, body.Days)
	assert.Equal(t, "America/Los_Angeles", body.Timezone)
	assert.Equal(t, 60, body.OnTimeEarlyS)
	assert.Equal(t, 300, body.OnTimeLateS)
	require.Len(t, body.Drivers, 4)
	brian := body.Drivers[1]
	assert.Equal(t, "Brian", brian.DriverName)
	assert.Equal(t, 40, brian.TripsRun)
	assert.Equal(t, 40, brian.FirstStopsEarly)
	assert.Equal(t, reporting.DriverCompared, brian.Comparison.Status)
	require.NotNil(t, brian.Comparison.DifferencePoints)
	assert.Equal(t, -22.2, *brian.Comparison.DifferencePoints)
	assert.True(t, brian.Comparison.Marked)
	assert.Len(t, brian.Days, 28)
	assert.Contains(t, rec.Body.String(), `"comparison":{"status":"no_other_driver","trips":0,"stops":0,"others_stops":0,"on_time_percent":null,"others_on_time_percent":null,"difference_points":null,"marked":false}`)
}

func TestHandleDriverReport_Defaults(t *testing.T) {
	r, _, _ := reportertest.NewDriverReporter(t)

	rec := getDriverReport(t, r, "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"first_date":"2026-08-28","date":"2026-09-03","days":7`, "the 7 days to yesterday")

	rec = getDriverReport(t, r, "?date=2026-08-30&days=1")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"drivers":[]`, "a day nobody drove")
}

func TestHandleDriverReport_Errors(t *testing.T) {
	r, store, _ := reportertest.NewDriverReporter(t)
	cases := []struct {
		name    string
		r       *reporting.ServiceReporter
		query   string
		status  int
		message string
	}{
		{"a date not in YYYY-MM-DD", r, "?date=2026-9-2", http.StatusBadRequest, "date must be YYYY-MM-DD"},
		{"a period the page does not offer", r, "?days=14", http.StatusBadRequest, "days must be 1, 7 or 28"},
		{"no days", r, "?days=0", http.StatusBadRequest, "days must be 1, 7 or 28"},
		{"days that is not a number", r, "?days=week", http.StatusBadRequest, "days must be 1, 7 or 28"},
		{"no schedule loaded", reporting.NewServiceReporter(store, func() *rider.Index { return nil }, reportertest.Settings), "?date=2026-09-02", http.StatusServiceUnavailable, "schedule data unavailable"},
		{"reporter is stopping", stoppedServiceReporter(t), "?date=2026-09-02", http.StatusServiceUnavailable, "service reporter is shutting down"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := getDriverReport(t, tc.r, tc.query)
			require.Equal(t, tc.status, rec.Code)
			var body map[string]string
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			assert.Equal(t, tc.message, body["error"])
		})
	}

	t.Run("a database error", func(t *testing.T) {
		errReporter, errStore, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
		t.Cleanup(func() { require.NoError(t, errReporter.Stop(context.Background())) })
		errStore.SetErr(errors.New("database down"))
		rec := getDriverReport(t, errReporter, "?date=2026-09-02")
		require.Equal(t, http.StatusInternalServerError, rec.Code)
		assert.NotContains(t, rec.Body.String(), "database down")
	})
}

// TestHandleDriverReport_CSVMatchesJSON: the CSV has a line for each driver
// of the JSON, with the same figures.
func TestHandleDriverReport_CSVMatchesJSON(t *testing.T) {
	r, _, _ := reportertest.NewDriverReporter(t)

	rec := getDriverReport(t, r, "?date=2026-09-03&days=28&format=csv")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "text/csv", rec.Header().Get("Content-Type"))
	assert.Equal(t, `attachment; filename="driver-report-2026-08-07-to-2026-09-03.csv"`, rec.Header().Get("Content-Disposition"))
	records, err := csv.NewReader(rec.Body).ReadAll()
	require.NoError(t, err)

	var body reporting.DriverPeriodReport
	require.NoError(t, json.Unmarshal(getDriverReport(t, r, "?date=2026-09-03&days=28").Body.Bytes(), &body))
	require.Len(t, records, 1+len(body.Drivers))
	assert.Equal(t, driverReportCSVHeader, records[0])
	assert.Equal(t, []string{
		"2026-08-07", "2026-09-03", "1", "Asha", "40",
		"120", "0", "0", "0", "100.0", "0.0",
		"40", "0", "0",
		"compared", "40", "120", "180", "100.0", "66.7", "33.3", "false",
	}, records[1])
	assert.Equal(t, []string{
		"2026-08-07", "2026-09-03", "2", "Brian", "40",
		"80", "40", "0", "0", "66.7", "0.0",
		"0", "40", "0",
		"compared", "40", "120", "180", "66.7", "88.9", "-22.2", "true",
	}, records[2])
	assert.Equal(t, []string{
		"2026-08-07", "2026-09-03", "4", "Dalia", "2",
		"3", "0", "0", "0", "100.0", "0.0",
		"1", "0", "0",
		"no_other_driver", "0", "0", "0", "", "", "", "false",
	}, records[4], "with nothing to compare the shares are empty")
	for i, d := range body.Drivers {
		assert.Equal(t, strconv.FormatInt(d.UserID, 10), records[i+1][2])
		assert.Equal(t, strconv.Itoa(d.TripsRun), records[i+1][4])
		assert.Equal(t, d.Comparison.Status, records[i+1][14])
	}
}

func TestHandleDriverReport_CSVOfADay(t *testing.T) {
	r, _, _ := reportertest.NewDriverReporter(t)

	rec := getDriverReport(t, r, "?date=2026-08-30&days=1&format=csv")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, `attachment; filename="driver-report-2026-08-30.csv"`, rec.Header().Get("Content-Disposition"))
	records, err := csv.NewReader(rec.Body).ReadAll()
	require.NoError(t, err)
	assert.Equal(t, [][]string{driverReportCSVHeader}, records, "a day nobody drove is the header alone")

	rec = getDriverReport(t, r, "?format=xml")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "format must be json or csv")
}

// A driver's name is typed by an admin, and one starting like a formula
// must not run in the spreadsheet the CSV is opened in.
func TestHandleDriverReport_CSVEscapesFormulas(t *testing.T) {
	r, store, _ := reportertest.NewDriverReporter(t)
	store.Names = map[int64]string{1: "=HYPERLINK(\"http://evil.example\")", 2: "Brian", 3: "Chege", 4: "Dalia"}

	rec := getDriverReport(t, r, "?date=2026-09-03&days=7&format=csv")
	require.Equal(t, http.StatusOK, rec.Code)
	records, err := csv.NewReader(rec.Body).ReadAll()
	require.NoError(t, err)
	require.Len(t, records, 5)
	assert.Equal(t, "'=HYPERLINK(\"http://evil.example\")", records[1][3])
	for _, record := range records[1:] {
		assert.NotContains(t, "=+-@", record[3][:1])
	}
}

// TestHandleDriverReport_ConcurrentErrToggle verifies that toggling store
// errors while DriverReport reads run in background goroutines is race-free
// (#1091).
func TestHandleDriverReport_ConcurrentErrToggle(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	t.Cleanup(func() { require.NoError(t, r.Stop(context.Background())) })

	dbErr := errors.New("database down")
	handler := HandleDriverReport(r)
	var writer sync.WaitGroup
	stop := make(chan struct{})

	writer.Add(1)
	go func() {
		defer writer.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if i%2 == 0 {
				store.SetErr(dbErr)
			} else {
				store.SetErr(nil)
			}
		}
	}()

	var readers sync.WaitGroup
	for range 4 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for range 10 {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/reports/drivers?date=2026-09-04&days=7", nil)
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				assert.Contains(t, []int{http.StatusOK, http.StatusInternalServerError}, rec.Code)
			}
		}()
	}
	readers.Wait()
	close(stop)
	writer.Wait()
	store.SetErr(nil)
}
