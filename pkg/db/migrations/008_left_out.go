package migrations

// schema008 keeps what the user leaves out. An older build, which would plan
// and copy it, refuses the library (ErrNewerSchema).
var schema008 = Migration{
	Version:     8,
	Description: "files left out",
	SQL: []string{
		// The contents left out, and the other photos of their shots, by file_metadata.file_hash. Rows outlive the
		// files: a content found again later stays out
		`CREATE TABLE left_out (
			file_hash TEXT PRIMARY KEY,
			-- why, in the words of whoever left it out
			label     TEXT NOT NULL,
			added_at  TEXT NOT NULL,
			-- the same for the photos of one shot (a RAW, its JPG, an edited
			-- version), which go and come back together; NULL for a photo alone
			shot      TEXT
		) STRICT`,

		// The Live Photo videos and sidecars, not copied yet, that go with a
		// photo left out. Worked out from left_out by each plan, each change to
		// left_out and each change to the folder rules, never edited on its own.
		// The files of left_out's own contents are never here: they are found by
		// their hash (db.LeftOut), so none can be missed
		`CREATE TABLE left_out_companions (
			file_id INTEGER PRIMARY KEY REFERENCES file_registry(id) ON DELETE CASCADE
		) STRICT`,

		// The files of a content left out, not copied yet, that are copied all the
		// same because a folder rule copies their folder as is. Worked out with
		// left_out_companions
		`CREATE TABLE left_out_as_is (
			file_id INTEGER PRIMARY KEY REFERENCES file_registry(id) ON DELETE CASCADE
		) STRICT`,
	},
}
