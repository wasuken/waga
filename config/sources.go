package config

import _ "embed"

//go:embed sources.seed.sql
var sourceSeedSQL string

// SourceSeedSQL は配布物に同梱する初期ソースのSQLを返す。
func SourceSeedSQL() string { return sourceSeedSQL }
