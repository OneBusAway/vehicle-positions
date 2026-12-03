package app

import "net/url"

// mapFile is the agency's PMTiles map file (MAP_PMTILES_URL) as the admin's
// two map pages need it: where it is, and the host to open a connection to
// while the page loads. The zero value is no file, and the pages draw
// OpenStreetMap's tiles as they did before there could be one.
type mapFile struct {
	URL    string
	Origin string
}

// newMapFile takes the address api.ParseMapPMTilesURL accepted, nil when the
// agency has set none.
func newMapFile(pmtilesURL *string) mapFile {
	if pmtilesURL == nil {
		return mapFile{}
	}
	u, err := url.Parse(*pmtilesURL)
	if err != nil {
		return mapFile{}
	}
	return mapFile{URL: *pmtilesURL, Origin: u.Scheme + "://" + u.Host}
}
