package api

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/notices"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// NoticeTarget is one route, stop, or route at a stop a notice covers. The
// whole network is not a target: it is the notice's whole_network.
type NoticeTarget struct {
	RouteID string `json:"route_id,omitempty"`
	StopID  string `json:"stop_id,omitempty"`
}

// noticeResponse is a rider notice as the admin API returns it.
type noticeResponse struct {
	ID int64 `json:"id"`
	// State is coming, live or ended. InFeed is whether the service alerts
	// feed is sending the notice now: a coming or live notice is left out
	// only while the loaded schedule has none of its targets.
	State        string         `json:"state"`
	InFeed       bool           `json:"in_feed"`
	Effect       string         `json:"effect"`
	Cause        string         `json:"cause"`
	Header       string         `json:"header"`
	Description  string         `json:"description"`
	URL          string         `json:"url"`
	StartsAt     time.Time      `json:"starts_at"`
	EndsAt       *time.Time     `json:"ends_at"`
	EndedAt      *time.Time     `json:"ended_at"`
	WholeNetwork bool           `json:"whole_network"`
	Targets      []NoticeTarget `json:"targets"`
	// NotInSchedule are the targets the loaded schedule does not have, which
	// the feed leaves out. Empty for an ended notice.
	NotInSchedule []NoticeTarget `json:"not_in_schedule"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
}

// newNoticeResponse is n at now, read against the board's snapshot: a notice
// that has not ended is in the feed, or not, as its posting there says.
func newNoticeResponse(n notices.Notice, snap *notices.Snapshot, now time.Time) noticeResponse {
	resp := noticeResponse{
		ID: n.ID, State: n.State(now),
		Effect: n.Effect, Cause: n.Cause, Header: n.Header, Description: n.Description, URL: n.URL,
		StartsAt: n.StartsAt, EndsAt: n.EndsAt, EndedAt: n.EndedAt,
		Targets:       make([]NoticeTarget, 0, len(n.Targets)),
		NotInSchedule: make([]NoticeTarget, 0),
		CreatedAt:     n.CreatedAt, UpdatedAt: n.UpdatedAt,
	}
	for _, t := range n.Targets {
		if t.Network() {
			resp.WholeNetwork = true
			continue
		}
		resp.Targets = append(resp.Targets, NoticeTarget(t))
	}
	if posting, ok := snap.Posting(n.ID); ok && resp.State != notices.StateEnded {
		resp.InFeed = posting.InFeed()
		for _, t := range posting.Gone {
			resp.NotInSchedule = append(resp.NotInSchedule, NoticeTarget(t))
		}
	}
	return resp
}

// noticeListResponse is one page of GET /api/v1/admin/notices.
type noticeListResponse struct {
	Count   int              `json:"count"`
	HasMore bool             `json:"has_more"`
	Notices []noticeResponse `json:"notices"`
}

// HandleListNotices serves GET /api/v1/admin/notices: one page of the notices
// that have not ended, by start, or with ?state=ended of the ones that have,
// the latest to end first. The first are read from the board the feed is
// served from, so what this says is in the feed is what the feed sends.
func HandleListNotices(st store.NoticeReader, board *notices.Board) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		limit, offset, ok := httpx.ParseListPageParams(w, r)
		if !ok {
			return
		}
		now := time.Now()
		snap := board.Snapshot(now)

		var page []notices.Notice
		switch r.URL.Query().Get("state") {
		case "", "open":
			for i := offset; i < len(snap.Postings) && len(page) <= limit; i++ {
				page = append(page, snap.Postings[i].Notice)
			}
		case notices.StateEnded:
			var err error
			page, err = st.ListEndedNotices(r.Context(), now, limit+1, offset)
			if err != nil {
				slog.Error("failed to list ended notices", "error", err)
				httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
				return
			}
		default:
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "state must be open or ended"})
			return
		}

		hasMore := len(page) > limit
		if hasMore {
			page = page[:limit]
		}
		resp := noticeListResponse{Count: len(page), HasMore: hasMore, Notices: make([]noticeResponse, 0, len(page))}
		for _, n := range page {
			resp.Notices = append(resp.Notices, newNoticeResponse(n, snap, now))
		}
		httpx.WriteJSON(w, http.StatusOK, resp)
	}
}

// HandleGetNotice serves GET /api/v1/admin/notices/{id}: one notice, ended or
// not.
func HandleGetNotice(st store.NoticeReader, board *notices.Board) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := noticeID(w, r)
		if !ok {
			return
		}
		n, err := st.GetNotice(r.Context(), id)
		if err != nil {
			writeNoticeError(w, "get", id, err)
			return
		}
		now := time.Now()
		httpx.WriteJSON(w, http.StatusOK, newNoticeResponse(*n, board.Snapshot(now), now))
	}
}

// noticeID reads the {id} of a notice route, answering 400 for one that is
// not a notice's number.
func noticeID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid notice id"})
		return 0, false
	}
	return id, true
}

// writeNoticeError answers a store error from reading or changing a notice:
// 404 for one that is not there, and 500, logged, for anything else.
func writeNoticeError(w http.ResponseWriter, action string, id int64, err error) {
	if errors.Is(err, store.ErrNoticeNotFound) {
		httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "notice not found"})
		return
	}
	slog.Error("failed to "+action+" notice", "notice_id", id, "error", err)
	httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
}
