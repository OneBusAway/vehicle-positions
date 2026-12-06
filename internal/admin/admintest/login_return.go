package admintest

import (
	"net/http"
	"net/url"
)

// LoginLocation is where requireAdminPage sends a request without an admin
// session: a GET carries the page it asked for as next, any other method
// gets the plain login page.
func LoginLocation(method, target string) string {
	if method != http.MethodGet {
		return "/admin/login"
	}
	return "/admin/login?" + url.Values{"next": {target}}.Encode()
}
