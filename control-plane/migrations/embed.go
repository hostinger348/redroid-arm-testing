// Package migrations embeds the versioned PostgreSQL schema so the API and the
// migration command can apply exactly the migrations shipped in this binary.
package migrations

import "embed"

// FS contains every goose migration file in this directory.
//
//go:embed *.sql
var FS embed.FS
