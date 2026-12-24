package scanner

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/jammutkarsh/wandersort/pkg/db/dbtest"
)

// A folder whose every photo was deleted is told from an unmounted drive's
// mount folder by its drive: the one that held them is there, so they leave the
// plan. A drive that isn't there, or can't be told, keeps them planned.
func TestRunForgetsTheLastPhotosDeletedFromAFolder(t *testing.T) {
	const drive = "the-drive"
	for _, tc := range []struct {
		name          string
		scanned       string // the drive the first scan recorded
		before, after string // the drive at the folder as the next scan starts, and the one proven there once it has walked
		kept          bool
	}{
		{"the same drive", drive, drive, drive, false},
		{"an empty mount folder on the computer's own disk", drive, "the-computer", "the-computer", true},
		{"another drive at that path", drive, "another-drive", "another-drive", true},
		{"a drive that can't be told now", drive, "", "", true},
		{"a drive the first scan didn't know", "", drive, drive, true},
		{"a drive never known, as a network share", "", "", "", true},
		{"a drive unplugged as the scan started", drive, drive, "the-computer", true},
		{"a card whose id may be its reader's", drive, drive, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			sc, d := newDBScanner(t)
			root := t.TempDir()
			writeFiles(t, root, "photo.jpg", "trip/photo2.jpg")
			sc.volumeOf = func(string) string { return tc.scanned }
			if _, err := sc.Run(ctx, []string{root}, false, stored(t, sc)); err != nil {
				t.Fatal(err)
			}
			for name, row := range registryByName(t, d) {
				dbtest.SeedEntry(t, d, row.ID, "/src/"+name, "2024/"+name)
			}
			for _, p := range []string{"photo.jpg", "trip"} {
				if err := os.RemoveAll(filepath.Join(root, p)); err != nil {
					t.Fatal(err)
				}
			}
			sc.volumeOf = func(string) string { return tc.before }
			sc.provenVolumeOf = func(string) string { return tc.after }
			if _, err := sc.Run(ctx, []string{root}, false, stored(t, sc)); err != nil {
				t.Fatal(err)
			}
			want := 0
			if tc.kept {
				want = 2
			}
			var planned int
			if err := d.SQL.Get(&planned, `SELECT COUNT(*) FROM virtual_fs_entries`); err != nil {
				t.Fatal(err)
			}
			if planned != want {
				t.Errorf("%d photos planned, want %d", planned, want)
			}
		})
	}
}
