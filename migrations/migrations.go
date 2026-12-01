// Package migrations holds the database's schema migrations, compiled into
// the server.
package migrations

import "embed"

// Files is every migration, by its file name.
//
//go:embed *.sql
var Files embed.FS
