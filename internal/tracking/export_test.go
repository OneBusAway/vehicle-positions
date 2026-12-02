package tracking

// Cleanup is cleanup, for the tests that drive the tracker through its
// exported API from package tracking_test.
func (t *Tracker) Cleanup() { t.cleanup() }

// ScheduleDeviation is scheduleDeviation, for the same tests.
var ScheduleDeviation = scheduleDeviation
