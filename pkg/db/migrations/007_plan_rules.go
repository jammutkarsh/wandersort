package migrations

// schema007 keeps the folder rules the plan was built from while they differ
// from the library's: a rule saved waits for the next scan to sort by it, and
// no copy runs until then. NULL while the plan and the settings agree. An older
// build, which would copy by the old rules, refuses the library
// (ErrNewerSchema).
var schema007 = Migration{
	Version:     7,
	Description: "folder rules wait for a scan",
	SQL:         []string{`ALTER TABLE library_settings ADD COLUMN plan_rules TEXT`},
}
