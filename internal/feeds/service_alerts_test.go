package feeds

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
	"github.com/OneBusAway/vehicle-positions/internal/notices"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

var alertsNow = time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

func alertNotice(id int64, targets ...notices.Target) notices.Notice {
	return notices.Notice{ID: id, Draft: notices.Draft{
		Effect: "DETOUR", Cause: "CONSTRUCTION",
		Header: "Route 1: diverted", Description: "Board at Stop ST1.\nAllow 10 more minutes.",
		StartsAt: alertsNow.Add(-time.Hour), Targets: targets,
	}}
}

// alertsOf is the feed of open over ix at alertsNow, by entity id.
func alertsOf(t *testing.T, ix *rider.Index, open ...notices.Notice) (*gtfsrt.FeedMessage, map[string]*gtfsrt.Alert) {
	t.Helper()
	board := notices.NewBoard(open, func() *rider.Index { return ix })
	feed := buildServiceAlerts(board.Snapshot(alertsNow), alertsNow)
	alerts := make(map[string]*gtfsrt.Alert, len(feed.GetEntity()))
	for _, e := range feed.GetEntity() {
		require.NotNil(t, e.GetAlert(), "entity %s carries no Alert", e.GetId())
		require.Nil(t, e.Vehicle)
		require.Nil(t, e.TripUpdate)
		alerts[e.GetId()] = e.GetAlert()
	}
	require.Len(t, alerts, len(feed.GetEntity()), "entity ids are unique")
	return feed, alerts
}

func TestServiceAlerts_OneAlertPerNotice(t *testing.T) {
	end := alertsNow.Add(48 * time.Hour)
	full := alertNotice(7, notices.Target{RouteID: "R1"}, notices.Target{StopID: "LP1"}, notices.Target{RouteID: "R2", StopID: "LP2"})
	full.EndsAt = &end
	full.URL = "https://example.org/detour"
	plain := alertNotice(8, notices.Target{})
	plain.Effect, plain.Cause = "NO_SERVICE", notices.UnknownCause
	plain.StartsAt = alertsNow.Add(24 * time.Hour)

	feed, alerts := alertsOf(t, ridertest.PlainFixtureIndex(t), full, plain)
	require.Len(t, alerts, 2)

	assert.Equal(t, "2.0", feed.GetHeader().GetGtfsRealtimeVersion())
	assert.Equal(t, gtfsrt.FeedHeader_FULL_DATASET, feed.GetHeader().GetIncrementality())
	assert.Equal(t, uint64(alertsNow.Unix()), feed.GetHeader().GetTimestamp(), "stamped with the time of the fetch")

	a := alerts["notice-7"]
	require.NotNil(t, a)
	require.Len(t, a.GetActivePeriod(), 1)
	assert.Equal(t, uint64(alertsNow.Add(-time.Hour).Unix()), a.GetActivePeriod()[0].GetStart())
	assert.Equal(t, uint64(end.Unix()), a.GetActivePeriod()[0].GetEnd())
	assert.Equal(t, gtfsrt.Alert_CONSTRUCTION, a.GetCause())
	assert.Equal(t, gtfsrt.Alert_DETOUR, a.GetEffect())
	require.Len(t, a.GetHeaderText().GetTranslation(), 1)
	assert.Equal(t, "Route 1: diverted", a.GetHeaderText().GetTranslation()[0].GetText())
	assert.Nil(t, a.GetHeaderText().GetTranslation()[0].Language, "the fixture gives no language, so the one translation is untagged")
	assert.Equal(t, "Board at Stop ST1.\nAllow 10 more minutes.", a.GetDescriptionText().GetTranslation()[0].GetText())
	assert.Equal(t, "https://example.org/detour", a.GetUrl().GetTranslation()[0].GetText())

	require.Len(t, a.GetInformedEntity(), 3)
	route, stop, routeAtStop := a.GetInformedEntity()[0], a.GetInformedEntity()[1], a.GetInformedEntity()[2]
	assert.Equal(t, "R1", route.GetRouteId())
	assert.Nil(t, route.StopId)
	assert.Nil(t, route.AgencyId)
	assert.Equal(t, "LP1", stop.GetStopId())
	assert.Equal(t, "A", stop.GetAgencyId(), "a stop for every route is named with its agency")
	assert.Nil(t, stop.RouteId)
	assert.Equal(t, "R2", routeAtStop.GetRouteId())
	assert.Equal(t, "LP2", routeAtStop.GetStopId())
	for _, e := range a.GetInformedEntity() {
		assert.Nil(t, e.Trip)
		assert.Nil(t, e.RouteType)
		assert.Nil(t, e.DirectionId)
	}

	b := alerts["notice-8"]
	require.NotNil(t, b, "a notice that starts tomorrow is in the feed today")
	require.Len(t, b.GetActivePeriod(), 1)
	assert.Equal(t, uint64(alertsNow.Add(24*time.Hour).Unix()), b.GetActivePeriod()[0].GetStart())
	assert.Nil(t, b.GetActivePeriod()[0].End, "until further notice has no end")
	assert.Equal(t, gtfsrt.Alert_UNKNOWN_CAUSE, b.GetCause())
	assert.Equal(t, gtfsrt.Alert_NO_SERVICE, b.GetEffect())
	assert.Nil(t, b.Url, "no link, no url")
	require.Len(t, b.GetInformedEntity(), 1)
	assert.Equal(t, "A", b.GetInformedEntity()[0].GetAgencyId(), "the whole network is the agency")
	assert.Nil(t, b.GetInformedEntity()[0].RouteId)

	// The fields this server does not publish.
	for id, alert := range alerts {
		assert.Nil(t, alert.SeverityLevel, id)
		assert.Nil(t, alert.TtsHeaderText, id)
		assert.Nil(t, alert.TtsDescriptionText, id)
		assert.Nil(t, alert.Image, id)
	}
}

func TestServiceAlerts_TextsCarryTheSchedulesLanguage(t *testing.T) {
	ix := ridertest.FixtureIndexEdited(t, func(member string, old []byte) []byte {
		if member == "agency.txt" {
			return []byte("agency_id,agency_name,agency_url,agency_timezone,agency_lang\nA,Test,http://example.com,America/Los_Angeles,sw\n")
		}
		return old
	})
	n := alertNotice(1, notices.Target{})
	n.URL = "https://example.org/sw"
	_, alerts := alertsOf(t, ix, n)
	a := alerts["notice-1"]
	require.NotNil(t, a)
	for _, text := range []*gtfsrt.TranslatedString{a.GetHeaderText(), a.GetDescriptionText(), a.GetUrl()} {
		require.Len(t, text.GetTranslation(), 1)
		assert.Equal(t, "sw", text.GetTranslation()[0].GetLanguage())
	}
}

func TestServiceAlerts_ATargetTheScheduleLacksIsNotSent(t *testing.T) {
	partly := alertNotice(1, notices.Target{RouteID: "R9"}, notices.Target{RouteID: "R1"})
	gone := alertNotice(2, notices.Target{StopID: "ST9"}, notices.Target{RouteID: "R2", StopID: "ST1"})
	feed, alerts := alertsOf(t, ridertest.PlainFixtureIndex(t), partly, gone)

	require.Len(t, feed.GetEntity(), 1, "a notice with no target left is left out")
	a := alerts["notice-1"]
	require.NotNil(t, a)
	require.Len(t, a.GetInformedEntity(), 1)
	assert.Equal(t, "R1", a.GetInformedEntity()[0].GetRouteId())
}

func TestServiceAlerts_NoNoticesIsAValidEmptyFeed(t *testing.T) {
	feed, alerts := alertsOf(t, ridertest.PlainFixtureIndex(t))
	assert.Empty(t, alerts)
	assert.Equal(t, uint64(alertsNow.Unix()), feed.GetHeader().GetTimestamp())
	data, err := proto.Marshal(feed)
	require.NoError(t, err)
	var back gtfsrt.FeedMessage
	require.NoError(t, proto.Unmarshal(data, &back))
	assert.Equal(t, "2.0", back.GetHeader().GetGtfsRealtimeVersion())
	assert.Empty(t, back.GetEntity())
}

// TestServiceAlerts_EveryChoiceIsASpecValue checks each effect and cause a
// notice can be stored with is one the feed can publish, by its name in the
// spec: noticeEntity looks the stored name up, and a name the spec lacks
// would be published as 0, which is no value at all.
func TestServiceAlerts_EveryChoiceIsASpecValue(t *testing.T) {
	for _, c := range notices.Effects {
		_, ok := gtfsrt.Alert_Effect_value[c.Value]
		assert.True(t, ok, "effect %s", c.Value)
		assert.NotEqual(t, "UNKNOWN_EFFECT", c.Value)
	}
	assert.Len(t, notices.Effects, len(gtfsrt.Alert_Effect_value)-1, "every effect in the spec but UNKNOWN_EFFECT")
	for _, c := range notices.Causes {
		_, ok := gtfsrt.Alert_Cause_value[c.Value]
		assert.True(t, ok, "cause %s", c.Value)
	}
	assert.Len(t, notices.Causes, len(gtfsrt.Alert_Cause_value), "every cause in the spec")
}

func TestHandleGetServiceAlerts_ProtobufAndJSON(t *testing.T) {
	ix := ridertest.PlainFixtureIndex(t)
	board := notices.NewBoard([]notices.Notice{alertNotice(3, notices.Target{StopID: "ST2"})}, func() *rider.Index { return ix })
	handler := HandleGetServiceAlerts(board)

	before := uint64(time.Now().Unix())
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodGet, "/gtfs-rt/service-alerts", nil))
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "application/x-protobuf", w.Header().Get("Content-Type"))
	var fromProtobuf gtfsrt.FeedMessage
	require.NoError(t, proto.Unmarshal(w.Body.Bytes(), &fromProtobuf))
	require.Len(t, fromProtobuf.GetEntity(), 1)
	assert.Equal(t, "notice-3", fromProtobuf.GetEntity()[0].GetId())
	assert.GreaterOrEqual(t, fromProtobuf.GetHeader().GetTimestamp(), before)
	assert.LessOrEqual(t, fromProtobuf.GetHeader().GetTimestamp(), uint64(time.Now().Unix()))

	w = httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodGet, "/gtfs-rt/service-alerts?format=json", nil))
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "application/json", w.Header().Get("Content-Type"))
	var fromJSON gtfsrt.FeedMessage
	require.NoError(t, protojson.Unmarshal(w.Body.Bytes(), &fromJSON))
	require.Len(t, fromJSON.GetEntity(), 1)
	assert.True(t, proto.Equal(fromProtobuf.GetEntity()[0], fromJSON.GetEntity()[0]), "the same alert in either format")
}

func TestServiceAlerts_ClampsPre1970Timestamps(t *testing.T) {
	n := alertNotice(9, notices.Target{})
	n.StartsAt = time.Date(1969, 1, 1, 0, 0, 0, 0, time.UTC)

	_, alerts := alertsOf(t, ridertest.PlainFixtureIndex(t), n)
	a := alerts["notice-9"]
	require.NotNil(t, a)
	require.Len(t, a.GetActivePeriod(), 1)
	assert.Zero(t, a.GetActivePeriod()[0].GetStart())
	assert.Nil(t, a.GetActivePeriod()[0].End)

	end := time.Date(1969, 12, 31, 23, 59, 59, 0, time.UTC)
	n.EndsAt = &end
	feed := buildServiceAlerts(&notices.Snapshot{
		Postings: []notices.Posting{{Notice: n, Selectors: []notices.Selector{{AgencyID: "A"}}}},
	}, alertsNow)
	require.Len(t, feed.GetEntity(), 1)
	period := feed.GetEntity()[0].GetAlert().GetActivePeriod()[0]
	assert.Zero(t, period.GetStart())
	assert.Zero(t, period.GetEnd())
}

func TestServiceAlerts_CarriesEachLocalizedCopyOnOneAlert(t *testing.T) {
	n := alertNotice(12, notices.Target{RouteID: "R1"})
	n.Language = "en"
	n.Translations = []notices.Translation{
		{Language: "es-MX", Header: "Desvío de la ruta 1", Description: "Suba en la parada ST1."},
		{Language: "fr", Header: "Déviation de la ligne 1", Description: "Montez à l’arrêt ST1."},
	}
	feed, _ := alertsOf(t, ridertest.PlainFixtureIndex(t), n)
	body, err := proto.Marshal(feed)
	require.NoError(t, err)
	var decoded gtfsrt.FeedMessage
	require.NoError(t, proto.Unmarshal(body, &decoded))
	require.Len(t, decoded.Entity, 1)
	assert.Equal(t, "notice-12", decoded.Entity[0].GetId())
	alert := decoded.Entity[0].GetAlert()
	require.Len(t, alert.GetHeaderText().GetTranslation(), 3)
	require.Len(t, alert.GetDescriptionText().GetTranslation(), 3)
	assert.Equal(t, "en", alert.HeaderText.Translation[0].GetLanguage())
	assert.Equal(t, n.Header, alert.HeaderText.Translation[0].GetText())
	assert.Equal(t, n.Description, alert.DescriptionText.Translation[0].GetText())
	for i, alt := range n.Translations {
		assert.Equal(t, alt.Language, alert.HeaderText.Translation[i+1].GetLanguage())
		assert.Equal(t, alt.Header, alert.HeaderText.Translation[i+1].GetText())
		assert.Equal(t, alt.Language, alert.DescriptionText.Translation[i+1].GetLanguage())
		assert.Equal(t, alt.Description, alert.DescriptionText.Translation[i+1].GetText())
	}
}
