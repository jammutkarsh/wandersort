package migrations

// schema010 keeps the id an iPhone writes into both files of a Live Photo.
var schema010 = Migration{
	Version:     10,
	Description: "Live Photo id",
	SQL: []string{
		// ContentIdentifier of a photo or video: the same in both files of one
		// Live Photo, whatever they are named. '' = read, and it has none; NULL =
		// read by an earlier version, which didn't ask
		`ALTER TABLE file_metadata ADD COLUMN live_photo_id TEXT`,
	},
}
