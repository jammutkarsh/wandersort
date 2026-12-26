package migrations

// schema011 keeps what goes with a photo beside it when the plan takes another
// copy of that photo.
var schema011 = Migration{
	Version:     11,
	Description: "files planned with a photo of another folder",
	SQL: []string{
		// file_registry.id of the photo this Live Photo video or sidecar goes
		// with, when the plan takes that photo from another folder than the one
		// this file is in (vfs.goWithCopies); NULL when it doesn't. No foreign key:
		// each photo forgotten would search the whole plan for it. An id is never
		// used again, so one whose photo is gone names nothing
		`ALTER TABLE virtual_fs_entries ADD COLUMN with_photo INTEGER`,
	},
}
