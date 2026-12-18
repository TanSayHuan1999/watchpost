// Package migrations carries the SQL schema, embedded in the binary and
// applied at startup. The schema is idempotent (IF NOT EXISTS throughout),
// so applying on every boot is safe.
package migrations

import _ "embed"

//go:embed 001_init.sql
var InitSQL string

//go:embed 002_stage2.sql
var Stage2SQL string

//go:embed 003_stage3.sql
var Stage3SQL string
