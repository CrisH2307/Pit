// Package migrations holds the database schema. Files are applied in name order and never edited after a merge.
package migrations

import "embed"

//go:embed *.sql
var Files embed.FS
