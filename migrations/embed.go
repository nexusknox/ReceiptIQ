// Package migrations embeds the versioned SQL migration files so the
// compiled binary can migrate a database without extra files on disk.
package migrations

import "embed"

// FS holds every *.sql file in this directory.
//
//go:embed *.sql
var FS embed.FS
