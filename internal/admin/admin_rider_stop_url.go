package admin

import (
	"errors"
	"net/url"
	"strings"
)

// riderStopPlaceholder is where RIDER_STOP_URL puts a stop's ID.
const riderStopPlaceholder = "{stop_id}"

// RiderStopURL is the address of a stop's page in the agency's rider app, with
// {stop_id} where the stop's ID goes, such as
// https://wayfinder.example.org/stops/1_{stop_id}. Empty when there is none.
type RiderStopURL string

// ParseRiderStopURL reads RIDER_STOP_URL. Empty or only whitespace means
// there is none. Anything else must be an https URL with a host and
// {stop_id} in it, and no username or password: it is printed on paper for
// anyone to read.
func ParseRiderStopURL(raw string) (RiderStopURL, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	u, err := url.Parse(v)
	if err != nil {
		// Not wrapped: url.Parse's error repeats the whole value.
		return "", errors.New("RIDER_STOP_URL is not a valid URL")
	}
	// Hostname, not Host: "https://:8080/stops/{stop_id}" has a port but no host.
	if u.Scheme != "https" || u.Hostname() == "" {
		return "", errors.New("RIDER_STOP_URL must be an https URL with a host")
	}
	if u.User != nil {
		return "", errors.New("RIDER_STOP_URL must not carry a username or password: it is printed on sheets at the stops")
	}
	if !strings.Contains(v, riderStopPlaceholder) {
		return "", errors.New("RIDER_STOP_URL must have " + riderStopPlaceholder + " where the stop's ID goes")
	}
	return RiderStopURL(v), nil
}

// For is the address of the page of the stop stopID, with the ID escaped for
// the part of the address it goes in, or "" when no address reaches it: a
// browser takes a part of the path that is only "." or "..", escaped as %2E
// or not, as a step along the path. The fragment, after #, is never such a
// step, so dots there are only the ID.
func (r RiderStopURL) For(stopID string) string {
	rest, fragment, hasFragment := strings.Cut(string(r), "#")
	path, query, hasQuery := strings.Cut(rest, "?")
	parts := strings.Split(path, "/")
	for i, part := range parts {
		if !strings.Contains(part, riderStopPlaceholder) {
			continue
		}
		parts[i] = strings.ReplaceAll(part, riderStopPlaceholder, url.PathEscape(stopID))
		// The ID cannot bring a %2E (PathEscape turns its % into %25), but
		// the address as written can put one beside it.
		if step := strings.ReplaceAll(strings.ToLower(parts[i]), "%2e", "."); step == "." || step == ".." {
			return ""
		}
	}
	addr := strings.Join(parts, "/")
	if hasQuery {
		addr += "?" + strings.ReplaceAll(query, riderStopPlaceholder, url.QueryEscape(stopID))
	}
	if hasFragment {
		addr += "#" + strings.ReplaceAll(fragment, riderStopPlaceholder, url.PathEscape(stopID))
	}
	return addr
}
