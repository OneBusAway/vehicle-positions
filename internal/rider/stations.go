package rider

import (
	"cmp"
	"slices"
	"strings"

	gtfs "github.com/OneBusAway/go-gtfs"
)

type indexedStation struct {
	info      StopInfo
	platforms []string
}

// indexStations keeps stations with at least one platform served by an
// indexed trip. Station IDs stay separate from actual trip stop IDs.
func (ix *Index) indexStations(stops []gtfs.Stop) {
	ix.stations = make(map[string]indexedStation)
	for _, platform := range stops {
		parent := platform.Parent
		if platform.Type != gtfs.StopType_Stop || parent == nil || parent.Type != gtfs.StopType_Station {
			continue
		}
		stop, served := ix.stops[platform.Id]
		if !served {
			continue
		}
		station, found := ix.stations[parent.Id]
		if !found {
			pos, ok := stopPos(parent)
			if !ok {
				pos = stop.Pos
			}
			station.info = StopInfo{ID: parent.Id, Code: strings.TrimSpace(parent.Code), Name: parent.Name, Pos: pos}
		}
		station.platforms = append(station.platforms, platform.Id)
		for _, route := range stop.Routes {
			if !slices.Contains(station.info.Routes, route) {
				station.info.Routes = append(station.info.Routes, route)
			}
		}
		ix.stations[parent.Id] = station
	}
	routeOrder := make(map[string]int, len(ix.routeList))
	for i, route := range ix.routeList {
		routeOrder[route.ID] = i
	}
	for _, station := range ix.stations {
		slices.Sort(station.platforms)
		slices.SortFunc(station.info.Routes, func(a, b string) int { return cmp.Compare(routeOrder[a], routeOrder[b]) })
	}
}

// StopOrStation looks up either a served stop or a station with served platforms.
func (ix *Index) StopOrStation(id string) (StopInfo, bool) {
	if station, ok := ix.stations[id]; ok {
		info := station.info
		info.Routes = slices.Clone(info.Routes)
		return info, true
	}
	return ix.Stop(id)
}

// Stations lists the stations with served platforms in natural name order.
func (ix *Index) Stations() []StopInfo {
	out := make([]StopInfo, 0, len(ix.stations))
	for _, station := range ix.stations {
		info := station.info
		info.Routes = slices.Clone(info.Routes)
		out = append(out, info)
	}
	slices.SortFunc(out, func(a, b StopInfo) int {
		if c := compareNatural(a.Name, b.Name); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}

// StationPlatforms returns the served platforms of a station in stop ID order.
func (ix *Index) StationPlatforms(id string) []StopInfo {
	platforms := ix.stations[id].platforms
	if len(platforms) == 0 {
		return nil
	}
	out := make([]StopInfo, 0, len(platforms))
	for _, id := range platforms {
		stop, _ := ix.Stop(id)
		out = append(out, stop)
	}
	return out
}
