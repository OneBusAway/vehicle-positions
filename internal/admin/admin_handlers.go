package admin

import (
	"bytes"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"path"

	"github.com/OneBusAway/vehicle-positions/internal/config"
	"github.com/OneBusAway/vehicle-positions/web"
)

// AdminUIEnabled reports whether the admin UI should be served, controlled by
// the ADMIN_UI_ENABLED environment variable (default true). Any value
// strconv.ParseBool accepts as false (0, f, F, FALSE, false, ...) turns it
// off; unset or unparseable values leave it on.
func AdminUIEnabled() bool { return config.EnvBoolOrDefault("ADMIN_UI_ENABLED", true) }

type embeddedTemplates struct {
	public map[string]*template.Template
	admin  map[string]*template.Template
}

// loadTemplates parses the embedded admin UI templates once at startup. It
// returns an error rather than panicking so callers can log it with context
// and exit cleanly, consistent with the rest of the server's startup error
// handling. A template names a static file as {{asset "js/app.js"}}, which
// is the address a browser may keep the file from (staticAssets.url).
func loadTemplates(static *staticAssets) (*embeddedTemplates, error) {
	funcs := template.FuncMap{"asset": static.url}

	adminViews := []string{
		"alerts.html",
		"webhook_detail.html",
		"api_keys.html",
		"audit.html",
		"dashboard.html",
		"driver_setup.html",
		"health.html",
		"import.html",
		"map.html",
		"more.html",
		"report_drivers.html", "report_driver.html",
		"reports.html",
		"rider.html",
		"trips.html",
		"trip_detail.html",
		"users.html",
		"vehicles.html",
		"vehicle_form.html",
		"user_form.html",
		"notices.html",
		"notice_form.html",
		"notice_print.html",
	}

	admin := make(map[string]*template.Template, len(adminViews))
	for _, view := range adminViews {
		tmpl, err := template.New(view).Funcs(funcs).ParseFS(
			web.Files,
			"templates/layout/*.html",
			path.Join("templates/views", view),
		)
		if err != nil {
			return nil, fmt.Errorf("parse admin view %q: %w", view, err)
		}
		admin[view] = tmpl
	}

	// The pages with no shell around them: sign in, and what stands in for
	// a page that answered with an error.
	public := make(map[string]*template.Template)
	for _, view := range []string{"login.html", "error.html"} {
		tmpl, err := template.New(view).Funcs(funcs).ParseFS(
			web.Files,
			path.Join("templates/views", view),
			"templates/layout/parts.html",
		)
		if err != nil {
			return nil, fmt.Errorf("parse public view %q: %w", view, err)
		}
		public[view] = tmpl
	}

	return &embeddedTemplates{public: public, admin: admin}, nil
}

// renderInto looks up the parsed template set by view name and executes
// rootName into a buffer first, so a mid-render failure yields a clean 500
// instead of a half-written 200 with a corrupted body. An unknown view is a
// programmer error (the route registered it) but is still reported rather
// than silently ignored.
//
// renderInto owns writing the status line: it calls WriteHeader(status) only
// after the template has rendered successfully, so callers can keep setting
// headers (e.g. takeFlash's clearing Set-Cookie) right up until the render,
// and a template failure still yields a clean 500 via http.Error rather than
// an error body under an already-committed non-200 status.
func renderInto(w http.ResponseWriter, status int, set map[string]*template.Template, view, rootName string, data map[string]interface{}) {
	tmpl, ok := set[path.Base(view)]
	if !ok {
		slog.Error("template render failed", "view", view, "error", "no such template")
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, rootName, data); err != nil {
		slog.Error("template render failed", "view", view, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	if _, err := buf.WriteTo(w); err != nil {
		// The header is already committed, so we can't convert this to a
		// 500 — log it so a truncated response is at least visible server-side.
		slog.Error("template response write failed", "view", view, "error", err)
	}
}
