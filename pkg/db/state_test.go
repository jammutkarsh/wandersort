package db_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/jammutkarsh/wandersort/pkg/db"
	"github.com/jammutkarsh/wandersort/pkg/db/dbtest"
)

// Forget takes more ids than SQLite binds in one statement.
func TestForgetBeyondTheVariableLimit(t *testing.T) {
	ctx := context.Background()
	d := dbtest.New(t)
	const n = 40_000
	if _, err := d.SQL.ExecContext(ctx, `
		WITH RECURSIVE ids(id) AS (SELECT 1 UNION ALL SELECT id + 1 FROM ids WHERE id < ?)
		INSERT INTO file_registry (id, file_dir, file_name, file_size, file_modified_at,
			file_extension, media_type, discovered_at, last_seen_at)
		SELECT id, '/src', 'f' || id || '.jpg', 1, '2024-01-01T00:00:00.000000000', '.jpg', 'IMAGE',
			'2024-01-01T00:00:00.000000000', '2024-01-01T00:00:00.000000000' FROM ids`, n); err != nil {
		t.Fatal(err)
	}
	ids := make([]int64, n)
	for i := range ids {
		ids[i] = int64(i + 1)
	}

	if err := d.Forget(ctx, ids); err != nil {
		t.Fatal(err)
	}

	var left int
	if err := d.SQL.GetContext(ctx, &left, `SELECT count(*) FROM file_registry`); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("%d rows left, want 0", left)
	}
}

// A file is changed by its size, or by its modification time moving both as an
// instant and as wall clock. A time zone change moves only one: the wall clock
// on APFS/NTFS, the instant on FAT/exFAT (which store wall clock).
func TestForgetChanged(t *testing.T) {
	home := time.FixedZone("home", 5*3600)
	away := time.FixedZone("away", -3*3600)
	stored := time.Date(2024, 6, 1, 10, 0, 1, 123_456_789, home)
	tests := []struct {
		name    string
		size    int64
		mod     time.Time
		force   bool
		forgets bool
	}{
		{"unchanged", 5, stored, false, false},
		{"zone change, instant kept (APFS)", 5, stored.In(away), false, false},
		{"zone change, wall clock kept (FAT)", 5, time.Date(2024, 6, 1, 10, 0, 1, 123_456_789, away), false, false},
		{"same size, time cut to a whole second", 5, stored.Truncate(time.Second), false, true},
		{"same size, time cut to 10 ms", 5, stored.Truncate(10 * time.Millisecond), false, true},
		{"edited", 5, stored.Add(time.Hour), false, true},
		{"resized", 6, stored, false, true},
		{"forced", 5, stored, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			d := dbtest.New(t)
			if _, err := d.SQL.ExecContext(ctx, `
				INSERT INTO file_registry (file_dir, file_name, file_size, file_modified_at, file_mtime_ns,
					file_extension, discovered_at, last_seen_at)
				VALUES ('/src', 'a.jpg', 5, ?, ?, '.jpg', '', '')`,
				db.FormatTime(stored), stored.UnixNano()); err != nil {
				t.Fatal(err)
			}
			if err := d.Writer.WriteSync(ctx, func(ctx context.Context, tx *sqlx.Tx) error {
				return db.ForgetChanged(ctx, tx, "", "/src", "a.jpg", tt.size, tt.mod, tt.force)
			}); err != nil {
				t.Fatal(err)
			}
			var left int
			if err := d.SQL.GetContext(ctx, &left, `SELECT count(*) FROM file_registry`); err != nil {
				t.Fatal(err)
			}
			if forgot := left == 0; forgot != tt.forgets {
				t.Errorf("forgot = %v, want %v", forgot, tt.forgets)
			}
		})
	}
}

// A copy has its source's time on record, so on a drive with coarser times it is
// the same file with what is left of that time, and no other.
func TestSameCopy(t *testing.T) {
	home := time.FixedZone("home", 5*3600)
	away := time.FixedZone("away", -3*3600)
	stored := time.Date(2024, 6, 1, 10, 0, 1, 123_456_789, home)
	for _, tt := range []struct {
		name string
		size int64
		mod  time.Time
		want bool
	}{
		{"as recorded", 5, stored, true},
		{"zone change, wall clock kept", 5, time.Date(2024, 6, 1, 10, 0, 1, 123_456_789, away), true},
		{"on exFAT (10 ms)", 5, stored.Truncate(10 * time.Millisecond), true},
		{"on exFAT, rounded up", 5, stored.Truncate(10 * time.Millisecond).Add(10 * time.Millisecond), true},
		{"on HFS+ (1 s)", 5, stored.Truncate(time.Second), true},
		{"on FAT (2 s), then a zone change", 5, stored.Truncate(2 * time.Second).Add(8 * time.Hour).In(away), true},
		{"a little later, to the nanosecond", 5, stored.Add(time.Millisecond), false},
		{"another time on exFAT", 5, stored.Truncate(10 * time.Millisecond).Add(-10 * time.Millisecond), false},
		{"later on exFAT", 5, stored.Truncate(10 * time.Millisecond).Add(20 * time.Millisecond), false},
		{"a second later", 5, stored.Truncate(time.Second).Add(2 * time.Second), false},
		{"resized", 6, stored.Truncate(time.Second), false},
	} {
		if got := db.SameCopy(5, stored.UnixNano(), db.FormatTime(stored), tt.size, tt.mod); got != tt.want {
			t.Errorf("%s: SameCopy = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// PendingTransfer looks up the files asked about: a list of every unplaced file,
// made for each query, costs more than the query on a large library.
func TestPendingTransferListsNoFiles(t *testing.T) {
	d := dbtest.New(t)
	var steps []struct {
		ID, Parent, NotUsed int
		Detail              string
	}
	if err := d.SQL.Select(&steps, `EXPLAIN QUERY PLAN SELECT file_id FROM virtual_fs_entries
		WHERE node_id = 1 AND `+db.PendingTransfer("file_id")); err != nil {
		t.Fatal(err)
	}
	if len(steps) == 0 {
		t.Fatal("no query plan")
	}
	for _, s := range steps {
		if strings.HasPrefix(s.Detail, "SCAN file_registry") {
			t.Errorf("reads more files than asked about: %s", s.Detail)
		}
	}
}
