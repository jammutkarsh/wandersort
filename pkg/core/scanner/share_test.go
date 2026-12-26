package scanner

import (
	"context"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jammutkarsh/wandersort/pkg/db/dbtest"
)

// shareTree is a folder on a drive with a network share, which has no id,
// mounted at "share" inside it. Its own folders are named "share-…".
type shareTree struct {
	t      *testing.T
	sc     *Scanner
	root   string
	drive  string // the id of the drive root is on
	online bool
}

func newShareTree(t *testing.T) *shareTree {
	t.Helper()
	sc, _ := newDBScanner(t)
	tree := &shareTree{t: t, sc: sc, root: t.TempDir(), drive: "the-drive", online: true}
	sc.device = func(info fs.FileInfo) (uint64, bool) {
		if tree.online && strings.HasPrefix(info.Name(), "share") {
			return 2, true
		}
		return 1, true
	}
	sc.volumeOf = func(p string) string {
		if tree.online && filepath.Base(p) == "share" {
			return ""
		}
		return tree.drive
	}
	sc.provenVolumeOf = sc.volumeOf
	return tree
}

// scan scans the root and returns the id of each file still recorded, by path.
func (s *shareTree) scan() map[string]int64 {
	s.t.Helper()
	if _, err := s.sc.Run(context.Background(), []string{s.root}, false, stored(s.t, s.sc)); err != nil {
		s.t.Fatal(err)
	}
	var rows []struct {
		ID   int64  `db:"id"`
		Path string `db:"path"`
	}
	if err := s.sc.db.SQL.Select(&rows, `SELECT id, file_dir || '/' || file_name AS path FROM file_registry`); err != nil {
		s.t.Fatal(err)
	}
	root, err := s.sc.path.RealPath(s.root)
	if err != nil {
		s.t.Fatal(err)
	}
	files := map[string]int64{}
	for _, r := range rows {
		rel, err := filepath.Rel(root, filepath.FromSlash(r.Path))
		if err != nil {
			s.t.Fatal(err)
		}
		if _, double := files[filepath.ToSlash(rel)]; double {
			s.t.Errorf("%s is recorded twice", rel)
		}
		files[filepath.ToSlash(rel)] = r.ID
	}
	return files
}

func (s *shareTree) remove(rel string) {
	s.t.Helper()
	if err := os.RemoveAll(filepath.Join(s.root, rel)); err != nil {
		s.t.Fatal(err)
	}
}

func names(files map[string]int64) []string { return slices.Sorted(maps.Keys(files)) }

// A share that is offline while the folder around it is scanned was not looked
// at, so its files stay recorded, as they were, for when it is back.
func TestRunKeepsTheFilesOfAShareThatIsOffline(t *testing.T) {
	for name, leave := range map[string]func(*shareTree){ // what is left at its mount folder
		"its mount folder empty": func(s *shareTree) {
			if err := os.Mkdir(filepath.Join(s.root, "share"), 0o755); err != nil {
				s.t.Fatal(err)
			}
		},
		"its mount folder gone":               func(*shareTree) {},
		"a photo of the drive's own under it": func(s *shareTree) { writeFiles(s.t, s.root, "share/own.jpg") },
	} {
		t.Run(name, func(t *testing.T) {
			s := newShareTree(t)
			files := []string{"here.jpg", "share/a.jpg", "share/share-trip/b.jpg"}
			writeFiles(t, s.root, files...)
			before := s.scan()

			mounted, away := filepath.Join(s.root, "share"), filepath.Join(t.TempDir(), "share")
			if err := os.Rename(mounted, away); err != nil {
				t.Fatal(err)
			}
			leave(s)
			s.online = false
			offline := s.scan()
			for _, f := range files {
				if offline[f] != before[f] {
					t.Errorf("offline: %s has record %d, want %d kept", f, offline[f], before[f])
				}
			}

			s.remove("share")
			if err := os.Rename(away, mounted); err != nil {
				t.Fatal(err)
			}
			s.online = true
			if back := s.scan(); !maps.Equal(back, before) {
				t.Errorf("back online: %v, want the same records %v", back, before)
			}
			s.remove("share/a.jpg")
			if got, want := names(s.scan()), []string{"here.jpg", "share/share-trip/b.jpg"}; !slices.Equal(got, want) {
				t.Errorf("a photo deleted from the share: %v, want %v", got, want)
			}
		})
	}
}

// Files recorded before their drive's id could be read are the drive's when
// one of their folder is seen on it now: that one gets a new record, and what
// was deleted beside it goes. Nothing tells a folder that is gone whole from
// a share that is offline, so it stays.
func TestRunSweepsRecordsOlderThanTheDrivesID(t *testing.T) {
	s := newShareTree(t)
	s.drive = ""
	writeFiles(t, s.root, "a.jpg", "deleted.jpg", "trip/b.jpg")
	before := s.scan()
	s.drive = "the-drive"
	s.remove("deleted.jpg")
	s.remove("trip")
	after := s.scan()
	if got, want := names(after), []string{"a.jpg", "trip/b.jpg"}; !slices.Equal(got, want) {
		t.Errorf("recorded %v, want %v", got, want)
	}
	if after["a.jpg"] == before["a.jpg"] {
		t.Error("a.jpg kept its record without the drive's id")
	}
}

// Only what this scan saw tells whose folder it was. A scan stopped before its
// sweep can leave a share's file and the drive's own of that name, seen earlier
// under the mount folder, both recorded.
func TestSweepTakesNoOlderScanForProof(t *testing.T) {
	sc, d := newDBScanner(t)
	dbtest.SeedFile(t, d, 1, "/r/share", "a.jpg", 10)
	dbtest.SeedFile(t, d, 2, "/r/share", "b.jpg", 10)
	dbtest.SeedFile(t, d, 3, "/r", "c.jpg", 10)
	if _, err := d.SQL.Exec(`UPDATE file_registry SET volume_uuid = 'the-drive', file_name = 'a.jpg', file_dir = '/r/share' WHERE id = 3`); err != nil {
		t.Fatal(err)
	}
	if err := sc.sweep(context.Background(), 1, sweptRoot{root: "/r", volume: "the-drive", seen: 1}, walkGaps{}); err != nil {
		t.Fatal(err)
	}
	var left []int64
	if err := d.SQL.Select(&left, `SELECT id FROM file_registry ORDER BY id`); err != nil {
		t.Fatal(err)
	}
	if want := []int64{1, 2}; !slices.Equal(left, want) {
		t.Errorf("records left = %v, want the share's %v", left, want)
	}
}

// A folder on a share itself has no id on either side: what is missing from
// it was deleted.
func TestRunSweepsAFolderOnAShare(t *testing.T) {
	s := newShareTree(t)
	s.drive = ""
	writeFiles(t, s.root, "a.jpg", "deleted.jpg", "trip/b.jpg")
	s.scan()
	s.remove("deleted.jpg")
	s.remove("trip")
	if got, want := names(s.scan()), []string{"a.jpg"}; !slices.Equal(got, want) {
		t.Errorf("recorded %v, want %v", got, want)
	}
}
