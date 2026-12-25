package migrations

// schema009 keeps the photos of one shot together in what is left out, and
// copies whole the folders a rule copies as is.
var schema009 = Migration{
	Version:     9,
	Description: "shots left out whole, folders copied as is whole",
	SQL: []string{
		// The same for the photos of one shot (a RAW, its JPG, an edited version),
		// which go and come back together; NULL for a photo alone, and for one left
		// out before this version until what is left out is next worked out
		`ALTER TABLE left_out ADD COLUMN shot TEXT`,

		// The files of a content left out, not copied yet, that are copied all the
		// same because a folder rule copies their folder as is. Worked out with
		// left_out_companions
		`CREATE TABLE left_out_as_is (
			file_id INTEGER PRIMARY KEY REFERENCES file_registry(id) ON DELETE CASCADE
		) STRICT`,
	},
}
