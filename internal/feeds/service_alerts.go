package feeds

import (
	"cmp"
	"net/http"
	"strconv"
	"time"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
	"github.com/OneBusAway/vehicle-positions/internal/notices"
	"google.golang.org/protobuf/proto"
)

// HandleGetServiceAlerts serves the GTFS-RT Service Alerts feed: the rider
// notices in force, one alert each. It reads the board, not the database, and
// is mounted behind the same feed auth as the other two feeds.
func HandleGetServiceAlerts(board *notices.Board) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		now := time.Now()
		writeFeed(w, r, buildServiceAlerts(board.Snapshot(now), now))
	}
}

// buildServiceAlerts is one Alert per notice the snapshot sends, stamped with
// the time of the fetch, as the other feeds are. A notice is in the feed from
// the moment it is published until it ends, so an app can tell riders ahead:
// its active_period says when service is affected, not when to show it.
//
// A notice whose targets the loaded schedule no longer has is left out
// (notices.Posting): the validator refuses an id the schedule does not have,
// and no app could place it.
func buildServiceAlerts(snap *notices.Snapshot, now time.Time) *gtfsrt.FeedMessage {
	entities := make([]*gtfsrt.FeedEntity, 0, len(snap.Postings))
	for i := range snap.Postings {
		p := &snap.Postings[i]
		if p.InFeed() {
			entities = append(entities, noticeEntity(p, snap.Language))
		}
	}
	return newFeedClock(now).message(entities)
}

// NoticeEntityID is the feed id of a notice's alert. It is the same for the
// notice's whole life, so a consumer follows an edit as a change to the alert
// it already has.
func NoticeEntityID(id int64) string { return "notice-" + strconv.FormatInt(id, 10) }

// noticeEntity renders one notice as an Alert.
//
// The period is published as active_period. GTFS Realtime deprecated that
// field in June 2026 for communication_period and impact_period, which the
// generated code in go-gtfs does not have yet; consumers read a lone
// active_period as the time service is affected, which is what a notice's
// start and end are. severity_level, the tts_ texts, cause_detail and
// effect_detail are left out: they are experimental, and the apps that show
// alerts work the severity out from the effect.
func noticeEntity(p *notices.Posting, language string) *gtfsrt.FeedEntity {
	n := &p.Notice
	language = cmp.Or(n.Language, language)
	period := &gtfsrt.TimeRange{Start: proto.Uint64(unixTimestamp(n.StartsAt))}
	if n.EndsAt != nil {
		period.End = proto.Uint64(unixTimestamp(*n.EndsAt))
	}
	alert := &gtfsrt.Alert{
		ActivePeriod:    []*gtfsrt.TimeRange{period},
		InformedEntity:  make([]*gtfsrt.EntitySelector, len(p.Selectors)),
		Cause:           gtfsrt.Alert_Cause(gtfsrt.Alert_Cause_value[n.Cause]).Enum(),
		Effect:          gtfsrt.Alert_Effect(gtfsrt.Alert_Effect_value[n.Effect]).Enum(),
		HeaderText:      translated(n.Header, language),
		DescriptionText: translated(n.Description, language),
	}
	for _, translation := range n.Translations {
		alert.HeaderText.Translation = append(alert.HeaderText.Translation, newTranslation(translation.Header, translation.Language))
		alert.DescriptionText.Translation = append(alert.DescriptionText.Translation, newTranslation(translation.Description, translation.Language))
	}
	if n.URL != "" {
		alert.Url = translated(n.URL, language)
	}
	for i, s := range p.Selectors {
		selector := &gtfsrt.EntitySelector{}
		if s.AgencyID != "" {
			selector.AgencyId = proto.String(s.AgencyID)
		}
		if s.RouteID != "" {
			selector.RouteId = proto.String(s.RouteID)
		}
		if s.StopID != "" {
			selector.StopId = proto.String(s.StopID)
		}
		alert.InformedEntity[i] = selector
	}
	return &gtfsrt.FeedEntity{Id: proto.String(NoticeEntityID(n.ID)), Alert: alert}
}

// translated is text as the one translation of a TranslatedString, tagged
// with the schedule's language when it gives one. The spec lets a lone
// translation go untagged.
func translated(text, language string) *gtfsrt.TranslatedString {
	return &gtfsrt.TranslatedString{Translation: []*gtfsrt.TranslatedString_Translation{newTranslation(text, language)}}
}

func newTranslation(text, language string) *gtfsrt.TranslatedString_Translation {
	translation := &gtfsrt.TranslatedString_Translation{Text: proto.String(text)}
	if language != "" {
		translation.Language = proto.String(language)
	}
	return translation
}

// unixTimestamp clamps negative pre-1970 timestamps to 0 so uint64 conversion
// never wraps if an out-of-range row was stored directly in the database.
func unixTimestamp(t time.Time) uint64 {
	return uint64(max(t.Unix(), 0))
}
