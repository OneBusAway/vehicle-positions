// Package web holds the admin site's templates and static files, compiled
// into the server.
package web

import "embed"

// Files is the templates and the static files, by their path under web.
//
//go:embed templates static
var Files embed.FS
