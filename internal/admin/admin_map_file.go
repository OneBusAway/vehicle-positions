package admin

import "net/url"

// MapFile is the agency's PMTiles map file (MAP_PMTILES_URL) as the admin's
// two map pages need it: where it is, and the host to open a connection to
// while the page loads. The zero value is no file, and the pages draw
// OpenStreetMap's tiles as they did before there could be one.
type MapFile struct {
	URL    string
	Origin string
}

// NewMapFile takes the address api.ParseMapPMTilesURL accepted, nil when the
// agency has set none.
func NewMapFile(pmtilesURL *string) MapFile {
	if pmtilesURL == nil {
		return MapFile{}
	}
	u, err := url.Parse(*pmtilesURL)
	if err != nil {
		return MapFile{}
	}
	return MapFile{URL: *pmtilesURL, Origin: u.Scheme + "://" + u.Host}
}
