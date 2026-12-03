package admintest

import (
	"regexp"
)

// RailState is how the menu shows one page's link.
type RailState string

const (
	railMissing RailState = "missing"
	RailLinked  RailState = "linked"
	RailOpen    RailState = "open"
)

// RailLink reports how the rail in body shows the link to href: not there,
// there, or there and marked as the page that is open.
func RailLink(body, href string) RailState {
	m := regexp.MustCompile(`<a class="rail-item" href="` + regexp.QuoteMeta(href) + `"( aria-current="page")? `).FindStringSubmatch(body)
	switch {
	case m == nil:
		return railMissing
	case m[1] != "":
		return RailOpen
	default:
		return RailLinked
	}
}
