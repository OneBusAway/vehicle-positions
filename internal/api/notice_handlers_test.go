package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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

func (f *fakeNoticeStore) CreateNotice(_ context.Context, d notices.Draft) (*notices.Notice, error) {
	if f.err != nil {
		return nil, f.err
	}
	n := notices.Notice{ID: int64(len(f.notices) + 1), Draft: d}
	f.notices[n.ID] = n
	return &n, nil
}

func (f *fakeNoticeStore) UpdateNotice(_ context.Context, id int64, d notices.Draft, now time.Time) (*notices.Notice, error) {
	n, err := f.open(id, now)
	if err != nil {
		return nil, err
	}
	n.Draft = d
	f.notices[id] = *n
	return n, nil
}

func (f *fakeNoticeStore) EndNotice(_ context.Context, id int64, now time.Time) (*notices.Notice, error) {
	n, err := f.open(id, now)
	if err != nil {
		return nil, err
	}
	n.EndedAt = &now
	f.notices[id] = *n
	return n, nil
}

// open is the notice with the id when it has not ended at now, as the store
// answers a change to one.
func (f *fakeNoticeStore) open(id int64, now time.Time) (*notices.Notice, error) {
	n, err := f.GetNotice(context.Background(), id)
	if err != nil {
		return nil, err
	}
	if n.Over(now) {
		return nil, store.ErrNoticeEnded
	}
	return n, nil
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

// sendNotice sends body to a notice write handler and decodes what it answers.
func sendNotice(t *testing.T, h http.HandlerFunc, method, id, contentType, body string, into any) int {
	t.Helper()
	req := httptest.NewRequest(method, "/api/v1/admin/notices", strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.SetPathValue("id", id)
	w := httptest.NewRecorder()
	h(w, req)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), into), w.Body.String())
	return w.Code
}

const goodNoticeBody = `{"effect":"STOP_MOVED","header":" Stop ST1 has moved ","description":"Across the road.",
	"targets":[{"stop_id":"ST1"},{"route_id":"R1","stop_id":"ST2"},{"route_id":"R1"}]}`

func TestHandleCreateNotice(t *testing.T) {
	st, board, _ := noticeFixture(t)
	before := time.Now().Truncate(time.Second)

	var got noticeResponse
	require.Equal(t, http.StatusCreated, sendNotice(t, HandleCreateNotice(st, board), http.MethodPost, "", "application/json; charset=utf-8", goodNoticeBody, &got))
	assert.Equal(t, int64(5), got.ID)
	assert.Equal(t, "live", got.State, "with no starts_at it starts now")
	assert.True(t, got.InFeed, "in the feed from the answer on")
	assert.Equal(t, "Stop ST1 has moved", got.Header, "trimmed")
	assert.Equal(t, notices.UnknownCause, got.Cause, "no cause is not given")
	assert.Empty(t, got.URL)
	assert.Nil(t, got.EndsAt)
	assert.False(t, got.WholeNetwork)
	assert.Equal(t, []NoticeTarget{{StopID: "ST1"}, {RouteID: "R1", StopID: "ST2"}, {RouteID: "R1"}}, got.Targets)
	assert.False(t, got.StartsAt.Before(before))
	assert.False(t, got.StartsAt.After(time.Now()))
	_, onBoard := board.Snapshot(time.Now()).Posting(5)
	assert.True(t, onBoard)

	// Every field, the whole network, and a start and end given.
	starts, ends := before.Add(24*time.Hour).UTC(), before.Add(48*time.Hour).UTC()
	body := fmt.Sprintf(`{"effect":"NO_SERVICE","cause":"STRIKE","header":"No service","description":"All day.",
		"url":"https://example.org/strike","starts_at":%q,"ends_at":%q,"whole_network":true,"targets":[]}`,
		starts.Format(time.RFC3339), ends.Format(time.RFC3339))
	require.Equal(t, http.StatusCreated, sendNotice(t, HandleCreateNotice(st, board), http.MethodPost, "", "application/json", body, &got))
	assert.Equal(t, "coming", got.State)
	assert.True(t, got.InFeed)
	assert.True(t, got.WholeNetwork)
	assert.Empty(t, got.Targets)
	assert.Equal(t, "STRIKE", got.Cause)
	assert.Equal(t, starts, got.StartsAt)
	require.NotNil(t, got.EndsAt)
	assert.Equal(t, ends, *got.EndsAt)
	assert.Equal(t, []notices.Target{{}}, st.notices[got.ID].Targets, "stored as one target with no ids")
}

func TestHandleCreateNotice_Refusals(t *testing.T) {
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	edit := func(field, value string) string {
		var body map[string]json.RawMessage
		require.NoError(t, json.Unmarshal([]byte(goodNoticeBody), &body))
		body[field] = json.RawMessage(value)
		out, err := json.Marshal(body)
		require.NoError(t, err)
		return string(out)
	}
	cases := []struct {
		name, contentType, body string
		status                  int
		message                 string
	}{
		{"not JSON", "text/plain", goodNoticeBody, http.StatusUnsupportedMediaType, "Content-Type must be application/json"},
		{"no content type", "", goodNoticeBody, http.StatusUnsupportedMediaType, "Content-Type must be application/json"},
		{"a field the API does not have", "application/json", edit("severity", `"SEVERE"`), http.StatusBadRequest, `invalid JSON: json: unknown field "severity"`},
		{"two objects", "application/json", goodNoticeBody + goodNoticeBody, http.StatusBadRequest, "invalid JSON: request body must contain a single JSON object and no trailing data"},
		{"a body past the cap", "application/json", edit("description", `"`+strings.Repeat("x", maxNoticeBody)+`"`), http.StatusRequestEntityTooLarge, "request body too large"},
		{"no effect", "application/json", edit("effect", `""`), http.StatusBadRequest, "effect must be one of the effects a notice can have"},
		{"no targets", "application/json", edit("targets", `[]`), http.StatusBadRequest, "a notice covers the whole network, or at least one route or stop"},
		{"a target with no ids", "application/json", edit("targets", `[{"stop_id":"ST1"},{}]`), http.StatusBadRequest, "each target names a route, a stop or both"},
		{"the network and a target", "application/json", edit("whole_network", `true`), http.StatusBadRequest, "targets must be empty when whole_network is true"},
		{"a route not in the schedule", "application/json", edit("targets", `[{"route_id":"R9"}]`), http.StatusBadRequest, "route R9 is not in the schedule"},
		{"an end already past", "application/json", edit("ends_at", `"`+past+`"`), http.StatusBadRequest, "ends_at must be after starts_at"},
		{"a header with markup", "application/json", edit("header", `"<b>Stop</b> moved"`), http.StatusBadRequest, "header must be plain text: apps show a tag as it is written"},
		{"a link that is not one", "application/json", edit("url", `"example.org"`), http.StatusBadRequest, "url must be an http or https link"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, board, _ := noticeFixture(t)
			var got map[string]string
			assert.Equal(t, tc.status, sendNotice(t, HandleCreateNotice(st, board), http.MethodPost, "", tc.contentType, tc.body, &got))
			assert.Equal(t, tc.message, got["error"])
			assert.Len(t, st.notices, 4, "nothing stored")
			assert.Len(t, board.Snapshot(time.Now()).Postings, 3, "nothing put on the board")
		})
	}

	t.Run("a start that is not a time", func(t *testing.T) {
		st, board, _ := noticeFixture(t)
		var got map[string]string
		assert.Equal(t, http.StatusBadRequest, sendNotice(t, HandleCreateNotice(st, board), http.MethodPost, "", "application/json", edit("starts_at", `"tomorrow"`), &got))
		assert.Contains(t, got["error"], "invalid JSON")
	})
	t.Run("the database is away", func(t *testing.T) {
		st, board, _ := noticeFixture(t)
		st.err = errors.New("the database is away")
		var got map[string]string
		assert.Equal(t, http.StatusInternalServerError, sendNotice(t, HandleCreateNotice(st, board), http.MethodPost, "", "application/json", goodNoticeBody, &got))
		assert.Equal(t, "internal server error", got["error"])
		assert.Len(t, board.Snapshot(time.Now()).Postings, 3, "not on the board when it is not stored")
	})
}

// TestHandleWriteNotice_WithNoScheduleLoaded: a write with no schedule loaded
// is a 503, as the schedule's own routes answer then, and not the 400 of a
// notice at fault: a request the rules accept is taken once a schedule is
// loaded.
func TestHandleWriteNotice_WithNoScheduleLoaded(t *testing.T) {
	st, _, _ := noticeFixture(t)
	var loaded *rider.Index
	board := notices.NewBoard([]notices.Notice{st.notices[1]}, func() *rider.Index { return loaded })
	const message = "no schedule is loaded, so there is nothing for a notice to cover"

	var refused map[string]string
	assert.Equal(t, http.StatusServiceUnavailable, sendNotice(t, HandleCreateNotice(st, board), http.MethodPost, "", "application/json", goodNoticeBody, &refused))
	assert.Equal(t, message, refused["error"])
	assert.Len(t, st.notices, 4, "nothing stored")
	assert.Equal(t, http.StatusServiceUnavailable, sendNotice(t, HandleUpdateNotice(st, board), http.MethodPut, "1", "application/json", goodNoticeBody, &refused))
	assert.Equal(t, message, refused["error"])
	assert.Equal(t, "Notice", st.notices[1].Header, "nothing changed")

	// A notice with no effect is at fault whatever is loaded.
	assert.Equal(t, http.StatusBadRequest, sendNotice(t, HandleCreateNotice(st, board), http.MethodPost, "", "application/json", `{"effect":""}`, &refused))

	loaded = ridertest.PlainFixtureIndex(t)
	var got noticeResponse
	assert.Equal(t, http.StatusCreated, sendNotice(t, HandleCreateNotice(st, board), http.MethodPost, "", "application/json", goodNoticeBody, &got), "the same request, once a schedule is loaded")
}

// TestHandleCreateNotice_AnEmptyCauseIsNotGiven: the spec lets a client send
// "" for no cause, as leaving the field out.
func TestHandleCreateNotice_AnEmptyCauseIsNotGiven(t *testing.T) {
	st, board, _ := noticeFixture(t)
	var body map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(goodNoticeBody), &body))
	body["cause"] = json.RawMessage(`""`)
	sent, err := json.Marshal(body)
	require.NoError(t, err)

	var got noticeResponse
	require.Equal(t, http.StatusCreated, sendNotice(t, HandleCreateNotice(st, board), http.MethodPost, "", "application/json", string(sent), &got))
	assert.Equal(t, notices.UnknownCause, got.Cause)
}

func TestHandleUpdateNotice(t *testing.T) {
	st, board, _ := noticeFixture(t)
	h := HandleUpdateNotice(st, board)

	var got noticeResponse
	require.Equal(t, http.StatusOK, sendNotice(t, h, http.MethodPut, "2", "application/json", goodNoticeBody, &got))
	assert.Equal(t, int64(2), got.ID)
	assert.Equal(t, "STOP_MOVED", got.Effect)
	assert.False(t, got.WholeNetwork, "every field is replaced")
	assert.Len(t, got.Targets, 3)
	assert.Equal(t, "live", got.State, "with no starts_at it starts now")
	posting, ok := board.Snapshot(time.Now()).Posting(2)
	require.True(t, ok)
	assert.Equal(t, "Stop ST1 has moved", posting.Notice.Header, "the board has the change")

	var body map[string]string
	assert.Equal(t, http.StatusConflict, sendNotice(t, h, http.MethodPut, "3", "application/json", goodNoticeBody, &body))
	assert.Equal(t, "notice has ended", body["error"])
	assert.Equal(t, "Notice", st.notices[3].Header, "an ended notice is kept as it was")
	assert.Equal(t, http.StatusNotFound, sendNotice(t, h, http.MethodPut, "99", "application/json", goodNoticeBody, &body))
	assert.Equal(t, "notice not found", body["error"])
	assert.Equal(t, http.StatusBadRequest, sendNotice(t, h, http.MethodPut, "abc", "application/json", goodNoticeBody, &body))
	assert.Equal(t, "invalid notice id", body["error"])
	assert.Equal(t, http.StatusBadRequest, sendNotice(t, h, http.MethodPut, "1", "application/json", `{"effect":"DETOUR"}`, &body))
	assert.Equal(t, "a notice covers the whole network, or at least one route or stop", body["error"])
	assert.Equal(t, "CONSTRUCTION", st.notices[1].Cause, "a refused change changes nothing")
	assert.Equal(t, http.StatusUnsupportedMediaType, sendNotice(t, h, http.MethodPut, "1", "", goodNoticeBody, &body))
}

func TestHandleEndNotice(t *testing.T) {
	st, board, _ := noticeFixture(t)
	h := HandleEndNotice(st, board)
	before := time.Now()

	var got noticeResponse
	require.Equal(t, http.StatusOK, sendNotice(t, h, http.MethodPost, "1", "", "", &got), "no body, so no content type is asked for")
	assert.Equal(t, "ended", got.State)
	assert.False(t, got.InFeed)
	require.NotNil(t, got.EndedAt)
	assert.False(t, got.EndedAt.Before(before))
	require.NotNil(t, got.EndsAt, "the planned end is kept")
	assert.Len(t, got.Targets, 3)
	_, onBoard := board.Snapshot(time.Now()).Posting(1)
	assert.False(t, onBoard, "out of the feed from the answer on")

	var body map[string]string
	assert.Equal(t, http.StatusConflict, sendNotice(t, h, http.MethodPost, "1", "", "", &body), "ended once")
	assert.Equal(t, "notice has ended", body["error"])
	assert.Equal(t, http.StatusConflict, sendNotice(t, h, http.MethodPost, "3", "", "", &body))
	assert.Equal(t, http.StatusNotFound, sendNotice(t, h, http.MethodPost, "99", "", "", &body))
	assert.Equal(t, http.StatusBadRequest, sendNotice(t, h, http.MethodPost, "0", "", "", &body))
	st.err = errors.New("the database is away")
	assert.Equal(t, http.StatusInternalServerError, sendNotice(t, h, http.MethodPost, "2", "", "", &body))
	_, onBoard = board.Snapshot(time.Now()).Posting(2)
	assert.True(t, onBoard, "still on the board when the end was not stored")
}

func TestHandleCreateNotice_LocalizedCopyRoundTrips(t *testing.T) {
	st, board, _ := noticeFixture(t)
	const body = `{
		"effect":"DETOUR",
		"header":"Main Street closed",
		"description":"Board at Third Street.",
		"language":"en",
		"translations":[{"language":"es-mx","header":"Calle Principal cerrada","description":"Suba en la Calle Tercera."}],
		"targets":[{"route_id":"R1"}]
	}`
	var saved map[string]json.RawMessage
	require.Equal(t, http.StatusCreated, sendNotice(t, HandleCreateNotice(st, board), http.MethodPost, "", "application/json", body, &saved), saved)
	assert.JSONEq(t, `"en"`, string(saved["language"]))
	assert.JSONEq(t, `[{"language":"es-MX","header":"Calle Principal cerrada","description":"Suba en la Calle Tercera."}]`, string(saved["translations"]))
}
