package migrations

// schema006 changes no table. Folder rules live in the library's settings,
// which a build from before them reads, then writes back without the rules;
// it would also scan and copy the folders they ignore. Recording this version
// makes such a build refuse the library (ErrNewerSchema) instead.
var schema006 = Migration{
	Version:     6,
	Description: "folder rules",
}
