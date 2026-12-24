package migrations

// schema008 keeps what the user leaves out. An older build, which would plan
// and copy it, refuses the library (ErrNewerSchema).
var schema008 = Migration{
	Version:     8,
	Description: "files left out",
	SQL: []string{
		// The contents left out, by file_metadata.file_hash. Rows outlive the
		// files: a content found again later stays out
		`CREATE TABLE left_out (
			file_hash TEXT PRIMARY KEY,
			-- why, in the words of whoever left it out
			label     TEXT NOT NULL,
			added_at  TEXT NOT NULL
		) STRICT`,

		// The files not copied yet that left_out keeps out, a left-out photo's
		// Live Photo video and sidecars included. Worked out from left_out by
		// each plan and each change to left_out, never edited on its own
		`CREATE TABLE left_out_files (
			file_id INTEGER PRIMARY KEY REFERENCES file_registry(id) ON DELETE CASCADE
		) STRICT`,
	},
}
