package alerting_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// historyClear is one ClearAlert call.
type historyClear struct {
	id int64
	at time.Time
}

// historyLeftOpen is one ClearAlertsLeftOpen call.
type historyLeftOpen struct {
	keep []int64
	at   time.Time
}

// fakeAlertHistory is an AlertHistoryStore that records each call. Each raise
// gets the next id, and raiseErr and clearErr fail the calls while set. With
// clearCommits, a clear that fails is recorded all the same, as one whose
// reply was lost after it committed.
type fakeAlertHistory struct {
	mu           sync.Mutex
	nextID       int64
	raised       []alerting.AlertEntry
	cleared      []historyClear
	leftOpen     []historyLeftOpen
	raiseErr     error
	clearErr     error
	clearCommits bool
}

func (f *fakeAlertHistory) RaiseAlert(_ context.Context, a alerting.AlertEntry) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.raiseErr != nil {
		return 0, f.raiseErr
	}
	f.nextID++
	f.raised = append(f.raised, a)
	return f.nextID, nil
}

func (f *fakeAlertHistory) ClearAlert(_ context.Context, id int64, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.clearErr != nil && !f.clearCommits {
		return f.clearErr
	}
	f.cleared = append(f.cleared, historyClear{id, at})
	return f.clearErr
}

func (f *fakeAlertHistory) ClearAlertsLeftOpen(_ context.Context, keep []int64, at time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.leftOpen = append(f.leftOpen, historyLeftOpen{keep, at})
	return 0, nil
}

func (f *fakeAlertHistory) failRaises(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.raiseErr = err
}

func (f *fakeAlertHistory) failClears(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clearErr = err
	f.clearCommits = false
}

func (f *fakeAlertHistory) failClearsAfterCommit(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clearErr = err
	f.clearCommits = true
}

func (f *fakeAlertHistory) raisedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.raised)
}

// startRecorder starts a recorder that never checks by itself, so the test
// calls check, and stops it when the test ends. The watcher started at
// alertingtest.AlertT0, and the rows a restart left open are settled ten minutes later.
func startRecorder(t *testing.T, store alerting.AlertHistoryStore, source alerting.AlertSource) *alerting.AlertRecorder {
	t.Helper()
	r := alerting.NewAlertRecorder(store, source, alertingtest.AlertT0, 10*time.Minute, time.Hour)
	t.Cleanup(r.Stop)
	return r
}

func TestAlertRecorder_RaisedThenCleared(t *testing.T) {
	store := &fakeAlertHistory{}
	source := &alertingtest.ScriptedAlerts{}
	r := startRecorder(t, store, source)
	quiet := alertingtest.WebhookAlert(alerting.AlertQuiet)

	source.Set(nil, quiet)
	r.Check(alertingtest.AlertT0.Add(6 * time.Minute))
	source.Set(nil)
	r.Check(alertingtest.AlertT0.Add(7 * time.Minute))

	assert.Equal(t, []alerting.AlertEntry{quiet}, store.raised, "raised once, as the watcher listed it")
	assert.Equal(t, []historyClear{{1, alertingtest.AlertT0.Add(7 * time.Minute)}}, store.cleared, "its row cleared at the check it went")
}

func TestAlertRecorder_RaisedAgainAfterItClears(t *testing.T) {
	store := &fakeAlertHistory{}
	source := &alertingtest.ScriptedAlerts{}
	r := startRecorder(t, store, source)

	for i, alerts := range [][]alerting.AlertEntry{{alertingtest.WebhookAlert(alerting.AlertQuiet)}, nil, {alertingtest.WebhookAlert(alerting.AlertQuiet)}, nil} {
		source.Set(nil, alerts...)
		r.Check(alertingtest.AlertT0.Add(time.Duration(6+i) * time.Minute))
	}

	assert.Len(t, store.raised, 2, "an alert that comes back is a new row")
	assert.Equal(t, []historyClear{{1, alertingtest.AlertT0.Add(7 * time.Minute)}, {2, alertingtest.AlertT0.Add(9 * time.Minute)}}, store.cleared)
}

func TestAlertRecorder_OneRowWhileTheAlertStays(t *testing.T) {
	store := &fakeAlertHistory{}
	source := &alertingtest.ScriptedAlerts{}
	r := startRecorder(t, store, source)

	// A not-moving vehicle's since can shift while the alert stays.
	for i := range 3 {
		a := alertingtest.WebhookAlert(alerting.AlertNotMoving)
		a.Since = a.Since.Add(time.Duration(i) * time.Minute)
		source.Set(nil, a)
		r.Check(alertingtest.AlertT0.Add(time.Duration(6+i) * time.Minute))
	}

	assert.Len(t, store.raised, 1, "the same alert across checks is one row")
	assert.Empty(t, store.cleared)
}

func TestAlertRecorder_ChangeOfKindIsTwoAlerts(t *testing.T) {
	store := &fakeAlertHistory{}
	source := &alertingtest.ScriptedAlerts{}
	r := startRecorder(t, store, source)

	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertOffRoute))
	r.Check(alertingtest.AlertT0.Add(6 * time.Minute))
	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertNotMoving))
	r.Check(alertingtest.AlertT0.Add(7 * time.Minute))

	require.Len(t, store.raised, 2)
	assert.Equal(t, alerting.AlertNotMoving, store.raised[1].Kind)
	assert.Equal(t, []historyClear{{1, alertingtest.AlertT0.Add(7 * time.Minute)}}, store.cleared)
}

func TestAlertRecorder_FailedCheckChangesNothing(t *testing.T) {
	store := &fakeAlertHistory{}
	source := &alertingtest.ScriptedAlerts{}
	r := startRecorder(t, store, source)

	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	r.Check(alertingtest.AlertT0.Add(6 * time.Minute))
	source.Set(errors.New("database down"))
	r.Check(alertingtest.AlertT0.Add(7 * time.Minute))
	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	r.Check(alertingtest.AlertT0.Add(8 * time.Minute))

	assert.Len(t, store.raised, 1, "an outage neither clears an alert nor raises it again")
	assert.Empty(t, store.cleared)
}

func TestAlertRecorder_FailedWritesAreTriedAgain(t *testing.T) {
	alertingtest.CaptureWebhookLogs(t)
	store := &fakeAlertHistory{}
	source := &alertingtest.ScriptedAlerts{}
	r := startRecorder(t, store, source)

	store.failRaises(errors.New("database down"))
	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	r.Check(alertingtest.AlertT0.Add(6 * time.Minute))
	store.failRaises(nil)
	r.Check(alertingtest.AlertT0.Add(7 * time.Minute))
	require.Len(t, store.raised, 1, "a raise that failed is made at the next check")

	store.failClears(errors.New("database down"))
	source.Set(nil)
	r.Check(alertingtest.AlertT0.Add(8 * time.Minute))
	store.failClears(nil)
	r.Check(alertingtest.AlertT0.Add(9 * time.Minute))
	assert.Equal(t, []historyClear{{1, alertingtest.AlertT0.Add(8 * time.Minute)}}, store.cleared, "a clear that failed is made at the next check, at the time the alert went")
}

// TestAlertRecorder_WritesCutShortByStopAreNotErrors: Stop cancels a check in
// flight, and the writes that cuts short are no more worth an ERROR line than
// the list is. The same failures on a running recorder are.
func TestAlertRecorder_WritesCutShortByStopAreNotErrors(t *testing.T) {
	for _, stopped := range []bool{true, false} {
		t.Run(fmt.Sprintf("stopped %v", stopped), func(t *testing.T) {
			store := &fakeAlertHistory{}
			source := &alertingtest.ScriptedAlerts{}
			r := startRecorder(t, store, source)
			source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
			r.Check(alertingtest.AlertT0.Add(6 * time.Minute))
			require.Len(t, store.raised, 1)

			// The quiet alert has gone and another has come, so the next check
			// has a clear and a raise to make, and both fail as cancelled.
			logs := alertingtest.CaptureWebhookLogs(t)
			if stopped {
				r.Cancel()
			}
			store.failRaises(context.Canceled)
			store.failClears(context.Canceled)
			source.Set(nil, alertingtest.WebhookAlert(alerting.AlertNotMoving))
			r.Check(alertingtest.AlertT0.Add(7 * time.Minute))

			if stopped {
				assert.NotContains(t, logs.String(), "level=ERROR")
			} else {
				assert.Equal(t, 2, strings.Count(logs.String(), "level=ERROR"), logs.String())
			}
		})
	}
}

func TestAlertRecorder_RaisedAgainAfterAClearThatFailed(t *testing.T) {
	alertingtest.CaptureWebhookLogs(t)
	store := &fakeAlertHistory{}
	source := &alertingtest.ScriptedAlerts{}
	r := startRecorder(t, store, source)

	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	r.Check(alertingtest.AlertT0.Add(6 * time.Minute))
	store.failClearsAfterCommit(errors.New("connection reset"))
	source.Set(nil)
	r.Check(alertingtest.AlertT0.Add(7 * time.Minute))
	store.failClears(nil)
	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	r.Check(alertingtest.AlertT0.Add(8 * time.Minute))
	r.Check(alertingtest.AlertT0.Add(9 * time.Minute))
	source.Set(nil)
	r.Check(alertingtest.AlertT0.Add(10 * time.Minute))

	assert.Len(t, store.raised, 2, "the clear may have gone through, so the alert that comes back is raised again, once")
	assert.Equal(t, []historyClear{{1, alertingtest.AlertT0.Add(7 * time.Minute)}, {2, alertingtest.AlertT0.Add(10 * time.Minute)}}, store.cleared,
		"and it clears by the row that raise gave")
}

func TestAlertRecorder_LeftOpenClearedOnceSettled(t *testing.T) {
	store := &fakeAlertHistory{}
	source := &alertingtest.ScriptedAlerts{}
	r := startRecorder(t, store, source)
	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))

	r.Check(alertingtest.AlertT0.Add(9 * time.Minute))
	assert.Empty(t, store.leftOpen, "before settle, an alert left open may still come back")

	r.Check(alertingtest.AlertT0.Add(10 * time.Minute))
	r.Check(alertingtest.AlertT0.Add(11 * time.Minute))
	assert.Equal(t, []historyLeftOpen{{[]int64{1}, alertingtest.AlertT0}}, store.leftOpen,
		"once settled, every row but the alerts open now is cleared at the start, once")
}

func TestAlertRecorder_LeftOpenWithNoneOpenClearsThemAll(t *testing.T) {
	store := &fakeAlertHistory{}
	r := startRecorder(t, store, &alertingtest.ScriptedAlerts{})

	r.Check(alertingtest.AlertT0.Add(10 * time.Minute))

	require.Len(t, store.leftOpen, 1)
	assert.NotNil(t, store.leftOpen[0].keep, "a nil keep reaches Postgres as NULL, which keeps every row")
	assert.Empty(t, store.leftOpen[0].keep)
}

func TestAlertRecorder_LeftOpenWaitsForTheRaises(t *testing.T) {
	alertingtest.CaptureWebhookLogs(t)
	store := &fakeAlertHistory{}
	source := &alertingtest.ScriptedAlerts{}
	r := startRecorder(t, store, source)

	store.failRaises(errors.New("database down"))
	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	r.Check(alertingtest.AlertT0.Add(10 * time.Minute))
	assert.Empty(t, store.leftOpen, "a raise that failed may have opened its row, which must not be cleared")

	store.failRaises(nil)
	r.Check(alertingtest.AlertT0.Add(11 * time.Minute))
	assert.Equal(t, []historyLeftOpen{{[]int64{1}, alertingtest.AlertT0}}, store.leftOpen)
}

func TestAlertRecorder_ARaiseThatFailedIsMadeWhenTheAlertHasGone(t *testing.T) {
	alertingtest.CaptureWebhookLogs(t)
	store := &fakeAlertHistory{}
	source := &alertingtest.ScriptedAlerts{}
	r := startRecorder(t, store, source)
	quiet := alertingtest.WebhookAlert(alerting.AlertQuiet)

	store.failRaises(errors.New("database down"))
	source.Set(nil, quiet)
	r.Check(alertingtest.AlertT0.Add(9 * time.Minute))
	source.Set(nil)
	r.Check(alertingtest.AlertT0.Add(10 * time.Minute))
	assert.Empty(t, store.leftOpen, "the failed raise may have opened its row, so the rows left open wait while it fails")

	store.failRaises(nil)
	r.Check(alertingtest.AlertT0.Add(11 * time.Minute))
	r.Check(alertingtest.AlertT0.Add(12 * time.Minute))
	assert.Equal(t, []alerting.AlertEntry{quiet}, store.raised, "raised once, though it went before a raise went through")
	assert.Equal(t, []historyClear{{1, alertingtest.AlertT0.Add(10 * time.Minute)}}, store.cleared, "and cleared at the check that found it gone")
	assert.Equal(t, []historyLeftOpen{{[]int64{}, alertingtest.AlertT0}}, store.leftOpen, "then the rows left open are settled")
}

// TestAlertRecorder_AWriteTriedAgainRecordsWhenTheAlertWent: a raise or a
// clear that fails while the database is down is made once it is back, and
// the row is cleared at the check that first found the alert gone, not at the
// check the write went through at. Cleared then, the alert's Lasted on the
// Alerts page, and in Analytics, took in the whole outage.
func TestAlertRecorder_AWriteTriedAgainRecordsWhenTheAlertWent(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(*fakeAlertHistory, error)
	}{
		{"a raise", (*fakeAlertHistory).failRaises},
		{"a clear", (*fakeAlertHistory).failClears},
	} {
		t.Run(tc.name, func(t *testing.T) {
			alertingtest.CaptureWebhookLogs(t)
			store := &fakeAlertHistory{}
			source := &alertingtest.ScriptedAlerts{}
			r := startRecorder(t, store, source)

			tc.fail(store, errors.New("database down"))
			source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
			r.Check(alertingtest.AlertT0.Add(6 * time.Minute))
			source.Set(nil)
			r.Check(alertingtest.AlertT0.Add(7 * time.Minute))
			r.Check(alertingtest.AlertT0.Add(8 * time.Minute))
			tc.fail(store, nil)
			r.Check(alertingtest.AlertT0.Add(30 * time.Minute))

			require.Equal(t, 1, store.raisedCount())
			assert.Equal(t, []historyClear{{1, alertingtest.AlertT0.Add(7 * time.Minute)}}, store.cleared, "cleared when the alert went")
		})
	}
}

func TestAlertHistorySettle(t *testing.T) {
	assert.Equal(t, 11*time.Minute, alerting.AlertHistorySettle(alertingtest.OffRouteSettings), "ALERT_STOPPED_AFTER's 10 minutes and one more")

	settings := alertingtest.OffRouteSettings
	settings.OffRouteAfter = 20 * time.Minute
	assert.Equal(t, 21*time.Minute, alerting.AlertHistorySettle(settings))
	settings.QuietAfter = 30 * time.Minute
	assert.Equal(t, 31*time.Minute, alerting.AlertHistorySettle(settings))
	settings.BunchedAfter = 40 * time.Minute
	assert.Equal(t, 41*time.Minute, alerting.AlertHistorySettle(settings), "a bunched vehicle is found again only after ALERT_BUNCHED_AFTER")
}

func TestStartAlertJobs(t *testing.T) {
	ix := func() *rider.Index { return nil }

	t.Run("without a webhook URL the alerts are still recorded", func(t *testing.T) {
		store := &fakeAlertHistory{}
		stop := alerting.StartAlertJobs(store, alertingtest.QuietWatcher(), ix, nil, alertingtest.WebhookTiming())
		t.Cleanup(stop)

		require.Eventually(t, func() bool { return store.raisedCount() > 0 }, 5*time.Second, time.Millisecond)
	})

	t.Run("with one the webhook posts as well", func(t *testing.T) {
		receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
		store := &fakeAlertHistory{}
		cfg := alertingtest.ConfigFor(t, receiver)
		stop := alerting.StartAlertJobs(store, alertingtest.QuietWatcher(), ix, &cfg, alertingtest.WebhookTiming())
		t.Cleanup(stop)

		receiver.WaitFor(t, 1)
		require.Eventually(t, func() bool { return store.raisedCount() > 0 }, 5*time.Second, time.Millisecond)
		post := receiver.Payloads(t)[0]
		assert.Equal(t, "raised", post["event"])
		assert.Equal(t, "quiet", post["kind"])
		assert.Equal(t, "bus-7", post["vehicle_id"])
	})
}
