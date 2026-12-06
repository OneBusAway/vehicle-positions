package httpx

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/OneBusAway/vehicle-positions/internal/model"
)

// RefuseUnstorableURL answers 400 to an admin request, to the API or a page,
// with a query value Postgres can't hold, and 404 to a page whose path has one.
// Every search and filter, and the id in a page's path, is looked up as it was
// sent, so such a value would be a 500 and an error in the log. The API checks
// the ids in its own paths.
func RefuseUnstorableURL(next http.Handler) http.Handler {
	const problem = "query parameters must be UTF-8 with no NUL characters"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api := strings.HasPrefix(r.URL.Path, "/api/v1/admin/")
		if strings.HasPrefix(r.URL.Path, "/admin/") && !model.StorableText(r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		if (api || strings.HasPrefix(r.URL.Path, "/admin/")) && !storableQuery(r.URL.Query()) {
			if api {
				WriteJSON(w, http.StatusBadRequest, map[string]string{"error": problem})
			} else {
				http.Error(w, problem, http.StatusBadRequest)
			}
			return
		}
		next.ServeHTTP(w, r)
	})
}

func storableQuery(query url.Values) bool {
	for _, values := range query {
		for _, v := range values {
			if !model.StorableText(v) {
				return false
			}
		}
	}
	return true
}
