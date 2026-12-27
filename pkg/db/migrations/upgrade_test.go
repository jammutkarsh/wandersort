package migrations

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jmoiron/sqlx"
)

// pinned is the hash of every migration's queries. A library that ran one
// never runs it again, so a change to it reaches new libraries only.
var pinned = map[uint]string{
	1:  "3db298b62f4eaa32491cfa99838bd1d96af99821bfa138a97dd726f84aaa1d48",
	2:  "b9c6747de26e587363e07b249cea74ae61b9fb51b935367504cc3e18636a724b",
	3:  "b389a5f8d88dce261e3fdfe4afdc36974d73378290340ab95c98e504e24933d4",
	4:  "8ffa636eb1d1f765b1b559b0944a89fc25e173004c0bcceee2089677f5a90ed4",
	5:  "19856d6266446c2d6aea8906bff4707ac32535780355116d7d0e90aea15e0e39",
	6:  "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
	7:  "4c97c6e7ba0a6eb2a91bb1c02cb6f841a22cac90318214ecb759f48b895a07bf",
	8:  "0bdbd8be386e3043243cef3f0d9c06803d215518c117e3c782d4b2713eb71722",
	9:  "1ab5ed66285ff57145cbfefea1297f140a16d94b920b8c55f64ac1e78d5ec3c9",
	10: "4b8d9418e7a90da4361d215b2b97972a4090da02dea984c01ba2dd7bb5854c7f",
	11: "ebd008bdf5cbf67c28c222ce68cd23a7c82fb0e05e7b9cd1198d14d816f2eb63",
}

func TestMigrationsNeverChange(t *testing.T) {
	for _, m := range schemas {
		queries := strings.Join(m.SQL, "\x00")
		if m.Unless != "" {
			queries = m.Unless + "\x00" + queries
		}
		sum := sha256.Sum256([]byte(queries))
		got := hex.EncodeToString(sum[:])
		switch want, ok := pinned[m.Version]; {
		case !ok:
			t.Errorf("migration %d is not pinned: add its hash, %s", m.Version, got)
		case got != want:
			t.Errorf("migration %d changed (%s, want %s): libraries that ran it won't run it again; add a new migration instead", m.Version, got, want)
		}
	}
}

// openAtVersion is a database migrated to version, as an older release left it.
func openAtVersion(t *testing.T, version uint) *sqlx.DB {
	t.Helper()
	db := openTestDB(t)
	db.SetMaxOpenConns(1) // :memory: is per connection
	if _, err := db.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		t.Fatal(err)
	}
	all := schemas
	swapSchemas(t, all[:version])
	if _, err := Run(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	schemas = all
	return db
}

const seedPublished = `
INSERT INTO file_registry (id, file_dir, file_name, file_size, file_modified_at, volume_uuid,
	discovered_at, last_seen_at, last_seen_scan, media_type, file_extension, placed) VALUES
	(1, '/card', 'a.jpg', 10, '2024-06-03T10:00:00.000000000', 'VOL', 'd', 's', 3, 'IMAGE', '.jpg', 0),
	(2, '/card', 'b.jpg', 20, '2024-06-03T10:00:00.000000000', NULL,  'd', 's', 3, 'IMAGE', '.jpg', 0),
	(3, '2024/06_June/03', 'c.jpg', 30, '2024-06-03T10:00:00.000000000', 'VOL', 'd', 's', 3, 'IMAGE', '.jpg', 1);
INSERT INTO errors (file_id, stage, op, kind, detail, first_seen_at, last_seen_at) VALUES
	(1, 'READ', 'open', 'other', '{}', 'f', 'l'), (3, 'VERIFY', 'hash', 'other', '{}', 'f', 'l');
`

type columnInfo struct {
	Name    string  `db:"name"`
	Type    string  `db:"type"`
	NotNull bool    `db:"notnull"`
	Default *string `db:"dflt_value"`
}

// registrySchema is file_registry's columns, whatever their order, and its indexes.
func registrySchema(t *testing.T, db *sqlx.DB) (columns, indexes []string) {
	t.Helper()
	var infos []columnInfo
	if err := db.Select(&infos, `SELECT name, type, "notnull", dflt_value FROM pragma_table_info('file_registry')`); err != nil {
		t.Fatal(err)
	}
	for _, c := range infos {
		def := "-"
		if c.Default != nil {
			def = *c.Default
		}
		null := "null"
		if c.NotNull {
			null = "not null"
		}
		columns = append(columns, strings.Join([]string{c.Name, c.Type, null, def}, " "))
	}
	slices.Sort(columns)
	if err := db.Select(&indexes, `SELECT l.name || ' ' || l."unique" || ' ' || group_concat(i.name)
		FROM pragma_index_list('file_registry') l, pragma_index_info(l.name) i GROUP BY l.name ORDER BY l.name`); err != nil {
		t.Fatal(err)
	}
	return columns, indexes
}

// A library made by a published release upgrades in place: every row and its
// dependants stay, and its schema is a new library's.
func TestPublishedLibraryUpgrades(t *testing.T) {
	ctx := context.Background()
	db := openAtVersion(t, 3)
	if _, err := db.Exec(seedPublished); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ctx, db); err != nil {
		t.Fatal(err)
	}

	var rows []struct {
		ID      int64  `db:"id"`
		Dir     string `db:"file_dir"`
		Volume  string `db:"volume_uuid"`
		MtimeNS int64  `db:"file_mtime_ns"`
		Placed  bool   `db:"placed"`
	}
	if err := db.Select(&rows, `SELECT id, file_dir, volume_uuid, file_mtime_ns, placed FROM file_registry ORDER BY id`); err != nil {
		t.Fatal(err)
	}
	// a library path names no source volume
	for i, want := range []string{"VOL", "", ""} {
		if len(rows) != 3 || rows[i].Volume != want || rows[i].MtimeNS != 0 {
			t.Fatalf("rows after the upgrade = %+v, want volumes VOL, '' and '' and no instants", rows)
		}
	}
	var dependants int
	if err := db.Get(&dependants, `SELECT count(*) FROM errors`); err != nil || dependants != 2 {
		t.Errorf("error rows after the upgrade = %d (%v), want 2", dependants, err)
	}
	var damaged int
	if err := db.Get(&damaged, `SELECT count(*) FROM pragma_foreign_key_check`); err != nil || damaged != 0 {
		t.Errorf("foreign key check found %d (%v)", damaged, err)
	}

	fresh := openAtVersion(t, uint(len(schemas)))
	gotColumns, gotIndexes := registrySchema(t, db)
	wantColumns, wantIndexes := registrySchema(t, fresh)
	if !slices.Equal(gotColumns, wantColumns) || !slices.Equal(gotIndexes, wantIndexes) {
		t.Errorf("upgraded schema = %v %v, want a new library's %v %v", gotColumns, gotIndexes, wantColumns, wantIndexes)
	}
	// two cards mounted in turn at one path hold different files
	if _, err := db.Exec(`INSERT INTO file_registry (file_dir, file_name, file_size, file_modified_at, volume_uuid,
		discovered_at, last_seen_at, media_type, file_extension) VALUES ('/card', 'a.jpg', 1, 'm', 'OTHER', 'd', 's', 'IMAGE', '.jpg')`); err != nil {
		t.Errorf("another card's file at the same path: %v", err)
	}
}

// A library made between releases already has version 4's columns under
// version 3: it is left as it is.
func TestLibraryMadeBetweenReleasesKeepsItsColumns(t *testing.T) {
	ctx := context.Background()
	db := openAtVersion(t, uint(len(schemas)))
	if _, err := db.Exec(`DELETE FROM schema_migrations WHERE version = 4`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO file_registry (file_dir, file_name, file_size, file_modified_at, file_mtime_ns, volume_uuid,
		discovered_at, last_seen_at, media_type, file_extension) VALUES ('/card', 'a.jpg', 1, 'm', 42, 'VOL', 'd', 's', 'IMAGE', '.jpg')`); err != nil {
		t.Fatal(err)
	}
	if n, err := Run(ctx, db); err != nil || n != 1 {
		t.Fatalf("Run = %d, %v, want version 4 recorded", n, err)
	}
	var mtime int64
	var volume string
	if err := db.QueryRow(`SELECT file_mtime_ns, volume_uuid FROM file_registry`).Scan(&mtime, &volume); err != nil || mtime != 42 || volume != "VOL" {
		t.Errorf("row = %d %q (%v), want 42 VOL", mtime, volume, err)
	}
	if n, err := Run(ctx, db); err != nil || n != 0 {
		t.Errorf("second Run = %d, %v, want nothing left", n, err)
	}
}

// A library from the release before upgrades with every file still in it and
// nothing left out, and that release, which would copy what is left out, then
// refuses it.
func TestLibraryUpgradesToLeavingFilesOut(t *testing.T) {
	ctx := context.Background()
	db := openAtVersion(t, 7)
	if _, err := db.Exec(`INSERT INTO file_registry (id, file_dir, file_name, file_size, file_modified_at,
		discovered_at, last_seen_at, media_type, file_extension) VALUES (1, '/card', 'a.jpg', 1, 'm', 'd', 's', 'IMAGE', '.jpg');
		INSERT INTO file_metadata (file_hash, file_id) VALUES ('md5:aa', 1)`); err != nil {
		t.Fatal(err)
	}
	if n, err := Run(ctx, db); err != nil || n != len(schemas)-7 {
		t.Fatalf("Run = %d, %v, want every version from 8 on", n, err)
	}
	var files, out int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM file_registry r JOIN file_metadata m ON m.file_id = r.id),
		(SELECT count(*) FROM left_out) + (SELECT count(*) FROM left_out_companions)`).Scan(&files, &out); err != nil || files != 1 || out != 0 {
		t.Errorf("after the upgrade: %d files, %d left out (%v), want 1 and 0", files, out, err)
	}

	swapSchemas(t, schemas[:7])
	if _, err := Run(ctx, db); !errors.Is(err, ErrNewerSchema) {
		t.Errorf("the release before opens it: %v, want ErrNewerSchema", err)
	}
}

// A library that leaves files out already keeps its list and what goes with it,
// no photo tied to another yet.
func TestLibraryUpgradesToWholeShots(t *testing.T) {
	ctx := context.Background()
	db := openAtVersion(t, 8)
	if _, err := db.Exec(`INSERT INTO file_registry (id, file_dir, file_name, file_size, file_modified_at,
		discovered_at, last_seen_at, media_type, file_extension) VALUES (1, '/card', 'a.mov', 1, 'm', 'd', 's', 'VIDEO', '.mov');
		INSERT INTO left_out (file_hash, label, added_at) VALUES ('md5:aa', 'Blurry', 'd');
		INSERT INTO left_out_companions (file_id) VALUES (1)`); err != nil {
		t.Fatal(err)
	}
	if n, err := Run(ctx, db); err != nil || n != len(schemas)-8 {
		t.Fatalf("Run = %d, %v, want every version from 9 on", n, err)
	}
	var listed, tied, companions, asIs int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM left_out WHERE label = 'Blurry'), (SELECT count(shot) FROM left_out),
		(SELECT count(*) FROM left_out_companions), (SELECT count(*) FROM left_out_as_is)`).Scan(&listed, &tied, &companions, &asIs); err != nil ||
		listed != 1 || tied != 0 || companions != 1 || asIs != 0 {
		t.Errorf("after the upgrade: %d listed, %d tied, %d companions, %d as is (%v); want 1, 0, 1 and 0", listed, tied, companions, asIs, err)
	}

	swapSchemas(t, schemas[:8])
	if _, err := Run(ctx, db); !errors.Is(err, ErrNewerSchema) {
		t.Errorf("the version before opens it: %v, want ErrNewerSchema", err)
	}
}

// A library read before Live Photo ids were asked for keeps what it read, and
// says that no file was asked, which is not the same as having none.
func TestLibraryUpgradesToLivePhotoIDs(t *testing.T) {
	ctx := context.Background()
	db := openAtVersion(t, 9)
	if _, err := db.Exec(`INSERT INTO file_registry (id, file_dir, file_name, file_size, file_modified_at,
		discovered_at, last_seen_at, media_type, file_extension) VALUES (1, '/card', 'a.mov', 1, 'm', 'd', 's', 'VIDEO', '.mov');
		INSERT INTO file_metadata (file_hash, file_id, exif_creation_date) VALUES ('md5:aa', 1, 'c')`); err != nil {
		t.Fatal(err)
	}
	if n, err := Run(ctx, db); err != nil || n != len(schemas)-9 {
		t.Fatalf("Run = %d, %v, want every version from 10 on", n, err)
	}
	var kept int
	if err := db.Get(&kept, `SELECT count(*) FROM file_metadata WHERE file_hash = 'md5:aa' AND exif_creation_date = 'c' AND live_photo_id IS NULL`); err != nil || kept != 1 {
		t.Errorf("after the upgrade %d files as they were with no id asked for (%v), want 1", kept, err)
	}

	swapSchemas(t, schemas[:9])
	if _, err := Run(ctx, db); !errors.Is(err, ErrNewerSchema) {
		t.Errorf("the version before opens it: %v, want ErrNewerSchema", err)
	}
}

// A plan made before keeps every entry, none of them tied to a photo of another
// folder until the next plan.
func TestLibraryUpgradesToFilesWithAPhotoElsewhere(t *testing.T) {
	ctx := context.Background()
	db := openAtVersion(t, 10)
	if _, err := db.Exec(`INSERT INTO file_registry (id, file_dir, file_name, file_size, file_modified_at,
		discovered_at, last_seen_at, media_type, file_extension) VALUES (1, '/card', 'a.mov', 1, 'm', 'd', 's', 'VIDEO', '.mov');
		INSERT INTO folder_nodes (id, name, level) VALUES (1, '2024', 'year');
		INSERT INTO virtual_fs_entries (file_id, source_path, node_id, target_path) VALUES (1, '/card/a.mov', 1, '2024/a.mov')`); err != nil {
		t.Fatal(err)
	}
	if n, err := Run(ctx, db); err != nil || n != len(schemas)-10 {
		t.Fatalf("Run = %d, %v, want every version from 11 on", n, err)
	}
	var kept int
	if err := db.Get(&kept, `SELECT count(*) FROM virtual_fs_entries WHERE target_path = '2024/a.mov' AND with_photo IS NULL`); err != nil || kept != 1 {
		t.Errorf("after the upgrade %d entries as they were (%v), want 1", kept, err)
	}

	swapSchemas(t, schemas[:10])
	if _, err := Run(ctx, db); !errors.Is(err, ErrNewerSchema) {
		t.Errorf("the version before opens it: %v, want ErrNewerSchema", err)
	}
}
