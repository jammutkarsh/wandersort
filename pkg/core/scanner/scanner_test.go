package scanner

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/db"
	"github.com/jammutkarsh/wandersort/pkg/db/dbtest"
	"github.com/jammutkarsh/wandersort/pkg/logger"
	"github.com/jammutkarsh/wandersort/pkg/path"
	"github.com/jammutkarsh/wandersort/pkg/volume"
	"golang.org/x/text/unicode/norm"
)

// ---------------------------------------------------------------------------
// walkRoot — integration test with a real temp directory tree
// ---------------------------------------------------------------------------

// createTestTree builds a directory tree under t.TempDir() and returns the root
//
//	root/
//	  photos/
//	    IMG_001.jpg      (1 KB)
//	    IMG_002.heic     (2 KB)
//	    IMG_002.aae      (128 B)
//	    raw/
//	      _MG_100.cr2    (4 KB)
//	  videos/
//	    clip.mp4         (8 KB)
//	  junk/
//	    readme.txt
//	    .DS_Store
//	  .git/
//	    HEAD
func createTestTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()

	dirs := []string{
		"photos", "photos/raw", "videos", "junk", ".git",
	}
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	files := map[string]int{
		"photos/IMG_001.jpg":     1024,
		"photos/IMG_002.heic":    2048,
		"photos/IMG_002.aae":     128,
		"photos/raw/_MG_100.cr2": 4096,
		"videos/clip.mp4":        8192,
		"junk/readme.txt":        64,
		"junk/.DS_Store":         32,
		".git/HEAD":              23,
	}
	for name, size := range files {
		p := filepath.Join(root, name)
		if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	return root
}

// newTestScanner constructs a Scanner with a noop logger for testing
func newTestScanner(t *testing.T) *Scanner {
	t.Helper()
	return &Scanner{
		classifier:     classifier.NewFileClassifier(),
		log:            logger.NewNoopLogger(),
		path:           &path.Resolver{HomeDir: "/tmp"},
		volumeOf:       volume.ForPath,
		provenVolumeOf: volume.Proven,
		device:         volume.Device,
	}
}

func TestScanner(t *testing.T) {
	tests := []struct {
		name string
		fn   func(t *testing.T)
	}{
		{"WalkRoot_DiscoverySmokeTest", func(t *testing.T) {
			root := createTestTree(t)
			sc := newTestScanner(t)
			filesChan := make(chan FileDiscovery, 200)
			_, err := sc.walkRoot(context.Background(), root, "", config.Settings{}, filesChan, new(atomic.Int64))
			close(filesChan)
			if err != nil {
				t.Fatalf("walkRoot: %v", err)
			}

			// Collect discoveries
			var discoveries []FileDiscovery
			for d := range filesChan {
				discoveries = append(discoveries, d)
			}

			// Expected: IMG_001.jpg, IMG_002.heic, IMG_002.aae, _MG_100.cr2, clip.mp4
			// NOT expected: readme.txt (unsupported), .DS_Store (ignored), .git/HEAD (ignored dir)
			if len(discoveries) != 5 {
				names := make([]string, len(discoveries))
				for i, d := range discoveries {
					names[i] = d.Name
				}
				t.Fatalf("expected 5 discoveries, got %d: %v", len(discoveries), names)
			}
		}},
		{"WalkRoot_SkipsLinkedFiles", func(t *testing.T) {
			root := t.TempDir()
			elsewhere := t.TempDir()
			if err := os.WriteFile(filepath.Join(elsewhere, "real.jpg"), []byte("photo"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "own.jpg"), []byte("photo"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(elsewhere, "real.jpg"), filepath.Join(root, "link.jpg")); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			sc := newTestScanner(t)
			filesChan := make(chan FileDiscovery, 10)
			if _, err := sc.walkRoot(context.Background(), root, "", config.Settings{}, filesChan, new(atomic.Int64)); err != nil {
				t.Fatalf("walkRoot: %v", err)
			}
			close(filesChan)
			var names []string
			for d := range filesChan {
				names = append(names, d.Name)
			}
			if len(names) != 1 || names[0] != "own.jpg" {
				t.Errorf("discovered %v, want only own.jpg (the link skipped)", names)
			}
		}},
		{"WalkRoot_ContextCancellation", func(t *testing.T) {
			root := createTestTree(t)
			sc := newTestScanner(t)

			ctx, cancel := context.WithCancel(context.Background())
			cancel() // cancel immediately

			filesChan := make(chan FileDiscovery, 200)
			_, err := sc.walkRoot(ctx, root, "", config.Settings{}, filesChan, new(atomic.Int64))
			close(filesChan)

			if err == nil {
				t.Error("walkRoot should return an error when context is cancelled")
			}
		}},
		// ---------------------------------------------------------------------------
		// Concurrent walkRoot — multiple goroutines walking same tree
		// ---------------------------------------------------------------------------
		{"WalkRoot_ConcurrentWalkers", func(t *testing.T) {
			root := createTestTree(t)
			sc := newTestScanner(t)

			const walkers = 4
			filesChan := make(chan FileDiscovery, 1000)

			var wg sync.WaitGroup
			for range walkers {
				wg.Go(func() {
					_, _ = sc.walkRoot(context.Background(), root, "", config.Settings{}, filesChan, new(atomic.Int64))
				})
			}

			go func() {
				wg.Wait()
				close(filesChan)
			}()

			var total int
			for range filesChan {
				total++
			}

			// Each walker discovers the same 5 files
			expected := 5 * walkers
			if total != expected {
				t.Errorf("total discoveries = %d, want %d", total, expected)
			}
		}},
		// A re-scan whose upsert is lost must not sweep: the lost row's stamp
		// is old, so the sweep would delete a file that is still there
		{"RunKeepsRowsWhenAnUpsertIsLost", func(t *testing.T) {
			ctx := context.Background()
			sc, d := newDBScanner(t)
			root := t.TempDir()
			for _, name := range []string{"kept.jpg", "lost.jpg"} {
				if err := os.WriteFile(filepath.Join(root, name), []byte(name), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := sc.Run(ctx, []string{root}, false, stored(t, sc)); err != nil {
				t.Fatalf("first scan: %v", err)
			}
			rows := registryByName(t, d)
			dbtest.SeedHash(t, d, rows["lost.jpg"].ID, "hash-lost")

			if _, err := d.SQL.ExecContext(ctx, `
				CREATE TRIGGER lose_upsert BEFORE UPDATE ON file_registry
				WHEN NEW.file_name = 'lost.jpg'
				BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
				t.Fatal(err)
			}
			if _, err := sc.Run(ctx, []string{root}, false, stored(t, sc)); err == nil {
				t.Fatal("re-scan with a lost upsert returned nil, want an error")
			}
			if got, ok := registryByName(t, d)["lost.jpg"]; !ok || !got.Read {
				t.Errorf("lost.jpg = %+v (present %v), want its row and metadata kept", got, ok)
			}
		}},
		{"RunRescan", func(t *testing.T) {
			ctx := context.Background()
			sc, d := newDBScanner(t)
			root := t.TempDir()

			for name, content := range map[string]string{
				"keep.jpg":   "unchanged bytes",
				"modify.jpg": "original bytes",
				"delete.jpg": "doomed bytes",
			} {
				if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			if _, err := sc.Run(ctx, []string{root}, false, stored(t, sc)); err != nil {
				t.Fatalf("first scan: %v", err)
			}
			d.Writer.Flush()

			rows := registryByName(t, d)
			if len(rows) != 3 {
				t.Fatalf("first scan indexed %d files, want 3", len(rows))
			}

			// Simulate a completed pipeline: every file read, planned and
			// carrying a failed-transfer row, so a replaced row's cascade shows
			for _, name := range []string{"keep.jpg", "modify.jpg", "delete.jpg"} {
				dbtest.SeedHash(t, d, rows[name].ID, "hash-"+name)
				dbtest.SeedEntry(t, d, rows[name].ID, "/src/"+name, "plan/"+name)
				dbtest.SeedTransferError(t, d, rows[name].ID, "boom")
			}
			modifyID := rows["modify.jpg"].ID

			// Mutate the tree: touch one file, remove one, add one
			if err := os.WriteFile(filepath.Join(root, "modify.jpg"), []byte("changed bytes, new size"), 0o644); err != nil {
				t.Fatal(err)
			}
			past := time.Now().Add(-time.Hour)
			if err := os.Chtimes(filepath.Join(root, "modify.jpg"), past, past); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(root, "delete.jpg")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "new.jpg"), []byte("fresh bytes"), 0o644); err != nil {
				t.Fatal(err)
			}

			if _, err := sc.Run(ctx, []string{root}, false, stored(t, sc)); err != nil {
				t.Fatalf("re-scan: %v", err)
			}
			d.Writer.Flush()

			rows = registryByName(t, d)
			if len(rows) != 3 {
				t.Fatalf("re-scan left %d rows, want 3 (keep, modify, new; delete hard-deleted)", len(rows))
			}
			if !rows["keep.jpg"].Read || rows["keep.jpg"].Errors != 1 {
				t.Errorf("unchanged file = %+v, want its metadata and error rows kept", rows["keep.jpg"])
			}
			// a changed file is a new file: new id, and nothing of the old one
			if got := rows["modify.jpg"]; got.ID == modifyID || got.Read || got.Errors != 0 || got.Planned {
				t.Errorf("modified file = %+v (old id %d), want a fresh unread, unplanned row", got, modifyID)
			}
			if got := rows["new.jpg"]; got.Read || got.Errors != 0 {
				t.Errorf("added file = %+v, want unread", got)
			}
			if _, ok := rows["delete.jpg"]; ok {
				t.Error("vanished file was not hard-deleted by the sweep")
			}
			var metaCount int
			if err := d.SQL.Get(&metaCount, `SELECT COUNT(*) FROM file_metadata WHERE file_sha256 = 'hash-delete.jpg'`); err != nil {
				t.Fatal(err)
			}
			if metaCount != 0 {
				t.Error("vanished file's metadata row survived the sweep")
			}

			// A reappearing file is a fresh row, not a resurrection — its old
			// row (and metadata) were already gone
			if err := os.WriteFile(filepath.Join(root, "delete.jpg"), []byte("doomed bytes"), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := sc.Run(ctx, []string{root}, false, stored(t, sc)); err != nil {
				t.Fatalf("resurrect scan: %v", err)
			}
			d.Writer.Flush()
			rows = registryByName(t, d)
			if got := rows["delete.jpg"]; got.Read || got.Errors != 0 {
				t.Errorf("reappeared file = %+v, want unread", got)
			}
		}},
		// TestRunForceRescan: an unchanged file (same size/mtime) normally keeps
		// its metadata; force=true replaces its row anyway, so a later
		// metadata phase reads it again instead of skipping it
		{"RunForceRescan", func(t *testing.T) {
			ctx := context.Background()
			sc, d := newDBScanner(t)
			root := t.TempDir()

			if err := os.WriteFile(filepath.Join(root, "keep.jpg"), []byte("unchanged bytes"), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := sc.Run(ctx, []string{root}, false, stored(t, sc)); err != nil {
				t.Fatalf("first scan: %v", err)
			}
			d.Writer.Flush()

			rows := registryByName(t, d)
			dbtest.SeedHash(t, d, rows["keep.jpg"].ID, "hash-keep")

			// Nothing on disk changes between scans
			if _, err := sc.Run(ctx, []string{root}, true, stored(t, sc)); err != nil {
				t.Fatalf("forced re-scan: %v", err)
			}
			d.Writer.Flush()

			rows = registryByName(t, d)
			if rows["keep.jpg"].Read {
				t.Error("forced re-scan kept the file's metadata, want it read again")
			}
		}},
		// RunRescanPreservesNFDName guards against forcing a disk-given name
		// to NFC on write, which folds it the same wrong way on
		// every scan, so the rescan itself never marks it vanished — what
		// actually broke was opening the stored NFC spelling against the
		// real NFD-named file on Linux, where lookup is byte-exact. Kept
		// unfolded, the name matches on disk (and here, byte for byte on
		// rescan) instead of just failing to open later.
		{"RunRescanPreservesNFDName", func(t *testing.T) {
			ctx := context.Background()
			sc, d := newDBScanner(t)
			root := t.TempDir()

			nfdName := norm.NFD.String("Café.jpg")
			if err := os.WriteFile(filepath.Join(root, nfdName), []byte("bytes"), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := sc.Run(ctx, []string{root}, false, stored(t, sc)); err != nil {
				t.Fatalf("first scan: %v", err)
			}
			d.Writer.Flush()
			if _, err := sc.Run(ctx, []string{root}, false, stored(t, sc)); err != nil {
				t.Fatalf("second scan: %v", err)
			}
			d.Writer.Flush()

			var rows []struct {
				FileName string `db:"file_name"`
			}
			if err := d.SQL.Select(&rows, `SELECT file_name FROM file_registry`); err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 {
				t.Fatalf("got %d rows after two scans, want 1 (unchanged NFD-named file marked vanished on rescan): %+v", len(rows), rows)
			}
			if rows[0].FileName != nfdName {
				t.Errorf("file_name = %q, want unchanged %q (no NFC folding)", rows[0].FileName, nfdName)
			}
		}},
		// TestSweepFilesystemRoot: sweeping the filesystem root itself must still
		// cover every stored file_dir — the naive prefix range ["//", "/0") contains
		// no path at all, so an unswept "/" scan would silently keep ghosts alive
		{"SweepFilesystemRoot", func(t *testing.T) {
			ctx := context.Background()
			sc, d := newDBScanner(t)

			// SeedFile leaves last_seen_scan at 0, older than scan 1
			dbtest.SeedFile(t, d, 1, "/photos/trips", "gone.jpg", 10)
			dbtest.SeedFile(t, d, 2, "/", "root.jpg", 10)

			if err := sc.sweep(ctx, 1, sweptRoot{root: "/", seen: 1}, walkGaps{}); err != nil {
				t.Fatalf("sweep: %v", err)
			}

			rows := registryByName(t, d)
			for _, name := range []string{"gone.jpg", "root.jpg"} {
				if _, ok := rows[name]; ok {
					t.Errorf("%s not swept under filesystem root", name)
				}
			}
		}},
		{"RunFailedRootDoesNotSweep", func(t *testing.T) {
			ctx := context.Background()
			sc, d := newDBScanner(t)
			root := t.TempDir()

			if err := os.WriteFile(filepath.Join(root, "photo.jpg"), []byte("bytes"), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := sc.Run(ctx, []string{root}, false, stored(t, sc)); err != nil {
				t.Fatalf("first scan: %v", err)
			}
			d.Writer.Flush()
			seenAfterFirst := registryByName(t, d)["photo.jpg"].LastSeenAt

			// Unplugged-drive scenario: the root vanishes entirely. The scan must fail
			// and the index must survive untouched
			if err := os.RemoveAll(root); err != nil {
				t.Fatal(err)
			}
			if _, err := sc.Run(ctx, []string{root}, false, stored(t, sc)); err == nil {
				t.Fatal("scan of a missing root should fail")
			}
			d.Writer.Flush()

			rows := registryByName(t, d)
			if len(rows) != 1 {
				t.Fatalf("missing root swept the index: %d rows left, want 1", len(rows))
			}
			if _, ok := rows["photo.jpg"]; !ok {
				t.Error("missing root deleted a file it never scanned")
			}
			if rows["photo.jpg"].LastSeenAt != seenAfterFirst {
				t.Errorf("surviving row's last_seen_at changed to %s, want unchanged %s", rows["photo.jpg"].LastSeenAt, seenAfterFirst)
			}
		}},
		// TestRunPartialRootFailureSweepsOnlyCleanRoots: with two disjoint roots where
		// one vanishes (unplugged drive), the surviving root still sweeps its own
		// vanished files, the dead root's index stays untouched, and the scan fails
		{"RunPartialRootFailureSweepsOnlyCleanRoots", func(t *testing.T) {
			ctx := context.Background()
			sc, d := newDBScanner(t)
			rootA, rootB := t.TempDir(), t.TempDir()

			for path, content := range map[string]string{
				filepath.Join(rootA, "keep.jpg"):  "kept bytes",
				filepath.Join(rootA, "gone.jpg"):  "doomed bytes",
				filepath.Join(rootB, "photo.jpg"): "drive bytes",
			} {
				if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := sc.Run(ctx, []string{rootA, rootB}, false, stored(t, sc)); err != nil {
				t.Fatalf("first scan: %v", err)
			}
			d.Writer.Flush()
			seenAfterFirst := registryByName(t, d)["photo.jpg"].LastSeenAt

			if err := os.Remove(filepath.Join(rootA, "gone.jpg")); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(rootB); err != nil {
				t.Fatal(err)
			}
			if _, err := sc.Run(ctx, []string{rootA, rootB}, false, stored(t, sc)); err == nil {
				t.Fatal("scan with a missing root should fail")
			}
			d.Writer.Flush()

			rows := registryByName(t, d)
			if _, ok := rows["gone.jpg"]; ok {
				t.Error("clean root's vanished file was not swept")
			}
			if _, ok := rows["keep.jpg"]; !ok {
				t.Error("clean root's live file was swept")
			}
			if _, ok := rows["photo.jpg"]; !ok {
				t.Error("failed root's file was swept despite the walk never running")
			}
			if rows["photo.jpg"].LastSeenAt != seenAfterFirst {
				t.Errorf("failed root's row last_seen_at changed to %s, want unchanged %s", rows["photo.jpg"].LastSeenAt, seenAfterFirst)
			}
		}},
		// SweepKeepsWhatTheWalkCouldNotSee: a folder the walk could not list,
		// or a file it could not stat, was unseen — not gone — so its rows stay
		{"SweepKeepsWhatTheWalkCouldNotSee", func(t *testing.T) {
			ctx := context.Background()
			sc, d := newDBScanner(t)

			dbtest.SeedFile(t, d, 1, "/lib/locked", "a.jpg", 10)
			dbtest.SeedFile(t, d, 2, "/lib/locked/deeper", "b.jpg", 10)
			dbtest.SeedFile(t, d, 3, "/lib", "unstattable.jpg", 10)
			dbtest.SeedFile(t, d, 4, "/lib", "gone.jpg", 10)
			dbtest.SeedFile(t, d, 5, "/lib/locked-not", "gone.jpg", 10)

			gaps := walkGaps{
				dirs:  []string{"/lib/locked"},
				files: [][2]string{{"/lib", "unstattable.jpg"}},
			}
			if err := sc.sweep(ctx, 1, sweptRoot{root: "/lib", seen: 1}, gaps); err != nil {
				t.Fatalf("sweep: %v", err)
			}
			var left []int64
			if err := d.SQL.Select(&left, `SELECT id FROM file_registry ORDER BY id`); err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(left) != "[1 2 3]" {
				t.Errorf("rows left = %v, want [1 2 3] (unseen kept, vanished swept)", left)
			}
		}},
		// The sweep goes by scan number, never by clock: a row seen by this
		// scan survives however its time reads, and one it did not see goes
		{"SweepIgnoresTheClock", func(t *testing.T) {
			ctx := context.Background()
			sc, d := newDBScanner(t)
			dbtest.SeedFile(t, d, 1, "/lib", "seen.jpg", 10)
			dbtest.SeedFile(t, d, 2, "/lib", "unseen.jpg", 10)
			// seen by scan 7, but stamped as if the clock had stepped back a
			// year; unseen stamped far in the future
			if _, err := d.SQL.ExecContext(ctx, `UPDATE file_registry SET last_seen_scan = 7, last_seen_at = '2000-01-01T00:00:00.000000000Z' WHERE id = 1`); err != nil {
				t.Fatal(err)
			}
			if _, err := d.SQL.ExecContext(ctx, `UPDATE file_registry SET last_seen_scan = 6, last_seen_at = '2999-01-01T00:00:00.000000000Z' WHERE id = 2`); err != nil {
				t.Fatal(err)
			}
			if err := sc.sweep(ctx, 7, sweptRoot{root: "/lib", seen: 1}, walkGaps{}); err != nil {
				t.Fatal(err)
			}
			rows := registryByName(t, d)
			if _, ok := rows["seen.jpg"]; !ok {
				t.Error("a row this scan saw was swept")
			}
			if _, ok := rows["unseen.jpg"]; ok {
				t.Error("a row this scan did not see survived")
			}
		}},
		// Each scan takes a number past every stored one and stamps what it sees
		{"RunNumbersEachScan", func(t *testing.T) {
			ctx := context.Background()
			sc, d := newDBScanner(t)
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "photo.jpg"), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			var stamps []int64
			for range 2 {
				if _, err := sc.Run(ctx, []string{root}, false, stored(t, sc)); err != nil {
					t.Fatal(err)
				}
				d.Writer.Flush()
				var n int64
				if err := d.SQL.Get(&n, `SELECT last_seen_scan FROM file_registry`); err != nil {
					t.Fatal(err)
				}
				stamps = append(stamps, n)
			}
			if stamps[0] < 1 || stamps[1] <= stamps[0] {
				t.Errorf("scan numbers = %v, want increasing from 1", stamps)
			}
		}},
		// An unmounted drive's mount point walks clean and empty: the rows the
		// library holds under it are kept, not swept
		{"SweepKeepsRowsUnderAnEmptyRoot", func(t *testing.T) {
			ctx := context.Background()
			sc, d := newDBScanner(t)
			dbtest.SeedFile(t, d, 1, "/mnt/card/DCIM", "a.jpg", 10)
			if err := sc.sweep(ctx, 1, sweptRoot{root: "/mnt/card", seen: 0}, walkGaps{}); err != nil {
				t.Fatal(err)
			}
			if _, ok := registryByName(t, d)["a.jpg"]; !ok {
				t.Error("an empty walk swept the rows under its root")
			}
		}},
		// A drive mounted inside a root is its own drive: its files carry its
		// volume, unplugging it keeps their rows, and a file deleted from it
		// while mounted is forgotten. A sibling folder whose name starts the
		// same is not on it.
		{"DriveMountedInsideRootIsSweptOnItsOwn", func(t *testing.T) {
			ctx := context.Background()
			sc, d := newDBScanner(t)
			root := t.TempDir()
			// a mounted card is its own device; unplugged, its mount point is an
			// empty folder on the root's device
			mounted := true
			sc.device = func(info fs.FileInfo) (uint64, bool) {
				if mounted && info.Name() == "card" {
					return 2, true
				}
				return 1, true
			}
			sc.volumeOf = func(p string) string {
				if filepath.Base(p) == "card" {
					return "card-vol"
				}
				return "vol-" + filepath.Base(p)
			}
			write := func(rel string) {
				t.Helper()
				p := filepath.Join(root, rel)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(rel), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			scan := func() {
				t.Helper()
				if _, err := sc.Run(ctx, []string{root}, false, stored(t, sc)); err != nil {
					t.Fatal(err)
				}
			}
			for _, rel := range []string{"a.jpg", "card/b.jpg", "card/c.jpg", "card2/d.jpg"} {
				write(rel)
			}

			scan()
			var rows []struct {
				Name   string `db:"file_name"`
				Volume string `db:"volume_uuid"`
			}
			if err := d.SQL.Select(&rows, `SELECT file_name, volume_uuid FROM file_registry`); err != nil {
				t.Fatal(err)
			}
			volumes := map[string]string{}
			for _, r := range rows {
				volumes[r.Name] = r.Volume
			}
			if volumes["b.jpg"] != "card-vol" || volumes["c.jpg"] != "card-vol" {
				t.Errorf("files on the card = %v, want card-vol", volumes)
			}
			if volumes["a.jpg"] == "card-vol" || volumes["d.jpg"] != volumes["a.jpg"] {
				t.Errorf("files beside the card = %v, want the root's volume", volumes)
			}

			for _, rel := range []string{"card/b.jpg", "card/c.jpg"} {
				if err := os.Remove(filepath.Join(root, rel)); err != nil {
					t.Fatal(err)
				}
			}
			mounted = false
			scan()
			if _, ok := registryByName(t, d)["b.jpg"]; !ok {
				t.Fatal("unplugging the card forgot its files")
			}

			write("card/c.jpg")
			mounted = true
			scan()
			got := registryByName(t, d)
			if _, ok := got["b.jpg"]; ok {
				t.Error("a file deleted from the mounted card kept its row")
			}
			if _, ok := got["c.jpg"]; !ok {
				t.Error("a file still on the card was forgotten")
			}
		}},
		// Another card mounted at the same path does not sweep the first
		// card's rows. A root whose volume can't be read might be that other
		// card, so it sweeps only rows of no known volume; and a row of none
		// may be on a share inside the root, so a card sweeps only its own.
		{"SweepKeepsRowsOfAnotherVolume", func(t *testing.T) {
			tests := []struct {
				name       string
				rowVolume  string
				rootVolume string
				kept       bool
			}{
				{"different card at the same path", "card-A", "card-B", true},
				{"same card", "card-A", "card-A", false},
				{"root volume unknown", "card-A", "", true},
				{"row volume unknown", "", "card-B", true},
				{"neither known, as on a share", "", "", false},
			}
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					ctx := context.Background()
					sc, d := newDBScanner(t)
					dbtest.SeedFile(t, d, 1, "/Volumes/NO NAME/DCIM", "a.jpg", 10)
					if tt.rowVolume != "" {
						if _, err := d.SQL.ExecContext(ctx, `UPDATE file_registry SET volume_uuid = ?`, tt.rowVolume); err != nil {
							t.Fatal(err)
						}
					}
					if err := sc.sweep(ctx, 1, sweptRoot{root: "/Volumes/NO NAME", volume: tt.rootVolume, seen: 3}, walkGaps{}); err != nil {
						t.Fatal(err)
					}
					if _, ok := registryByName(t, d)["a.jpg"]; ok != tt.kept {
						t.Errorf("kept = %v, want %v", ok, tt.kept)
					}
				})
			}
		}},
		// Two cards mounted in turn at one path, holding files of the same name:
		// the second card's file is another file, never a change to the first
		// card's, so both keep their rows.
		{"CardSwapKeepsBothCards", func(t *testing.T) {
			ctx := context.Background()
			sc, d := newDBScanner(t)
			root := t.TempDir()
			card := "card-A"
			sc.volumeOf = func(string) string { return card }
			scanCard := func(content string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(root, "IMG_0001.JPG"), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				if _, err := sc.Run(ctx, []string{root}, false, stored(t, sc)); err != nil {
					t.Fatal(err)
				}
			}
			scanCard("first card")
			card = "card-B"
			scanCard("second card, another size")

			var volumes []string
			if err := d.SQL.Select(&volumes, `SELECT volume_uuid FROM file_registry ORDER BY volume_uuid`); err != nil {
				t.Fatal(err)
			}
			if len(volumes) != 2 || volumes[0] != "card-A" || volumes[1] != "card-B" {
				t.Errorf("rows by volume = %v, want [card-A card-B]", volumes)
			}
		}},
		// TestSweepDeletesDependentRows: a vanished file's metadata, vfs-plan and
		// error rows go with it by cascade — no grace window, no leftovers
		{"SweepDeletesDependentRows", func(t *testing.T) {
			ctx := context.Background()
			sc, d := newDBScanner(t)

			dbtest.SeedFile(t, d, 1, "/gone", "vanished.jpg", 10)
			if _, err := d.SQL.ExecContext(ctx,
				`INSERT INTO file_metadata (file_hash, file_id) VALUES ('vanished-hash', 1)`); err != nil {
				t.Fatal(err)
			}
			dbtest.SeedEntry(t, d, 1, "/gone/vanished.jpg", "stale/vanished.jpg")
			dbtest.SeedTransferError(t, d, 1, "boom")

			if err := sc.sweep(ctx, 1, sweptRoot{root: "/gone", seen: 1}, walkGaps{}); err != nil {
				t.Fatalf("sweep: %v", err)
			}

			var leftovers int
			if err := d.SQL.Get(&leftovers, `SELECT count(*) FROM file_registry WHERE id = 1`); err != nil {
				t.Fatal(err)
			}
			if leftovers != 0 {
				t.Error("swept file's registry row survived")
			}
			if err := d.SQL.Get(&leftovers, `SELECT count(*) FROM file_metadata WHERE file_id = 1`); err != nil {
				t.Fatal(err)
			}
			if leftovers != 0 {
				t.Error("swept file left a metadata row behind")
			}
			if err := d.SQL.Get(&leftovers, `SELECT count(*) FROM virtual_fs_entries WHERE file_id = 1`); err != nil {
				t.Fatal(err)
			}
			if leftovers != 0 {
				t.Error("swept file left a vfs row behind")
			}
			if err := d.SQL.Get(&leftovers, `SELECT count(*) FROM errors WHERE file_id = 1`); err != nil {
				t.Fatal(err)
			}
			if leftovers != 0 {
				t.Error("swept file left an error row behind")
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, tt.fn)
	}
}

// ---------------------------------------------------------------------------
// Run — incremental re-scan against a real database
// ---------------------------------------------------------------------------

func newDBScanner(t *testing.T) (*Scanner, *db.DB) {
	t.Helper()
	d := dbtest.New(t)
	return New(d, logger.NewNoopLogger(), 2), d
}

type registryRow struct {
	ID         int64  `db:"id"`
	FileName   string `db:"file_name"`
	Read       bool   `db:"read"`
	Planned    bool   `db:"planned"`
	Errors     int    `db:"errors"`
	LastSeenAt string `db:"last_seen_at"`
}

// registryByName keys every registry row by file name; test trees use unique
// names so the file_dir does not matter for lookups
func registryByName(t *testing.T, d *db.DB) map[string]registryRow {
	t.Helper()
	var rows []registryRow
	if err := d.SQL.Select(&rows,
		`SELECT id, file_name, last_seen_at,
			EXISTS (SELECT 1 FROM file_metadata WHERE file_id = file_registry.id) AS read,
			EXISTS (SELECT 1 FROM virtual_fs_entries WHERE file_id = file_registry.id) AS planned,
			(SELECT COUNT(*) FROM errors WHERE file_id = file_registry.id) AS errors
		FROM file_registry`); err != nil {
		t.Fatal(err)
	}
	byName := map[string]registryRow{}
	for _, r := range rows {
		byName[r.FileName] = r
	}
	return byName
}

// A scanner run again counts its walk from zero, so a front end reusing one
// shows each run's own count.
func TestRunProgressCountsEachRunFromZero(t *testing.T) {
	sc, _ := newDBScanner(t)
	root := t.TempDir()
	for _, name := range []string{"a.jpg", "b.jpg"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var last atomic.Int64
	sc.Progress = func(found int, _ string) { last.Store(int64(found)) }
	for run := 1; run <= 2; run++ {
		if _, err := sc.Run(context.Background(), []string{root}, false, stored(t, sc)); err != nil {
			t.Fatal(err)
		}
		if got := last.Load(); got != 2 {
			t.Errorf("run %d ended its walk at %d files, want 2", run, got)
		}
	}
}

// An empty file named like a photo holds no picture: it is never planned.
func TestWalkRootSkipsEmptyFiles(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "own.jpg"), []byte("photo"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "empty.jpg"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	sc := newTestScanner(t)
	filesChan := make(chan FileDiscovery, 10)
	if _, err := sc.walkRoot(context.Background(), root, "", config.Settings{}, filesChan, new(atomic.Int64)); err != nil {
		t.Fatalf("walkRoot: %v", err)
	}
	close(filesChan)
	var names []string
	for d := range filesChan {
		names = append(names, d.Name)
	}
	if len(names) != 1 || names[0] != "own.jpg" {
		t.Errorf("discovered %v, want only own.jpg (the empty file skipped)", names)
	}
}

// writeFiles makes each file under root (slash-separated, relative) with
// bytes of its own.
func writeFiles(t *testing.T, root string, rels ...string) {
	t.Helper()
	for _, rel := range rels {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(rel), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// ignoreFolders adds dirs to the library's ignored folders.
func ignoreFolders(t *testing.T, d *db.DB, dirs ...string) {
	t.Helper()
	ctx := context.Background()
	s, err := config.LoadSettings(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		if _, err := s.IgnoreFolder(path.New(), dir); err != nil {
			t.Fatal(err)
		}
	}
	if err := config.SaveSettings(ctx, d, s); err != nil {
		t.Fatal(err)
	}
}

// recordedNames is every file name the registry holds, sorted.
func recordedNames(t *testing.T, d *db.DB) []string {
	t.Helper()
	var names []string
	for name := range registryByName(t, d) {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// A scan never walks into an ignored folder or any folder below it, so a root
// inside one finds nothing; a sibling whose name starts the same is scanned.
func TestRunSkipsIgnoredFolders(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	writeFiles(t, root, "keep/a.jpg", "wallpapers/b.jpg", "wallpapers/sub/c.jpg", "wallpapers-old/d.jpg")
	sc, d := newDBScanner(t)
	ignoreFolders(t, d, filepath.Join(root, "wallpapers"))

	if _, err := sc.Run(ctx, []string{root}, false, stored(t, sc)); err != nil {
		t.Fatal(err)
	}
	if got, want := recordedNames(t, d), []string{"a.jpg", "d.jpg"}; !slices.Equal(got, want) {
		t.Errorf("recorded %v, want %v", got, want)
	}

	found, err := sc.Run(ctx, []string{filepath.Join(root, "wallpapers", "sub")}, false, stored(t, sc))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := recordedNames(t, d), []string{"a.jpg", "d.jpg"}; found != 0 || !slices.Equal(got, want) {
		t.Errorf("a root inside an ignored folder found %d files and left %v, want 0 and %v", found, got, want)
	}
}

// recordedPaths is every file the registry holds, slash-separated below root,
// sorted: a file recorded twice is listed twice.
func recordedPaths(t *testing.T, d *db.DB, root string) []string {
	t.Helper()
	var files []string
	if err := d.SQL.Select(&files, `SELECT file_dir || '/' || file_name FROM file_registry`); err != nil {
		t.Fatal(err)
	}
	for i, f := range files {
		rel, err := filepath.Rel(root, path.FromSourcePath(f))
		if err != nil {
			t.Fatal(err)
		}
		files[i] = filepath.ToSlash(rel)
	}
	slices.Sort(files)
	return files
}

// A folder whose name starts with a dot is scanned only when it is picked
// itself, alone or beside the folder holding it, and each file once.
func TestRunWalksHiddenFoldersOnlyWhenPicked(t *testing.T) {
	tests := []struct {
		name  string
		picks []string
		want  []string
	}{
		{"the folder holding them", []string{"."}, []string{"photos/b.jpg"}},
		{"the hidden folder", []string{".git"}, []string{".git/a.jpg"}},
		{"both", []string{".", ".git"}, []string{".git/a.jpg", "photos/b.jpg"}},
		{"one inside another", []string{".", ".git", ".git/.deep"}, []string{".git/.deep/c.jpg", ".git/a.jpg", "photos/b.jpg"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sc, d := newDBScanner(t)
			root, err := sc.path.RealPath(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			writeFiles(t, root, ".git/a.jpg", ".git/.deep/c.jpg", "photos/b.jpg", "photos/.work/d.jpg")
			var picks []string
			for _, p := range tt.picks {
				picks = append(picks, filepath.Join(root, filepath.FromSlash(p)))
			}
			roots, err := path.ReduceRoots(sc.path, picks)
			if err != nil {
				t.Fatal(err)
			}
			found, err := sc.Run(context.Background(), roots, false, stored(t, sc))
			if err != nil {
				t.Fatal(err)
			}
			if got := recordedPaths(t, d, root); !slices.Equal(got, tt.want) || found != len(tt.want) {
				t.Errorf("found %d files, recorded %v; want %v", found, got, tt.want)
			}
		})
	}
}

// A hidden folder picked beside the folder holding it is judged by its own
// walk: one that looks unmounted keeps its files. One no longer picked goes.
func TestRunSweepsAPickedHiddenFolderByItsOwnWalk(t *testing.T) {
	ctx := context.Background()
	sc, d := newDBScanner(t)
	sc.provenVolumeOf = func(string) string { return "" } // a drive that can't be told
	root, err := sc.path.RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hidden := filepath.Join(root, ".work")
	writeFiles(t, root, ".work/a.jpg", "b.jpg")
	scan := func(roots ...string) []string {
		t.Helper()
		if _, err := sc.Run(ctx, roots, false, stored(t, sc)); err != nil {
			t.Fatal(err)
		}
		return recordedPaths(t, d, root)
	}
	both := []string{".work/a.jpg", "b.jpg"}
	if got := scan(root, hidden); !slices.Equal(got, both) {
		t.Fatalf("recorded %v, want %v", got, both)
	}
	if err := os.Remove(filepath.Join(hidden, "a.jpg")); err != nil {
		t.Fatal(err)
	}
	if got := scan(root, hidden); !slices.Equal(got, both) {
		t.Errorf("with .work empty: recorded %v, want %v kept", got, both)
	}
	if got, want := scan(root), []string{"b.jpg"}; !slices.Equal(got, want) {
		t.Errorf("with .work not picked: recorded %v, want %v", got, want)
	}
}

// stored is the library's settings as saved, for a run that resolves no spelling.
func stored(t *testing.T, sc *Scanner) config.Settings {
	t.Helper()
	s, err := config.LoadSettings(context.Background(), sc.db)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// warnLog is a Logger keeping the warnings a run gives.
type warnLog struct {
	mu    sync.Mutex
	warns []string
}

func (l *warnLog) Debug(string, ...any) {}
func (l *warnLog) Info(string, ...any)  {}
func (l *warnLog) Error(string, ...any) {}
func (l *warnLog) Warn(msg string, _ ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.warns = append(l.warns, msg)
}

// A folder ignored after its files were found keeps their rows through a
// scan, whichever folders it walks: the plan forgets them (vfs.Propose), so a
// scan that stops before its plan changes no plan and voids no Organise edit.
// The walk skips the folder without sweeping it, and a root holding nothing
// else is not taken for an unmounted drive.
func TestRunLeavesIgnoredFilesToThePlan(t *testing.T) {
	tests := []struct {
		name   string
		files  []string
		ignore string
		rescan string
	}{
		{"part of the root", []string{"keep/a.jpg", "junk/b.jpg"}, "junk", "."},
		{"everything under the root", []string{"junk/b.jpg", "junk/sub/c.jpg"}, "junk", "."},
		{"outside the folders scanned", []string{"other/a.jpg", "junk/b.jpg"}, "junk", "other"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			writeFiles(t, root, tt.files...)
			sc, d := newDBScanner(t)
			if _, err := sc.Run(ctx, []string{root}, false, stored(t, sc)); err != nil {
				t.Fatal(err)
			}
			for name, row := range registryByName(t, d) {
				dbtest.SeedEntry(t, d, row.ID, "/src/"+name, "plan/"+name)
			}

			ignoreFolders(t, d, filepath.Join(root, tt.ignore))
			said := &warnLog{}
			sc.log = said
			if _, err := sc.Run(ctx, []string{filepath.Join(root, tt.rescan)}, false, stored(t, sc)); err != nil {
				t.Fatal(err)
			}
			if len(said.warns) > 0 {
				t.Errorf("after ignoring %s the scan warned %q", tt.ignore, said.warns)
			}
			if got := recordedNames(t, d); len(got) != len(tt.files) {
				t.Errorf("after ignoring %s: recorded %v, want all of %v kept for the plan", tt.ignore, got, tt.files)
			}
			var planned int
			if err := d.SQL.Get(&planned, `SELECT COUNT(*) FROM virtual_fs_entries`); err != nil {
				t.Fatal(err)
			}
			if planned != len(tt.files) {
				t.Errorf("after ignoring %s: %d files planned, want the plan unchanged (%d)", tt.ignore, planned, len(tt.files))
			}
		})
	}
}

// An ignored folder renamed in letter case only, on a drive that folds case,
// is still the folder ignored under its rules as resolved: the walk spells it
// as the drive lists it now, and the rule's records under the old spelling
// stay for the plan to forget.
func TestRunKeepsIgnoringAFolderRenamedInCase(t *testing.T) {
	ctx := context.Background()
	root, err := path.New().RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, root, "keep/a.jpg", "Junk/b.jpg")
	sc, d := newDBScanner(t)
	if _, err := sc.Run(ctx, []string{root}, false, stored(t, sc)); err != nil {
		t.Fatal(err)
	}
	ignoreFolders(t, d, filepath.Join(root, "Junk"))
	if err := os.Rename(filepath.Join(root, "Junk"), filepath.Join(root, "junk")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "Junk")); err != nil {
		t.Skip("this drive tells letter case apart: the renamed folder is another folder")
	}
	writeFiles(t, root, "junk/c.jpg")

	if _, err := sc.Run(ctx, []string{root}, false, stored(t, sc).Resolved(ctx, d, config.DiskSpelling)); err != nil {
		t.Fatal(err)
	}
	if got, want := recordedNames(t, d), []string{"a.jpg", "b.jpg"}; !slices.Equal(got, want) {
		t.Errorf("recorded %v, want %v: nothing new from the ignored folder, nothing it held forgotten by the scan", got, want)
	}
}
