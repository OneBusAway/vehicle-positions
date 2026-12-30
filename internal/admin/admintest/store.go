package admintest

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/notices"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// NoopStore satisfies internal/app's appStore with no-op method bodies.
// For driver-token tests, auth.RequireAdmin short-circuits before any store
// method is called. For admin-token tests, handlers do reach the store; stubs
// return zero values, which is safe for wiring-only assertions.
type NoopStore struct {
	outboxMu     sync.Mutex
	outbox       []alerting.WebhookOutboxEntry
	outboxID     int64
	attempts     []alerting.WebhookAttempt
	attemptID    int64
	outboxPruned map[int64]time.Time
}

func (n *NoopStore) GetUserByEmail(_ context.Context, _ string) (*model.User, error) {
	return nil, store.ErrUserNotFound
}

func (n *NoopStore) UpdateUserLastSeen(_ context.Context, _ int64) error { return nil }

func (n *NoopStore) RaiseAlert(_ context.Context, _ alerting.AlertEntry) (int64, error) {
	return 0, nil
}

func (n *NoopStore) ClearAlert(_ context.Context, _ int64, _ time.Time) error { return nil }

func (n *NoopStore) ClearAlertsLeftOpen(_ context.Context, _ []int64, _ time.Time) (int64, error) {
	return 0, nil
}

func (n *NoopStore) ListClearedAlerts(_ context.Context, _, _, _ string, _, _ int) ([]alerting.ClearedAlert, error) {
	return make([]alerting.ClearedAlert, 0), nil
}

func (n *NoopStore) ListAlertsRaisedBetween(_ context.Context, _, _ time.Time, _ string) ([]store.RaisedAlert, error) {
	return make([]store.RaisedAlert, 0), nil
}

func (n *NoopStore) ListUsers(_ context.Context) ([]store.UserResponse, error) {
	return make([]store.UserResponse, 0), nil
}

func (n *NoopStore) ListUsersPage(_ context.Context, _ store.UserFilter) ([]store.UserResponse, error) {
	return make([]store.UserResponse, 0), nil
}

func (n *NoopStore) GetUser(_ context.Context, _ int64) (*store.UserResponse, error) {
	return &store.UserResponse{}, nil
}

func (n *NoopStore) CreateUser(_ context.Context, _, _, _, _ string) (*store.UserResponse, error) {
	return nil, nil
}

func (n *NoopStore) UpdateUser(_ context.Context, _ int64, _, _, _ string) (*store.UserResponse, error) {
	return nil, nil
}

func (n *NoopStore) DeleteUser(_ context.Context, _ int64) error {
	return nil
}

func (n *NoopStore) ListVehicles(_ context.Context) ([]store.VehicleResponse, error) {
	return make([]store.VehicleResponse, 0), nil
}

func (n *NoopStore) ListVehicleIdentities(_ context.Context, _ []string) (map[string]store.VehicleIdentity, error) {
	return nil, nil
}

func (n *NoopStore) ListVehiclesPage(_ context.Context, _ store.VehicleFilter) ([]store.VehicleResponse, error) {
	return make([]store.VehicleResponse, 0), nil
}

func (n *NoopStore) GetVehicle(_ context.Context, _ string) (*store.VehicleResponse, error) {
	return nil, nil
}

func (n *NoopStore) UpsertVehicle(_ context.Context, _, _, _ string) (*store.VehicleResponse, error) {
	return nil, nil
}

func (n *NoopStore) DeactivateVehicle(_ context.Context, _ string) error {
	return nil
}

func (n *NoopStore) AuthorizeLocation(_ context.Context, _ *model.LocationReport) error {
	return nil
}

func (n *NoopStore) SaveLocation(_ context.Context, _ *model.LocationReport) error {
	return nil
}

func (n *NoopStore) SaveLocationHistory(_ context.Context, _ int64, _ string, _ []*model.LocationReport) (int, error) {
	return 0, nil
}

func (n *NoopStore) CreateAssignment(_ context.Context, _ int64, _ string) (*store.AssignmentResponse, error) {
	return nil, nil
}

func (n *NoopStore) DeleteAssignment(_ context.Context, _ int64, _ string) error {
	return nil
}

func (n *NoopStore) ListAssignmentsByUser(_ context.Context, _ int64) ([]store.AssignmentResponse, error) {
	return make([]store.AssignmentResponse, 0), nil
}

func (n *NoopStore) ListAssignmentRoster(_ context.Context) ([]store.AssignmentRosterRow, error) {
	return nil, nil
}

func (n *NoopStore) ListAssignmentsByVehicle(_ context.Context, _ string) ([]store.AssignmentResponse, error) {
	return make([]store.AssignmentResponse, 0), nil
}

func (n *NoopStore) StartTrip(_ context.Context, _ int64, _, _, _ string) (*store.TripResponse, error) {
	return nil, nil
}

func (n *NoopStore) EndTrip(_ context.Context, _, _ int64, _ *time.Time) (string, error) {
	return "", nil
}

// EndTripByID reports no such trip, so TestAdminEndTripRoute_Registered can
// assert a 404 body that only api.HandleAdminEndTrip writes.
func (n *NoopStore) EndTripByID(_ context.Context, _ int64) (*model.TripSummary, error) {
	return nil, store.ErrTripNotFound
}

func (n *NoopStore) Ping(_ context.Context) error {
	return nil
}

func (n *NoopStore) GetLocationHistory(_ context.Context, _ string, _, _, _ int64, _ int) ([]model.LocationPoint, error) {
	return make([]model.LocationPoint, 0), nil
}

func (n *NoopStore) VehicleExists(_ context.Context, _ string) (bool, error) {
	return false, nil
}

func (n *NoopStore) CreateVehicle(_ context.Context, _, _, _ string) (bool, error) {
	return true, nil
}

func (n *NoopStore) ListActiveVehiclesByUser(_ context.Context, _ int64) ([]store.VehicleResponse, error) {
	return make([]store.VehicleResponse, 0), nil
}

func (n *NoopStore) SetUserActiveAndRevokeSessions(_ context.Context, _ int64, _ bool) error {
	return nil
}

func (n *NoopStore) SetUserPasswordAndRevokeSessions(_ context.Context, _ int64, _ string) error {
	return nil
}

func (n *NoopStore) GetUserCredentials(_ context.Context, _ int64) (string, string, error) {
	return "", "", nil
}

func (n *NoopStore) ChangeOwnPassword(_ context.Context, _ store.PasswordChange) error { return nil }

func (n *NoopStore) CountUsersByRole(_ context.Context, _ string) (int, error) {
	return 0, nil
}

func (n *NoopStore) CountActiveUsersByRole(_ context.Context, _ string) (int, error) {
	return 0, nil
}

func (n *NoopStore) UpdateVehicleInfo(_ context.Context, _, _, _ string) error {
	return nil
}

func (n *NoopStore) SetVehicleActive(_ context.Context, _ string, _ bool) error {
	return nil
}

func (n *NoopStore) CountActiveVehicles(_ context.Context) (int, error) {
	return 0, nil
}

func (n *NoopStore) CountActiveTrips(_ context.Context) (int, error) {
	return 0, nil
}

func (n *NoopStore) ListTrips(_ context.Context, _ model.TripFilter) ([]model.TripSummary, error) {
	return nil, nil
}

func (n *NoopStore) GetTripSummary(_ context.Context, _ int64) (*model.TripSummary, error) {
	return nil, nil
}

func (n *NoopStore) ListTripLocations(_ context.Context, _ int64) ([]model.LocationPoint, error) {
	return nil, nil
}

func (n *NoopStore) ListActiveTripsByVehicle(_ context.Context) (map[string]store.ActiveTripInfo, error) {
	return nil, nil
}

func (n *NoopStore) GetAPIKeyByHash(_ context.Context, _ string) (*model.APIKey, error) {
	return nil, store.ErrAPIKeyNotFound
}

func (n *NoopStore) UpdateAPIKeyLastUsed(_ context.Context, _ int64) error {
	return nil
}

func (n *NoopStore) CreateAPIKey(_ context.Context, _, _ string) (*model.APIKey, error) {
	return &model.APIKey{}, nil
}

func (n *NoopStore) ListAPIKeysPage(_ context.Context, _, _ int) ([]model.APIKey, error) {
	return make([]model.APIKey, 0), nil
}

func (n *NoopStore) GetNotice(_ context.Context, _ int64) (*notices.Notice, error) {
	return nil, store.ErrNoticeNotFound
}

func (n *NoopStore) CreateNotice(_ context.Context, d notices.Draft) (*notices.Notice, error) {
	return &notices.Notice{Draft: d}, nil
}

func (n *NoopStore) UpdateNotice(_ context.Context, _ int64, _ notices.Draft, _ time.Time) (*notices.Notice, error) {
	return nil, store.ErrNoticeNotFound
}

func (n *NoopStore) EndNotice(_ context.Context, _ int64, _ time.Time) (*notices.Notice, error) {
	return nil, store.ErrNoticeNotFound
}

func (n *NoopStore) ListEndedNotices(_ context.Context, _ time.Time, _, _ int) ([]notices.Notice, error) {
	return make([]notices.Notice, 0), nil
}

func (n *NoopStore) SearchEndedNotices(_ context.Context, _ time.Time, _ string, _, _ int) ([]notices.Notice, error) {
	return nil, nil
}

func (n *NoopStore) CountActiveAPIKeys(_ context.Context) (int, error) {
	return 0, nil
}

func (n *NoopStore) ListAuditEntries(_ context.Context, _ audit.AuditFilter) ([]audit.AuditEntry, error) {
	return make([]audit.AuditEntry, 0), nil
}

func (n *NoopStore) RecordSignIn(_ context.Context, _ *model.User) (time.Time, error) {
	return time.Now(), nil
}

func (n *NoopStore) NoteFailedSignIn(_ *model.User, _, _ string) {}

func (n *NoopStore) DeactivateAPIKey(_ context.Context, _ int64) error {
	return nil
}

func (n *NoopStore) RevokeToken(_ context.Context, _ string, _ int64, _ time.Time) error {
	return nil
}

func (n *NoopStore) RevokeRiderToken(_ context.Context, _ string, _ time.Time) error {
	return nil
}

func (n *NoopStore) IsTokenRevoked(_ context.Context, _ string) (bool, error) {
	return false, nil
}

func (n *NoopStore) IsUserActiveInRole(_ context.Context, _ int64, _ string, _ time.Time) (bool, error) {
	return true, nil
}

func (n *NoopStore) CreateRefreshToken(_ context.Context, _ string, _ *model.User, _ time.Time) (time.Time, error) {
	return time.Now(), nil
}

// GetRefreshToken reports every token as unknown. That is the safe stub for
// wiring assertions: the refresh handler answers 401 instead of dereferencing
// a nil token.
func (n *NoopStore) GetRefreshToken(_ context.Context, _ string) (*store.RefreshToken, error) {
	return nil, store.ErrRefreshTokenNotFound
}

func (n *NoopStore) RotateRefreshToken(_ context.Context, _ int64, _ string, _ int64, _ time.Time) (time.Time, bool, error) {
	return time.Time{}, false, nil
}

func (n *NoopStore) DeleteRefreshTokensForUser(_ context.Context, _ int64) error {
	return nil
}

// Rider-mode store methods. Rider routes are not registered on a mux built
// with a nil rider service, so only the two admin rider endpoints reach these;
// the rest exist to satisfy appStore.
func (n *NoopStore) RegisterRider(_ context.Context, _, _, _, _ string) (*store.Rider, bool, error) {
	return nil, false, nil
}

func (n *NoopStore) GetRider(_ context.Context, _ string) (*store.Rider, error) {
	return nil, store.ErrRiderNotFound
}

func (n *NoopStore) StartRide(_ context.Context, _ *store.Ride) error {
	return nil
}

func (n *NoopStore) RecordRidePoints(_ context.Context, _, _ string, _ []store.RidePointRecord, _ store.RideProgress) error {
	return nil
}

func (n *NoopStore) FinishRide(_ context.Context, _ string, _ store.RideOutcome) (*store.Rider, error) {
	return nil, store.ErrRideNotFound
}

func (n *NoopStore) EndAllActiveRides(_ context.Context, _ string) (int64, error) {
	return 0, nil
}

func (n *NoopStore) ListRides(_ context.Context, _ string, _, _ int) ([]store.Ride, error) {
	return nil, nil
}

func (n *NoopStore) SearchRideHistory(_ context.Context, _ store.RideHistoryFilter) ([]store.Ride, error) {
	return nil, nil
}

func (n *NoopStore) CountRidesByDay(_ context.Context, _, _ string) ([]store.RideDay, error) {
	return nil, nil
}

func (n *NoopStore) CountRidersByTier(_ context.Context) (map[string]int, error) {
	return nil, nil
}

func (n *NoopStore) DeleteRidePointsBefore(_ context.Context, _ time.Time) (int64, error) {
	return 0, nil
}

func (n *NoopStore) ListTripLocationPage(
	_ context.Context,
	_ int64,
	_ *store.TripLocationCursor,
	_ int,
) (store.TripLocationPage, error) {
	return store.TripLocationPage{}, nil
}

func (n *NoopStore) ListTripLocationExport(_ context.Context, _, _, _ int64, _ int) ([]model.LocationPoint, error) {
	return nil, nil
}

func (n *NoopStore) ListTripLocationTimestampCounts(
	_ context.Context,
	_ int64,
) ([]store.TripTimestampCount, error) {
	return nil, nil
}

func (n *NoopStore) ListTripLocationUpdates(
	_ context.Context,
	_, _ int64,
	_ time.Time,
	_ int,
) (store.TripLocationPage, error) {
	return store.TripLocationPage{}, nil
}

func (n *NoopStore) ListTripAlerts(_ context.Context, _ int64, _, _ time.Time) ([]store.RaisedAlert, error) {
	return nil, nil
}

func (n *NoopStore) ListOpenAlertHistory(_ context.Context) ([]alerting.OpenAlertRecord, error) {
	return nil, nil
}

func (n *NoopStore) ListUnsentClearedAlertHistory(_ context.Context) ([]alerting.ClearedAlertRecord, error) {
	return nil, nil
}

func (n *NoopStore) EnqueueAlertWebhook(_ context.Context, e alerting.WebhookOutboxEntry) (int64, error) {
	n.outboxMu.Lock()
	defer n.outboxMu.Unlock()
	n.outboxID++
	e.ID = n.outboxID
	if e.Status == "" {
		e.Status = "pending"
	}
	n.outbox = append(n.outbox, e)
	return e.ID, nil
}

func (n *NoopStore) ListScheduledAlertWebhookRetries(
	_ context.Context,
	_ int,
) ([]alerting.WebhookRetrySchedule, error) {
	return nil, nil
}

func (n *NoopStore) HasPendingAlertWebhook(ctx context.Context, kind string, tripID int64, gtfsTripID string, createdBefore time.Time) (bool, error) {
	return false, nil
}

func (n *NoopStore) ClaimPendingAlertWebhooks(_ context.Context, _ time.Time, limit int) ([]alerting.WebhookOutboxEntry, error) {
	n.outboxMu.Lock()
	defer n.outboxMu.Unlock()
	var res []alerting.WebhookOutboxEntry
	var remaining []alerting.WebhookOutboxEntry
	for _, e := range n.outbox {
		if (e.Status == "" || e.Status == "pending") && len(res) < limit {
			res = append(res, e)
		} else {
			remaining = append(remaining, e)
		}
	}
	n.outbox = remaining
	return res, nil
}

func (n *NoopStore) ReleaseClaimedAlertWebhooks(_ context.Context, _ []int64, _ time.Time) error {
	return nil
}

func (n *NoopStore) CountPendingAlertWebhooks(_ context.Context) (int, error) {
	n.outboxMu.Lock()
	defer n.outboxMu.Unlock()
	count := 0
	for _, e := range n.outbox {
		if e.Status == "" || e.Status == "pending" {
			count++
		}
	}
	return count, nil
}

func (n *NoopStore) MarkAlertWebhookDelivered(_ context.Context, _ int64, _ time.Time, _ int) error {
	return nil
}

func (n *NoopStore) FailAlertWebhookAttempt(_ context.Context, _ int64, _ time.Time, _, _ int, _ string) error {
	return nil
}

func (n *NoopStore) PruneDeliveredAlertWebhooks(_ context.Context, _ time.Time) (int64, error) {
	return 0, nil
}

func (n *NoopStore) StartAlertWebhookAttempt(_ context.Context, attemptKey string, outboxID int64, startedAt time.Time) (alerting.WebhookAttempt, error) {
	return alerting.WebhookAttempt{
		AttemptKey: attemptKey,
		OutboxID:   outboxID,
		StartedAt:  startedAt,
		Outcome:    alerting.WebhookAttemptInProgress,
	}, nil
}

func (n *NoopStore) CompleteAlertWebhookAttempt(_ context.Context, c alerting.WebhookAttemptCompletion) (alerting.WebhookAttempt, error) {
	return alerting.WebhookAttempt{
		AttemptKey:        c.AttemptKey,
		CompletedAt:       &c.CompletedAt,
		DurationMs:        &c.DurationMs,
		HTTPStatus:        c.HTTPStatus,
		Outcome:           c.Outcome,
		FailureReason:     c.FailureReason,
		RetryAfterMs:      c.RetryAfterMs,
		RetryAfterClamped: c.RetryAfterClamped,
		RetryDecision:     c.RetryDecision,
		NextAttemptAt:     c.NextAttemptAt,
	}, nil
}

func (n *NoopStore) RecordAlertWebhookAttemptRetryDecision(_ context.Context, d alerting.WebhookAttemptRetryDecision) (alerting.WebhookAttempt, error) {
	return alerting.WebhookAttempt{
		AttemptKey:    d.AttemptKey,
		RetryDecision: d.RetryDecision,
		NextAttemptAt: d.NextAttemptAt,
	}, nil
}

func (n *NoopStore) CountFailedAlertWebhooks(_ context.Context) (int, error) {
	n.outboxMu.Lock()
	defer n.outboxMu.Unlock()
	count := 0
	for _, e := range n.outbox {
		if e.Status == "failed" {
			count++
		}
	}
	return count, nil
}

func (n *NoopStore) CountRetryableAlertWebhooks(_ context.Context) (int, error) {
	n.outboxMu.Lock()
	defer n.outboxMu.Unlock()
	count := 0
	for _, e := range n.outbox {
		if e.Status == "failed" && !e.AlertOver && !n.isWebhookSuperseded(e) {
			count++
		}
	}
	return count, nil
}

func (n *NoopStore) ListFailedAlertWebhooks(_ context.Context, limit, offset int) ([]alerting.WebhookOutboxEntry, error) {
	n.outboxMu.Lock()
	defer n.outboxMu.Unlock()
	var failed []alerting.WebhookOutboxEntry
	for i := len(n.outbox) - 1; i >= 0; i-- {
		if n.outbox[i].Status == "failed" {
			entry := n.outbox[i]
			entry.Superseded = entry.Superseded || n.isWebhookSuperseded(entry)
			failed = append(failed, entry)
		}
	}
	if offset >= len(failed) {
		return nil, nil
	}
	end := min(offset+limit, len(failed))
	return failed[offset:end], nil
}

func matchesWebhookDeliveryFilter(entry alerting.WebhookOutboxEntry, filter alerting.WebhookDeliveryFilter) bool {
	if filter.Status != "" {
		status := entry.Status
		if status == "" {
			status = "pending"
		}
		if status != filter.Status {
			return false
		}
	}
	var p struct {
		Kind       string `json:"kind"`
		TripID     int64  `json:"trip_id"`
		GtfsTripID string `json:"gtfs_trip_id"`
	}
	if len(entry.Payload) > 0 {
		_ = json.Unmarshal(entry.Payload, &p)
	}
	if filter.Kind != "" && p.Kind != filter.Kind {
		return false
	}
	if q := strings.TrimSpace(filter.TripQuery); q != "" {
		matched := p.GtfsTripID == q
		if !matched {
			if id, err := strconv.ParseInt(q, 10, 64); err == nil && p.TripID == id {
				matched = true
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func (n *NoopStore) CountRecentAlertWebhooks(_ context.Context, filter alerting.WebhookDeliveryFilter) (int, error) {
	n.outboxMu.Lock()
	defer n.outboxMu.Unlock()
	count := 0
	for _, e := range n.outbox {
		if matchesWebhookDeliveryFilter(e, filter) {
			count++
			if count >= alerting.WebhookDeliveryCountCap {
				break
			}
		}
	}
	return count, nil
}

func (n *NoopStore) ListRecentAlertWebhooks(_ context.Context, filter alerting.WebhookDeliveryFilter) ([]alerting.WebhookOutboxEntry, error) {
	limit := filter.Limit
	if limit < 1 {
		limit = 10
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	n.outboxMu.Lock()
	defer n.outboxMu.Unlock()
	var matched []alerting.WebhookOutboxEntry
	for _, e := range n.outbox {
		if matchesWebhookDeliveryFilter(e, filter) {
			entry := e
			if entry.Status == "" {
				entry.Status = "pending"
			}
			entry.Superseded = entry.Superseded || n.isWebhookSuperseded(entry)
			matched = append(matched, entry)
		}
	}
	slices.SortFunc(matched, func(a, b alerting.WebhookOutboxEntry) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return cmp.Compare(b.ID, a.ID)
	})
	if offset >= len(matched) {
		return nil, nil
	}
	end := min(offset+limit, len(matched))
	return matched[offset:end], nil
}

func (n *NoopStore) isWebhookSuperseded(entry alerting.WebhookOutboxEntry) bool {
	var p struct {
		Kind       string `json:"kind"`
		TripID     int64  `json:"trip_id"`
		GtfsTripID string `json:"gtfs_trip_id"`
	}
	if err := json.Unmarshal(entry.Payload, &p); err != nil || p.Kind == "" || p.TripID == 0 {
		return false
	}
	for _, other := range n.outbox {
		isLater := other.CreatedAt.After(entry.CreatedAt) ||
			(other.CreatedAt.Equal(entry.CreatedAt) && other.ID > entry.ID)
		if isLater {
			var op struct {
				Kind       string `json:"kind"`
				TripID     int64  `json:"trip_id"`
				GtfsTripID string `json:"gtfs_trip_id"`
			}
			if err := json.Unmarshal(other.Payload, &op); err == nil && op.Kind == p.Kind && op.TripID == p.TripID && op.GtfsTripID == p.GtfsTripID {
				return true
			}
		}
	}
	return false
}

func (n *NoopStore) RetryFailedAlertWebhook(_ context.Context, id int64) (int64, error) {
	n.outboxMu.Lock()
	defer n.outboxMu.Unlock()
	for i := range n.outbox {
		if n.outbox[i].ID == id && n.outbox[i].Status == "failed" {
			if n.outbox[i].AlertOver || n.isWebhookSuperseded(n.outbox[i]) {
				return 0, nil
			}
			n.outbox[i].Status = "pending"
			n.outbox[i].Attempts = 0
			n.outbox[i].LastError = ""
			return 1, nil
		}
	}
	return 0, nil
}

func (n *NoopStore) RetryAllFailedAlertWebhooks(_ context.Context) (int64, error) {
	n.outboxMu.Lock()
	defer n.outboxMu.Unlock()
	var retried int64
	for i := range n.outbox {
		if n.outbox[i].Status == "failed" {
			if n.outbox[i].AlertOver || n.isWebhookSuperseded(n.outbox[i]) {
				continue
			}
			n.outbox[i].Status = "pending"
			n.outbox[i].Attempts = 0
			n.outbox[i].LastError = ""
			retried++
		}
	}
	return retried, nil
}

func (n *NoopStore) RecordAlertWebhookTest(_ context.Context, _ int, _ string) error {
	return nil
}

func (n *NoopStore) GetAlertWebhookOutbox(_ context.Context, id int64) (alerting.WebhookOutboxEntry, error) {
	n.outboxMu.Lock()
	defer n.outboxMu.Unlock()
	for _, entry := range n.outbox {
		if entry.ID == id {
			entry.Superseded = entry.Superseded || n.isWebhookSuperseded(entry)
			entry.LastError = ""
			return entry, nil
		}
	}
	return alerting.WebhookOutboxEntry{}, store.ErrWebhookOutboxNotFound
}

func (n *NoopStore) ListAlertWebhookAttempts(_ context.Context, outboxID int64, limit, offset int) (alerting.WebhookAttemptPage, error) {
	if limit < 1 {
		limit = alerting.DefaultWebhookAttemptLimit
	} else if limit > alerting.MaxWebhookAttemptLimit {
		limit = alerting.MaxWebhookAttemptLimit
	}
	if offset < 0 {
		offset = 0
	}
	n.outboxMu.Lock()
	defer n.outboxMu.Unlock()
	found := false
	for _, entry := range n.outbox {
		if entry.ID == outboxID {
			found = true
			break
		}
	}
	if !found {
		return alerting.WebhookAttemptPage{}, store.ErrWebhookOutboxNotFound
	}
	page := alerting.WebhookAttemptPage{
		OutboxID: outboxID,
		Attempts: []alerting.WebhookAttempt{},
	}
	if prunedAt, ok := n.outboxPruned[outboxID]; ok {
		t := prunedAt
		page.AttemptsPrunedAt = &t
	}
	var matched []alerting.WebhookAttempt
	for _, a := range n.attempts {
		if a.OutboxID == outboxID {
			matched = append(matched, a)
		}
	}
	slices.SortFunc(matched, func(a, b alerting.WebhookAttempt) int {
		if c := b.StartedAt.Compare(a.StartedAt); c != 0 {
			return c
		}
		return cmp.Compare(b.ID, a.ID)
	})
	if offset >= len(matched) {
		return page, nil
	}
	end := min(offset+limit, len(matched))
	page.HasMore = len(matched) > offset+limit
	page.Attempts = append([]alerting.WebhookAttempt(nil), matched[offset:end]...)
	return page, nil
}

func (n *NoopStore) SeedAlertWebhookAttempt(a alerting.WebhookAttempt) alerting.WebhookAttempt {
	n.outboxMu.Lock()
	defer n.outboxMu.Unlock()
	n.attemptID++
	if a.ID == 0 {
		a.ID = n.attemptID
	}
	n.attempts = append(n.attempts, a)
	return a
}

func (n *NoopStore) SetAlertWebhookAttemptsPrunedAt(outboxID int64, at time.Time) {
	n.outboxMu.Lock()
	defer n.outboxMu.Unlock()
	if n.outboxPruned == nil {
		n.outboxPruned = make(map[int64]time.Time)
	}
	n.outboxPruned[outboxID] = at
}
