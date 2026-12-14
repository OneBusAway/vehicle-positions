package app

import (
	"context"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
	"github.com/OneBusAway/vehicle-positions/internal/model"
)

// alertFeed is the LocationStore that POST /api/v1/locations saves through, so
// the watcher sees every report the server saves. One refused or not saved was
// answered with an error and is not recorded. A saved report is recorded even
// when the tracker then refuses it because the vehicle was removed while it was
// being handled: the report did happen, and the watcher only uses it while the
// vehicle has an active trip.
type alertFeed struct {
	model.LocationStore
	alerts *alerting.AlertWatcher
}

// alertFeedWithForecasts preserves forecast persistence through the
// location-report wrapper used by the production HTTP route.
type alertFeedWithForecasts struct {
	alertFeed
	arrivals.ForecastSaver
}

func (f alertFeed) SaveLocation(ctx context.Context, loc *model.LocationReport) error {
	if err := f.LocationStore.SaveLocation(ctx, loc); err != nil {
		return err
	}
	f.alerts.Report(loc, time.Now())
	return nil
}
