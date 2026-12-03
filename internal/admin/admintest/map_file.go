package admintest

import (
	"regexp"
)

// MapFileAttr reads the map file a map's element names.
var MapFileAttr = regexp.MustCompile(`\sdata-map-file="([^"]*)"`)
