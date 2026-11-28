package db

import "embed"

// Files holds every migration, seed and check, so tools and tests build databases from exactly
// the files in this repository.
//
//go:embed core/migrations/*.sql core/seeds/*.sql core/checks/*.sql core/tests/*.sql
//go:embed payments/migrations/*.sql payments/seeds/*.sql payments/checks/*.sql payments/tests/*.sql
var Files embed.FS
