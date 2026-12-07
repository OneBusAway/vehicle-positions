package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/notices"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// fakeNoticeStore is a notice store in memory. err, when set, is what every
// call answers.
type fakeNoticeStore struct {
	notices map[int64]notices.Notice
	err     error
	// listed is the limit and offset ListEndedNotices was last asked for.
	listed [2]int
}

func (f *fakeNoticeStore) GetNotice(_ context.Context, id int64) (*notices.Notice, error) {
	if f.err != nil {
		return nil, f.err
	}
	n, ok := f.notices[id]
	if !ok {
		return nil, store.ErrNoticeNotFound
	}
	return &n, nil
}

func (f *fakeNoticeStore) ListEndedNotices(_ context.Context, now time.Time, limit, offset int) ([]notices.Notice, error) {
	f.listed = [2]int{limit, offset}
	if f.err != nil {
		return nil, f.err
	}
	out := make([]notices.Notice, 0)
	for id := int64(len(f.notices)); id >= 1 && len(out) < limit; id-- {
		if n := f.notices[id]; n.Over(now) {
			if offset > 0 {
				offset--
				continue
			}
			out = append(out, n)
		}
	}
	return out, nil
}

// noticeFixture is a store and a board over the fixture schedule (route R1
// calls at ST1, ST2 and ST3) holding four notices: 1 live on a route and a
// stop, 2 coming on the whole network, 3 ended by hand, and 4 open with a
// target the schedule does not have.
func noticeFixture(t *testing.T) (*fakeNoticeStore, *notices.Board, time.Time) {
	t.Helper()
	now := time.Now().Truncate(time.Second).UTC()
	hours := func(n int) *time.Time {
		at := now.Add(time.Duration(n) * time.Hour)
		return &at
	}
	notice := func(id int64, starts time.Time, ends *time.Time, targets ...notices.Target) notices.Notice {
		return notices.Notice{ID: id, CreatedAt: now.Add(-48 * time.Hour), UpdatedAt: now.Add(-47 * time.Hour), Draft: notices.Draft{
			Effect: "DETOUR", Cause: "CONSTRUCTION", Header: "Notice", Description: "Line one.\nLine two.",
			StartsAt: starts, EndsAt: ends, Targets: targets,
		}}
	}
	live := notice(1, *hours(-2), hours(24), notices.Target{RouteID: "R1"}, notices.Target{RouteID: "R1", StopID: "ST2"}, notices.Target{StopID: "ST3"})
	live.URL = "https://example.org/detour"
	coming := notice(2, *hours(5), nil, notices.Target{})
	ended := notice(3, *hours(-30), hours(24), notices.Target{RouteID: "R1"})
	ended.EndedAt = hours(-1)
	partly := notice(4, *hours(-1), nil, notices.Target{RouteID: "R9"})

	st := &fakeNoticeStore{notices: map[int64]notices.Notice{1: live, 2: coming, 3: ended, 4: partly}}
	ix := ridertest.PlainFixtureIndex(t)
	board := notices.NewBoard([]notices.Notice{live, coming, partly}, func() *rider.Index { return ix })
	return st, board, now
}

func getJSON(t *testing.T, h http.HandlerFunc, target, id string, into any) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.SetPathValue("id", id)
	w := httptest.NewRecorder()
	h(w, req)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), into), w.Body.String())
	return w.Code
}

func TestHandleListNotices_Open(t *testing.T) {
	st, board, now := noticeFixture(t)
	var got noticeListResponse
	require.Equal(t, http.StatusOK, getJSON(t, HandleListNotices(st, board), "/api/v1/admin/notices", "", &got))

	require.Equal(t, 3, got.Count)
	assert.False(t, got.HasMore)
	require.Len(t, got.Notices, 3, "the ended one is not among them")
	live, partly, coming := got.Notices[0], got.Notices[1], got.Notices[2]
	assert.Equal(t, []int64{1, 4, 2}, []int64{live.ID, partly.ID, coming.ID}, "by start")

	assert.Equal(t, noticeResponse{
		ID: 1, State: "live", InFeed: true, Effect: "DETOUR", Cause: "CONSTRUCTION",
		Header: "Notice", Description: "Line one.\nLine two.", URL: "https://example.org/detour",
		StartsAt: now.Add(-2 * time.Hour), EndsAt: live.EndsAt,
		Targets:       []NoticeTarget{{RouteID: "R1"}, {RouteID: "R1", StopID: "ST2"}, {StopID: "ST3"}},
		NotInSchedule: []NoticeTarget{},
		CreatedAt:     now.Add(-48 * time.Hour), UpdatedAt: now.Add(-47 * time.Hour),
	}, live)
	require.NotNil(t, live.EndsAt)
	assert.Equal(t, now.Add(24*time.Hour), *live.EndsAt)

	assert.Equal(t, "coming", coming.State)
	assert.True(t, coming.InFeed, "told before it starts")
	assert.True(t, coming.WholeNetwork)
	assert.Empty(t, coming.Targets, "the whole network is not a target")
	assert.Nil(t, coming.EndsAt)

	assert.Equal(t, "live", partly.State)
	assert.False(t, partly.InFeed, "the schedule has none of its targets")
	assert.Equal(t, []NoticeTarget{{RouteID: "R9"}}, partly.NotInSchedule)
}

func TestHandleListNotices_JSONShape(t *testing.T) {
	st, board, _ := noticeFixture(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/notices?limit=1&offset=2", nil)
	w := httptest.NewRecorder()
	HandleListNotices(st, board)(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var raw struct {
		Notices []map[string]json.RawMessage `json:"notices"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &raw))
	require.Len(t, raw.Notices, 1)
	n := raw.Notices[0]
	assert.JSONEq(t, `[]`, string(n["targets"]), "an empty list, never null")
	assert.JSONEq(t, `[]`, string(n["not_in_schedule"]))
	assert.JSONEq(t, `null`, string(n["ends_at"]), "no end is null, not left out")
	assert.JSONEq(t, `null`, string(n["ended_at"]))
	assert.JSONEq(t, `true`, string(n["whole_network"]))
	assert.JSONEq(t, `""`, string(n["url"]))
}

func TestHandleListNotices_Paging(t *testing.T) {
	st, board, _ := noticeFixture(t)
	ids := func(target string) ([]int64, bool) {
		var got noticeListResponse
		require.Equal(t, http.StatusOK, getJSON(t, HandleListNotices(st, board), target, "", &got))
		out := make([]int64, 0, len(got.Notices))
		for _, n := range got.Notices {
			out = append(out, n.ID)
		}
		assert.Equal(t, len(out), got.Count)
		return out, got.HasMore
	}

	page, more := ids("/api/v1/admin/notices?state=open&limit=2")
	assert.Equal(t, []int64{1, 4}, page)
	assert.True(t, more)
	page, more = ids("/api/v1/admin/notices?limit=2&offset=2")
	assert.Equal(t, []int64{2}, page)
	assert.False(t, more)
	page, more = ids("/api/v1/admin/notices?limit=3")
	assert.Len(t, page, 3)
	assert.False(t, more, "an exact fit is not a cut page")
	page, _ = ids("/api/v1/admin/notices?offset=9")
	assert.Empty(t, page)
}

func TestHandleListNotices_Ended(t *testing.T) {
	st, board, now := noticeFixture(t)
	var got noticeListResponse
	require.Equal(t, http.StatusOK, getJSON(t, HandleListNotices(st, board), "/api/v1/admin/notices?state=ended&limit=5&offset=0", "", &got))
	assert.Equal(t, [2]int{6, 0}, st.listed, "one row past the limit, to know if there are more")
	require.Len(t, got.Notices, 1)
	ended := got.Notices[0]
	assert.Equal(t, int64(3), ended.ID)
	assert.Equal(t, "ended", ended.State)
	assert.False(t, ended.InFeed)
	require.NotNil(t, ended.EndedAt)
	assert.Equal(t, now.Add(-time.Hour), *ended.EndedAt)
	require.NotNil(t, ended.EndsAt, "the planned end is kept")
	assert.Empty(t, ended.NotInSchedule)
	assert.False(t, got.HasMore)

	// Two ended, a page of one.
	second := st.notices[3]
	second.ID = 5
	st.notices[5] = second
	require.Equal(t, http.StatusOK, getJSON(t, HandleListNotices(st, board), "/api/v1/admin/notices?state=ended&limit=1", "", &got))
	assert.Equal(t, 1, got.Count)
	assert.True(t, got.HasMore)
}

func TestHandleListNotices_Refusals(t *testing.T) {
	st, board, _ := noticeFixture(t)
	for target, want := range map[string]string{
		"/api/v1/admin/notices?state=live":  "state must be open or ended",
		"/api/v1/admin/notices?state=Ended": "state must be open or ended",
		"/api/v1/admin/notices?limit=0":     "limit must be between 1 and 200",
		"/api/v1/admin/notices?offset=-1":   "offset must be between 0 and 2147483647",
	} {
		var got map[string]string
		assert.Equal(t, http.StatusBadRequest, getJSON(t, HandleListNotices(st, board), target, "", &got), target)
		assert.Equal(t, want, got["error"], target)
	}

	st.err = errors.New("the database is away")
	var got map[string]string
	assert.Equal(t, http.StatusInternalServerError, getJSON(t, HandleListNotices(st, board), "/api/v1/admin/notices?state=ended", "", &got))
	assert.Equal(t, "internal server error", got["error"])
	var open noticeListResponse
	assert.Equal(t, http.StatusOK, getJSON(t, HandleListNotices(st, board), "/api/v1/admin/notices", "", &open),
		"the open list is the board's, so it is answered with the database away, as the feed is")
	assert.Len(t, open.Notices, 3)
}

func TestHandleGetNotice(t *testing.T) {
	st, board, _ := noticeFixture(t)
	h := HandleGetNotice(st, board)

	var live noticeResponse
	require.Equal(t, http.StatusOK, getJSON(t, h, "/api/v1/admin/notices/1", "1", &live))
	assert.Equal(t, "live", live.State)
	assert.True(t, live.InFeed)
	assert.Len(t, live.Targets, 3)

	var ended noticeResponse
	require.Equal(t, http.StatusOK, getJSON(t, h, "/api/v1/admin/notices/3", "3", &ended))
	assert.Equal(t, "ended", ended.State)
	assert.False(t, ended.InFeed)

	var partly noticeResponse
	require.Equal(t, http.StatusOK, getJSON(t, h, "/api/v1/admin/notices/4", "4", &partly))
	assert.False(t, partly.InFeed)
	assert.Equal(t, []NoticeTarget{{RouteID: "R9"}}, partly.NotInSchedule)

	var body map[string]string
	assert.Equal(t, http.StatusNotFound, getJSON(t, h, "/api/v1/admin/notices/99", "99", &body))
	assert.Equal(t, "notice not found", body["error"])
	for _, id := range []string{"0", "-1", "abc", "1.5", ""} {
		assert.Equal(t, http.StatusBadRequest, getJSON(t, h, "/api/v1/admin/notices/x", id, &body), id)
		assert.Equal(t, "invalid notice id", body["error"])
	}
	st.err = errors.New("the database is away")
	assert.Equal(t, http.StatusInternalServerError, getJSON(t, h, "/api/v1/admin/notices/1", "1", &body))
	assert.Equal(t, "internal server error", body["error"], "a database error is not a missing notice")
}
