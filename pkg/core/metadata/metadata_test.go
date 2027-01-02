package metadata

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/jammutkarsh/wandersort/pkg/atomicfile"
	"github.com/jammutkarsh/wandersort/pkg/classifier"
	"github.com/jammutkarsh/wandersort/pkg/db"
	"github.com/jammutkarsh/wandersort/pkg/db/dbtest"
	"github.com/jammutkarsh/wandersort/pkg/install/installtest"
	"github.com/jammutkarsh/wandersort/pkg/logger"
	"github.com/jammutkarsh/wandersort/pkg/volume"
)

const (
	largeFileSizeBytes        int64 = 8 << 20  // 8 MiB keeps the normal unit test readable and fast
	constrainedMemoryLimit          = "64MiB"  // Child process heap target for resource-constrained tests
	fileFitsWithinMemoryBytes int64 = 16 << 20 // 16 MiB is below the configured memory limit
	fileExceedsMemoryBytes    int64 = 96 << 20 // 96 MiB is above the configured memory limit
	concurrentLargeFileCount        = 4
)

func mustNew(t *testing.T, d *db.DB, exiftoolPath string, workers int) *Extractor {
	t.Helper()
	e, err := New(d, logger.NewNoopLogger(), exiftoolPath, workers)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if e.ran.CompareAndSwap(false, true) { // Run closes the pool itself
			e.pool.Close()
		}
	})
	return e
}

// Where a file stands: it is read once it has a metadata row, failed once it
// has a READ error, unread otherwise. There is no status column to ask.
const (
	stateRead   = "read"
	stateFailed = "failed"
	stateUnread = "unread"
)

func state(t *testing.T, d *db.DB, id int64) string {
	t.Helper()
	var read, failed bool
	if err := d.SQL.Get(&read, `SELECT EXISTS (SELECT 1 FROM file_metadata WHERE file_id = ?)`, id); err != nil {
		t.Fatal(err)
	}
	if err := d.SQL.Get(&failed, `SELECT EXISTS (SELECT 1 FROM errors WHERE file_id = ? AND stage = ?)`, id, db.StageRead); err != nil {
		t.Fatal(err)
	}
	switch {
	case read:
		return stateRead
	case failed:
		return stateFailed
	}
	return stateUnread
}

// helperWritePatternFile writes a deterministic file of the requested size
// without holding the whole file in memory
func helperWritePatternFile(t *testing.T, size int64, seed byte) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "hash-*")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	const chunkSize = 256 << 10 // 256 KiB
	chunk := make([]byte, chunkSize)
	for i := range chunk {
		chunk[i] = seed + byte(i%251)
	}

	// Write the file in fixed-size chunks so test setup does not scale memory usage with file size
	remaining := size
	for remaining > 0 {
		writeSize := len(chunk)
		if remaining < int64(writeSize) {
			writeSize = int(remaining)
		}
		if _, err := f.Write(chunk[:writeSize]); err != nil {
			t.Fatal(err)
		}
		remaining -= int64(writeSize)
	}

	return f.Name()
}

func runHashingSubprocess(t *testing.T, testName string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+testName+"$", "-test.v")
	cmd.Env = append(
		os.Environ(),
		"WANDERSORT_HASH_RESOURCE_HELPER=1",
		"GOMEMLIMIT="+constrainedMemoryLimit,
		"GOMAXPROCS=1",
	)

	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s failed under constrained resources: %v\n%s", testName, err, output)
	}
}

func TestHashFile(t *testing.T) {
	tests := []struct {
		name string
		fn   func(t *testing.T)
	}{
		{"LargeFile", func(t *testing.T) {
			// 8 MiB is large enough to exercise the streaming path while remaining a fast
			// unit test. The resource-constrained cases below cover files larger than the
			// configured memory limit
			path := helperWritePatternFile(t, largeFileSizeBytes, 0x11)
			copyPath := helperWritePatternFile(t, largeFileSizeBytes, 0x11)
			mutatedPath := helperWritePatternFile(t, largeFileSizeBytes, 0x12)

			originalHash, err := HashFile(context.Background(), path)
			if err != nil {
				t.Fatalf("HashFile(context.Background(), %d bytes): %v", largeFileSizeBytes, err)
			}
			copyHash, err := HashFile(context.Background(), copyPath)
			if err != nil {
				t.Fatalf("HashFile(context.Background(), copy %d bytes): %v", largeFileSizeBytes, err)
			}
			mutatedHash, err := HashFile(context.Background(), mutatedPath)
			if err != nil {
				t.Fatalf("HashFile(context.Background(), mutated %d bytes): %v", largeFileSizeBytes, err)
			}

			if originalHash != copyHash {
				t.Errorf("identical %d-byte files should hash the same: %s vs %s", largeFileSizeBytes, originalHash, copyHash)
			}
			if originalHash == mutatedHash {
				t.Errorf("mutated %d-byte file should hash differently: %s", largeFileSizeBytes, originalHash)
			}
		}},
		{"ResourceConstrainedSingleFile", func(t *testing.T) {
			runHashingSubprocess(t, "TestHashFile_ResourceConstrainedSingleFileHelper")
		}},
		{"ConcurrentLargeFilesUnderMemoryLimit", func(t *testing.T) {
			runHashingSubprocess(t, "TestHashFile_ConcurrentLargeFilesUnderMemoryLimitHelper")
		}},
		{"WithRealTempDir", func(t *testing.T) {
			root := t.TempDir()
			files := map[string]string{
				"img1.jpg":  "JPEG content 1",
				"img2.jpg":  "JPEG content 1",
				"video.mp4": "MP4 content",
			}
			hashes := map[string]string{}

			for name, content := range files {
				p := filepath.Join(root, name)
				if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				hash, err := HashFile(context.Background(), p)
				if err != nil {
					t.Fatal(err)
				}
				hashes[name] = hash
			}

			if hashes["img1.jpg"] != hashes["img2.jpg"] {
				t.Errorf("files with the same content should hash the same: %q vs %q", hashes["img1.jpg"], hashes["img2.jpg"])
			}
			if hashes["img1.jpg"] == hashes["video.mp4"] {
				t.Errorf("files with different content should hash differently: %q", hashes["img1.jpg"])
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, tt.fn)
	}
}

func TestExtractor(t *testing.T) {
	tests := []struct {
		name string
		fn   func(t *testing.T)
	}{
		// A file with no tags is still a usable file: the pipeline knows its
		// hash and its folder, so the phase persists empty metadata and marks it
		// read
		{"RunStoresAFileWithNoTags", func(t *testing.T) {
			ctx := context.Background()
			d := dbtest.New(t)

			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "photo.jpg"), []byte("bytes"), 0o644); err != nil {
				t.Fatal(err)
			}
			dbtest.SeedFile(t, d, 1, root, "photo.jpg", 5)

			e := mustNew(t, d, installtest.Exiftool(t), 1)
			count, err := e.Run(ctx)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if count != 1 {
				t.Fatalf("Run read %d files, want 1", count)
			}
			d.Writer.Flush()

			if got := state(t, d, 1); got != stateRead {
				t.Errorf("state = %s, want %s", got, stateRead)
			}
			// the hash is still persisted; only the exif columns stay NULL
			var rows int
			if err := d.SQL.Get(&rows,
				`SELECT count(*) FROM file_metadata
				 WHERE file_id = 1 AND file_hash != '' AND exif_make IS NULL`); err != nil {
				t.Fatal(err)
			}
			if rows != 1 {
				t.Errorf("a file with no tags should leave one hashed row with NULL exif columns, got %d", rows)
			}
		}},
		// a file still being written when it was scanned hashes to bytes the
		// scanned size doesn't describe: it fails the read and waits for the
		// next scan, so no hash ever pairs with the wrong size
		{"RunRefusesAFileThatChangedSinceTheScan", func(t *testing.T) {
			ctx := context.Background()
			d := dbtest.New(t)
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "clip.mov"), []byte("bytes"), 0o644); err != nil {
				t.Fatal(err)
			}
			dbtest.SeedFile(t, d, 1, root, "clip.mov", 3) // scanned mid-write

			if _, err := mustNew(t, d, installtest.Exiftool(t), 1).Run(ctx); err != nil {
				t.Fatalf("Run: %v", err)
			}
			d.Writer.Flush()
			if got := state(t, d, 1); got != stateFailed {
				t.Errorf("state = %s, want %s", got, stateFailed)
			}
		}},
		// failed files count toward progress; only a photo read is named
		{"RunProgressReachesTotalPastAFailedFile", func(t *testing.T) {
			d := dbtest.New(t)
			root := t.TempDir()
			for _, name := range []string{"a.jpg", "b.mov", "c.jpg", "d.mov"} {
				if err := os.WriteFile(filepath.Join(root, name), []byte("bytes"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			dbtest.SeedFile(t, d, 1, root, "a.jpg", 5)
			dbtest.SeedFile(t, d, 2, root, "b.mov", 3) // changed since the scan: fails
			dbtest.SeedFile(t, d, 3, root, "c.jpg", 3) // a photo that fails
			dbtest.SeedFile(t, d, 4, root, "d.mov", 5)
			if _, err := d.SQL.Exec(`UPDATE file_registry SET media_type = 'VIDEO' WHERE id IN (2, 4)`); err != nil {
				t.Fatal(err)
			}

			e := mustNew(t, d, installtest.Exiftool(t), 1)
			var last, total int
			var photos []string
			contents := map[string]string{}
			e.Progress = func(h Handled) {
				last, total = h.Done, h.Total
				if h.File == "" { // the start
					return
				}
				contents[filepath.Base(h.File)] = h.Content
				if h.Photo != "" {
					photos = append(photos, h.Photo)
				}
			}
			if _, err := e.Run(context.Background()); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if total != 4 || last != total {
				t.Errorf("progress ended at %d of %d, want 4 of 4", last, total)
			}
			if want := []string{filepath.Join(root, "a.jpg")}; !slices.Equal(photos, want) {
				t.Errorf("photos heard = %v, want %v", photos, want)
			}
			var stored string
			if err := d.SQL.Get(&stored, `SELECT DISTINCT file_hash FROM file_metadata`); err != nil { // both hold "bytes"
				t.Fatal(err)
			}
			if want := map[string]string{"a.jpg": stored, "b.mov": "", "c.jpg": "", "d.mov": stored}; !maps.Equal(contents, want) {
				t.Errorf("contents heard = %v, want %v", contents, want)
			}
		}},
		// without exiftool every file would be stored with empty metadata and
		// never read again, so the phase must not start
		{"NewFailsWithoutExiftool", func(t *testing.T) {
			d := dbtest.New(t)
			if _, err := New(d, logger.NewNoopLogger(), filepath.Join(t.TempDir(), "missing"), 1); err == nil {
				t.Fatal("New with no exiftool binary = nil error, want one")
			}
		}},
		// a metadata row the database refused must fail the phase, not count
		// as read
		{"RunFailsWhenAWriteIsLost", func(t *testing.T) {
			ctx := context.Background()
			d := dbtest.New(t)
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "photo.jpg"), []byte("bytes"), 0o644); err != nil {
				t.Fatal(err)
			}
			dbtest.SeedFile(t, d, 1, root, "photo.jpg", 5)
			if _, err := d.SQL.ExecContext(ctx, `
				CREATE TRIGGER lose_metadata BEFORE INSERT ON file_metadata
				BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
				t.Fatal(err)
			}
			if _, err := mustNew(t, d, installtest.Exiftool(t), 1).Run(ctx); err == nil {
				t.Fatal("Run with a lost metadata write = nil error, want one")
			}
		}},
		// a closed writer stops every worker, and Run must still return
		{"RunReturnsWhenTheWriterCloses", func(t *testing.T) {
			d := dbtest.New(t)
			root := t.TempDir()
			for i := range 20 {
				name := fmt.Sprintf("p%02d.jpg", i)
				if err := os.WriteFile(filepath.Join(root, name), []byte("bytes"), 0o644); err != nil {
					t.Fatal(err)
				}
				dbtest.SeedFile(t, d, int64(i+1), root, name, 5)
			}
			d.Writer.Close()

			e := mustNew(t, d, installtest.Exiftool(t), 1)
			done := make(chan error, 1)
			go func() {
				_, err := e.Run(context.Background())
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil {
					t.Error("Run reported success with nothing written")
				}
			case <-time.After(10 * time.Second):
				t.Fatal("Run hung after the writer closed")
			}
		}},
		// Sidecars (.AAE) carry no EXIF of their own, so running exiftool on them
		// is wasted work — they are still hashed and counted as read
		{"RunHashesSidecarsWithoutExiftool", func(t *testing.T) {
			ctx := context.Background()
			d := dbtest.New(t)

			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "IMG_0001.AAE"), []byte("plist"), 0o644); err != nil {
				t.Fatal(err)
			}
			dbtest.SeedFile(t, d, 1, root, "IMG_0001.AAE", 5)
			if _, err := d.SQL.ExecContext(ctx,
				`UPDATE file_registry SET media_type = ? WHERE id = 1`, classifier.MediaTypeSidecar); err != nil {
				t.Fatal(err)
			}

			e := mustNew(t, d, installtest.Exiftool(t), 1)
			count, err := e.Run(ctx)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if count != 1 {
				t.Fatalf("Run read %d files, want 1", count)
			}
			d.Writer.Flush()

			if got := state(t, d, 1); got != stateRead {
				t.Errorf("sidecar state = %s, want %s", got, stateRead)
			}
			var hash string
			if err := d.SQL.Get(&hash, `SELECT file_sha256 FROM file_metadata WHERE file_id = 1`); err != nil {
				t.Fatal(err)
			}
			want, err := HashFile(context.Background(), filepath.Join(root, "IMG_0001.AAE"))
			if err != nil {
				t.Fatal(err)
			}
			if hash != want {
				t.Errorf("sidecar file_sha256 = %s, want %s", hash, want)
			}
		}},
		// A file that already has a metadata row is read: nothing to do, and
		// nothing rewritten
		{"RunSkipsReadFiles", func(t *testing.T) {
			ctx := context.Background()
			d := dbtest.New(t)

			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "photo.jpg"), []byte("current bytes"), 0o644); err != nil {
				t.Fatal(err)
			}
			dbtest.SeedFile(t, d, 1, root, "photo.jpg", 13)
			dbtest.SeedHash(t, d, 1, "earlier-hash")

			e := mustNew(t, d, installtest.Exiftool(t), 1)
			count, err := e.Run(ctx)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if count != 0 {
				t.Fatalf("Run read %d files, want 0", count)
			}
			var hash string
			if err := d.SQL.Get(&hash, `SELECT file_sha256 FROM file_metadata WHERE file_id = 1`); err != nil {
				t.Fatal(err)
			}
			if hash != "earlier-hash" {
				t.Errorf("a read file's metadata was rewritten: %s", hash)
			}
		}},
		// A file that cannot be read gets a READ error and no metadata, and is
		// not attempted again until its row is replaced
		{"RunRecordsHashFailureAndRetriesItNextTime", func(t *testing.T) {
			ctx := context.Background()
			d := dbtest.New(t)

			// Registry points at a file that does not exist, so opening fails
			dbtest.SeedFile(t, d, 1, t.TempDir(), "gone.jpg", 13)

			e := mustNew(t, d, installtest.Exiftool(t), 1)
			if _, err := e.Run(ctx); err != nil {
				t.Fatalf("Run: %v", err)
			}
			d.Writer.Flush()

			if got := state(t, d, 1); got != stateFailed {
				t.Errorf("state = %s, want %s", got, stateFailed)
			}
			var row struct {
				Op       string `db:"op"`
				Kind     string `db:"kind"`
				Attempts int    `db:"attempts"`
				Detail   string `db:"detail"`
			}
			if err := d.SQL.Get(&row, `SELECT op, kind, attempts, detail FROM errors WHERE file_id = 1`); err != nil {
				t.Fatal(err)
			}
			if row.Op != "open" || row.Kind != db.KindNotFound || row.Attempts != 1 {
				t.Errorf("error row = %+v, want op open, kind not-found, 1 attempt", row)
			}
			if !strings.Contains(row.Detail, "gone.jpg") || !strings.Contains(row.Detail, `"frames"`) {
				t.Errorf("detail = %s, want the message and frames", row.Detail)
			}

			count, err := mustNew(t, d, installtest.Exiftool(t), 1).Run(ctx)
			if err != nil {
				t.Fatalf("second Run: %v", err)
			}
			d.Writer.Flush()
			if err := d.SQL.Get(&row.Attempts, `SELECT attempts FROM errors WHERE file_id = 1`); err != nil {
				t.Fatal(err)
			}
			if count != 0 || row.Attempts != 2 {
				t.Errorf("second run read %d files, attempts = %d; want the failed file tried again (0 read, 2 attempts)", count, row.Attempts)
			}
		}},
		// A read that failed once (the card reader dropped out) is read the
		// next run once the file is back, with no --force and no change to it.
		{"RunReadsAFileThatFailedBefore", func(t *testing.T) {
			ctx := context.Background()
			d := dbtest.New(t)
			dir := t.TempDir()
			dbtest.SeedFile(t, d, 1, dir, "back.jpg", 5)

			if _, err := mustNew(t, d, installtest.Exiftool(t), 1).Run(ctx); err != nil {
				t.Fatalf("Run: %v", err)
			}
			d.Writer.Flush()
			if got := state(t, d, 1); got != stateFailed {
				t.Fatalf("state = %s, want %s", got, stateFailed)
			}

			if err := os.WriteFile(filepath.Join(dir, "back.jpg"), []byte("photo"), 0o644); err != nil {
				t.Fatal(err)
			}
			count, err := mustNew(t, d, installtest.Exiftool(t), 1).Run(ctx)
			if err != nil {
				t.Fatalf("second Run: %v", err)
			}
			d.Writer.Flush()
			if got := state(t, d, 1); count != 1 || got != stateRead {
				t.Errorf("second run read %d files, state = %s; want 1, %s", count, got, stateRead)
			}
		}},
		// A read that works clears the failure it superseded, in the same
		// transaction that writes the metadata row
		{"StoreClearsReadError", func(t *testing.T) {
			d := dbtest.New(t)
			dbtest.SeedFile(t, d, 1, t.TempDir(), "photo.jpg", 13)
			if !d.Writer.Write(storeFailure(1, "open", fmt.Errorf("boom"))) {
				t.Fatal("writer refused the failure")
			}
			d.Writer.Flush()
			if got := state(t, d, 1); got != stateFailed {
				t.Fatalf("setup: state = %s, want failed", got)
			}

			e := mustNew(t, d, installtest.Exiftool(t), 1)
			d.Writer.Write(e.store(1, sums{md5: "hash", sha256: "hash"}, classifier.CommonMetadata{}))
			d.Writer.Flush()
			if got := state(t, d, 1); got != stateRead {
				t.Errorf("state = %s, want read", got)
			}
			var errorRows int
			if err := d.SQL.Get(&errorRows, `SELECT COUNT(*) FROM errors WHERE file_id = 1`); err != nil {
				t.Fatal(err)
			}
			if errorRows != 0 {
				t.Errorf("%d error rows left after a successful read", errorRows)
			}
		}},
		// Run closes the exiftool pool, so a second Run is refused, not a panic.
		{"SecondRunRefused", func(t *testing.T) {
			e := mustNew(t, dbtest.New(t), installtest.Exiftool(t), 1)
			if _, err := e.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			if _, err := e.Run(context.Background()); !errors.Is(err, ErrRanOnce) {
				t.Errorf("second Run = %v, want ErrRanOnce", err)
			}
		}},
		// A batch whose commit failed may still have landed; the writer then
		// replays its ops, so storing a file's row twice must succeed.
		{"StoreReplays", func(t *testing.T) {
			d := dbtest.New(t)
			dbtest.SeedFile(t, d, 1, t.TempDir(), "photo.jpg", 13)
			e := mustNew(t, d, installtest.Exiftool(t), 1)
			for range 2 {
				if err := d.Writer.WriteSync(context.Background(), e.store(1, sums{md5: "hash", sha256: "hash"}, classifier.CommonMetadata{})); err != nil {
					t.Fatalf("store: %v", err)
				}
			}
		}},
		// A panic on one file is recorded with its stack and the run finishes.
		// A nil semaphore panics on the first Acquire, so every file panics.
		{"RunSurvivesWorkerPanic", func(t *testing.T) {
			// the nil Acquire is a hardware fault; recovering one on windows/amd64
			// can corrupt the goroutine stack and crash later tests (golang/go#81238)
			if runtime.GOOS == "windows" {
				t.Skip("recovering a hardware fault is unsafe on Windows: golang/go#81238")
			}
			ctx := context.Background()
			d := dbtest.New(t)

			root := t.TempDir()
			for i := 1; i <= 3; i++ {
				name := fmt.Sprintf("photo-%d.jpg", i)
				if err := os.WriteFile(filepath.Join(root, name), []byte(name), 0o644); err != nil {
					t.Fatal(err)
				}
				dbtest.SeedFile(t, d, int64(i), root, name, int64(len(name)))
			}

			e := mustNew(t, d, installtest.Exiftool(t), 2)
			e.reads = nil
			if _, err := e.Run(ctx); err != nil {
				t.Fatalf("Run: %v", err)
			}
			d.Writer.Flush()

			for i := 1; i <= 3; i++ {
				var row struct {
					Kind   string `db:"kind"`
					Detail string `db:"detail"`
				}
				if err := d.SQL.Get(&row, `SELECT kind, detail FROM errors WHERE file_id = ? AND stage = 'READ'`, i); err != nil {
					t.Fatalf("file %d: %v", i, err)
				}
				if row.Kind != db.KindPanic || !strings.Contains(row.Detail, "metadata.(*Extractor).readFile") {
					t.Errorf("file %d: kind %q, detail %s; want a panic with the real stack", i, row.Kind, row.Detail)
				}
			}
		}},
		// exiftool dying is not "this file has no tags": the file gets a READ
		// failure (so --force retries it) and no metadata row that would plan
		// it by file date forever
		{"RunRecordsExiftoolProcessFailure", func(t *testing.T) {
			ctx := context.Background()
			d := dbtest.New(t)
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "photo.jpg"), []byte("jpg"), 0o644); err != nil {
				t.Fatal(err)
			}
			dbtest.SeedFile(t, d, 1, root, "photo.jpg", 3)
			e := mustNew(t, d, installtest.Exiftool(t), 1)
			if err := e.pool.Kill(); err != nil {
				t.Fatal(err)
			}

			if _, err := e.Run(ctx); err != nil {
				t.Fatalf("Run: %v", err)
			}
			d.Writer.Flush()
			if got := state(t, d, 1); got != stateFailed {
				t.Fatalf("state = %s, want failed", got)
			}
			var op string
			if err := d.SQL.Get(&op, `SELECT op FROM errors WHERE file_id = 1 AND stage = 'READ'`); err != nil {
				t.Fatal(err)
			}
			if op != opExiftool {
				t.Errorf("op = %q, want %q", op, opExiftool)
			}
		}},
		// a name with a line break is read like any other, not failed for good
		{"RunReadsAPathWithALineBreak", func(t *testing.T) {
			ctx := context.Background()
			d := dbtest.New(t)
			root := t.TempDir()
			name := "line\nbreak.jpg"
			if err := os.WriteFile(filepath.Join(root, name), []byte("jpg"), 0o644); err != nil {
				t.Skipf("file system refuses a line break in a name: %v", err)
			}
			dbtest.SeedFile(t, d, 1, root, name, 3)

			if _, err := mustNew(t, d, installtest.Exiftool(t), 1).Run(ctx); err != nil {
				t.Fatalf("Run: %v", err)
			}
			d.Writer.Flush()
			if got := state(t, d, 1); got != stateRead {
				t.Errorf("state = %s, want %s", got, stateRead)
			}
		}},
		// More files than one page holds: every one is read exactly once, and
		// the closing unscoped pass does not hand the last ones out again
		{"RunPagesPastOneBatch", func(t *testing.T) {
			ctx := context.Background()
			d := dbtest.New(t)

			root := t.TempDir()
			files := readBatchSize*2 + 50
			for i := 1; i <= files; i++ {
				name := fmt.Sprintf("photo-%d.jpg", i)
				if err := os.WriteFile(filepath.Join(root, name), []byte(name), 0o644); err != nil {
					t.Fatal(err)
				}
				dbtest.SeedFile(t, d, int64(i), root, name, int64(len(name)))
			}

			e := mustNew(t, d, installtest.Exiftool(t), 4)
			count, err := e.Run(ctx)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			d.Writer.Flush()
			if count != files {
				t.Errorf("Run read %d files, want %d exactly once each", count, files)
			}
			var read int
			if err := d.SQL.Get(&read, `SELECT COUNT(*) FROM file_metadata`); err != nil {
				t.Fatal(err)
			}
			if read != files {
				t.Errorf("%d metadata rows, want %d", read, files)
			}
		}},
		// The write itself: hash and extracted values land on one row
		{"StoreWritesHashAndExifTogether", func(t *testing.T) {
			d := dbtest.New(t)
			dbtest.SeedFile(t, d, 1, t.TempDir(), "photo.jpg", 13)

			e := mustNew(t, d, installtest.Exiftool(t), 1)
			if !d.Writer.Write(e.store(1, sums{md5: "md5-of-photo.jpg", sha256: "sha256-of-photo.jpg"}, classifier.CommonMetadata{
				ImageWidth:       "4032",
				ImageHeight:      "3024",
				Orientation:      "6",
				GPSLatitude:      "22.7196",
				GPSLongitude:     "75.8577",
				Make:             "Apple",
				Model:            "iPhone 13",
				DateTimeOriginal: "2024:03:05 11:22:33",
			})) {
				t.Fatal("bulk writer refused the metadata write")
			}
			d.Writer.Flush()

			var row struct {
				MD5         string   `db:"file_hash"`
				SHA256      string   `db:"file_sha256"`
				Width       *int     `db:"exif_image_width"`
				Lat         *float64 `db:"exif_gps_latitude"`
				Model       *string  `db:"exif_model"`
				Original    *string  `db:"exif_date_time_original"`
				CreateDate  *string  `db:"exif_create_date"`
				Orientation *int     `db:"exif_orientation"`
			}
			if err := d.SQL.Get(&row, `
				SELECT file_hash, file_sha256, exif_image_width, exif_gps_latitude, exif_model,
					exif_date_time_original, exif_create_date, exif_orientation
				FROM file_metadata WHERE file_id = 1`); err != nil {
				t.Fatal(err)
			}
			if row.MD5 != "md5-of-photo.jpg" || row.SHA256 != "sha256-of-photo.jpg" {
				t.Errorf("hashes = %s, %s; want the ones the worker computed", row.MD5, row.SHA256)
			}
			if row.Width == nil || *row.Width != 4032 {
				t.Errorf("exif_image_width = %v, want 4032", row.Width)
			}
			if row.Orientation == nil || *row.Orientation != 6 {
				t.Errorf("exif_orientation = %v, want 6", row.Orientation)
			}
			if row.Lat == nil || *row.Lat != 22.7196 {
				t.Errorf("exif_gps_latitude = %v, want 22.7196", row.Lat)
			}
			if row.Model == nil || *row.Model != "iPhone 13" {
				t.Errorf("exif_model = %v, want iPhone 13", row.Model)
			}
			if row.Original == nil || *row.Original != "2024:03:05 11:22:33" {
				t.Errorf("exif_date_time_original = %v", row.Original)
			}
			// absent tags must stay NULL, not become ""
			if row.CreateDate != nil {
				t.Errorf("exif_create_date = %v, want NULL for an absent tag", *row.CreateDate)
			}
			if got := state(t, d, 1); got != stateRead {
				t.Errorf("state = %s, want %s", got, stateRead)
			}
		}},
		// The read budget throttles concurrency; it must never strand a file.
		// A rotational volume charges the whole budget for one read, so every
		// worker but one waits — the case a wrong clamp turns into a deadlock
		{"RunDrainsEveryFileUnderASingleReadBudget", func(t *testing.T) {
			ctx := context.Background()
			d := dbtest.New(t)

			root := t.TempDir()
			const files = 5
			for i := 1; i <= files; i++ {
				name := fmt.Sprintf("photo-%d.jpg", i)
				if err := os.WriteFile(filepath.Join(root, name), []byte(name), 0o644); err != nil {
					t.Fatal(err)
				}
				dbtest.SeedFile(t, d, int64(i), root, name, int64(len(name)))
			}

			e := mustNew(t, d, installtest.Exiftool(t), 4)
			// pretend every file sits on a spinning disk: one read at a time,
			// four workers waiting behind it
			e.budget = 1
			e.reads = semaphore.NewWeighted(1)

			count, err := e.Run(ctx)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if count != files {
				t.Fatalf("Run read %d files, want %d", count, files)
			}
			d.Writer.Flush()
			for i := 1; i <= files; i++ {
				if got := state(t, d, int64(i)); got != stateRead {
					t.Errorf("file %d state = %s, want %s", i, got, stateRead)
				}
			}
		}},
		// Files spanning two volumes are drained one volume at a time, fastest
		// first. Nothing may be stranded by the per-volume scoping — the bug a
		// naive "empty uuid means no filter" would cause
		{"RunOrdersVolumesFastestFirst", func(t *testing.T) {
			ctx := context.Background()
			d := dbtest.New(t)

			root := t.TempDir()
			seed := func(id int64, name, uuid string) {
				if err := os.WriteFile(filepath.Join(root, name), []byte(name), 0o644); err != nil {
					t.Fatal(err)
				}
				dbtest.SeedFile(t, d, id, root, name, int64(len(name)))
				if _, err := d.SQL.ExecContext(ctx,
					`UPDATE file_registry SET volume_uuid = ? WHERE id = ?`, uuid, id); err != nil {
					t.Fatal(err)
				}
			}
			// the uuids sort the *opposite* way to their speed, so an
			// unsorted drain (or one that fell back on the GROUP BY's own
			// order) produces a different sequence and fails
			seed(1, "slow-a.jpg", "aaa-spinning")
			seed(2, "slow-b.jpg", "aaa-spinning")
			seed(3, "fast-a.jpg", "zzz-nvme")
			seed(4, "fast-b.jpg", "zzz-nvme")
			// a file whose volume never resolved is its own group, not a
			// wildcard: scoping to it must not drain the other two
			seed(5, "orphan.jpg", "")

			e := mustNew(t, d, installtest.Exiftool(t), 8)
			// classes are pre-seeded so the test never touches real hardware
			e.classes["aaa-spinning"] = volume.ClassRotational
			e.classes["zzz-nvme"] = volume.ClassSolidState

			var claimed []int64
			toRead := make(chan fileRecord)
			done := make(chan struct{})
			go func() {
				defer close(done)
				for f := range toRead {
					claimed = append(claimed, f.id)
				}
			}()
			ctxWithCancel, cancel := context.WithCancel(ctx)
			defer cancel()
			producerErr := make(chan error, 1)
			e.producer(ctxWithCancel, cancel, toRead, producerErr)
			<-done

			if err := <-producerErr; err != nil {
				t.Fatalf("producer: %v", err)
			}
			// solid-state (cost 1), then the unresolved volume's conservative
			// quarter-budget (cost 2), then the spinning disk (whole budget)
			want := []int64{3, 4, 5, 1, 2}
			if !reflect.DeepEqual(claimed, want) {
				t.Errorf("claim order = %v, want %v (fastest volume first)", claimed, want)
			}
		}},
		// Huge files go first, so no worker is left alone with one at the end; the
		// rest keep walk order whatever their size, across pages and while files
		// are being marked read
		{"RunReadsHugeFilesFirstThenInWalkOrder", func(t *testing.T) {
			ctx := context.Background()
			d := dbtest.New(t)
			const files = readBatchSize*2 + 50
			size := func(id int64) int64 {
				switch id % 100 {
				case 0:
					return hugeFileBytes + id/200 // some of one size
				case 99:
					return hugeFileBytes - 1
				}
				return 100 + id // each larger than the one before it
			}
			want := []int64{400, 500, 200, 300, 100}
			for id := int64(1); id <= files; id++ {
				dbtest.SeedFile(t, d, id, "/photos", fmt.Sprintf("photo-%d.jpg", id), size(id))
				if id%100 != 0 {
					want = append(want, id)
				}
			}

			e := mustNew(t, d, installtest.Exiftool(t), 1)
			toRead := make(chan fileRecord)
			producerErr := make(chan error, 1)
			ctxWithCancel, cancel := context.WithCancel(ctx)
			defer cancel()
			go e.producer(ctxWithCancel, cancel, toRead, producerErr)
			var got []int64
			for f := range toRead {
				got = append(got, f.id)
				if err := d.Writer.WriteSync(ctx, e.store(f.id, sums{md5: "md5:x", sha256: "sha256:x"}, classifier.CommonMetadata{})); err != nil {
					t.Fatal(err)
				}
			}
			if err := <-producerErr; err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, want) {
				t.Errorf("read order = %v, want huge files by size, then the rest by id, each once: %v", got, want)
			}
		}},
		// A file of a length nothing else has is still read: placement, duplicate
		// detection and copy verification all key on content, and a size
		// stand-in can do none of them. Stored as sha256:<hex>
		{"RunHashesAUniqueSizeFileInFull", func(t *testing.T) {
			ctx := context.Background()
			d := dbtest.New(t)

			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "solo.jpg"), []byte("only one this long"), 0o644); err != nil {
				t.Fatal(err)
			}
			dbtest.SeedFile(t, d, 1, root, "solo.jpg", int64(len("only one this long")))

			e := mustNew(t, d, installtest.Exiftool(t), 1)
			if _, err := e.Run(ctx); err != nil {
				t.Fatalf("Run: %v", err)
			}
			d.Writer.Flush()

			want, err := HashFile(context.Background(), filepath.Join(root, "solo.jpg"))
			if err != nil {
				t.Fatal(err)
			}
			var got string
			if err := d.SQL.Get(&got, `SELECT file_sha256 FROM file_metadata WHERE file_id = 1`); err != nil {
				t.Fatal(err)
			}
			if got != want || !strings.HasPrefix(got, "sha256:") {
				t.Errorf("file_sha256 = %q, want %q (sha256:-prefixed content hash)", got, want)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, tt.fn)
	}
}

// TestHashReadsThroughThePooledBuffer pins the WriteTo-hiding reader. Without it
// io.CopyBuffer silently ignores the buffer, because *os.File implements
// io.WriterTo and CopyBuffer prefers that path — the change would look applied
// and do nothing.
func TestHashReadsThroughThePooledBuffer(t *testing.T) {
	path := helperWritePatternFile(t, 4<<20, 0x33)
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	if _, ok := any(f).(io.WriterTo); !ok {
		t.Skip("*os.File no longer implements io.WriterTo — hiding it may be dead weight")
	}
	r := atomicfile.ContextReader{Ctx: context.Background(), R: f}
	if _, ok := any(r).(io.WriterTo); ok {
		t.Fatal("the hash's reader must hide WriteTo, or io.CopyBuffer ignores the pooled buffer")
	}

	var w chunkRecorder
	buf := make([]byte, hashBufferSize)
	if _, err := io.CopyBuffer(&w, r, buf); err != nil {
		t.Fatal(err)
	}
	if w.largest != hashBufferSize {
		t.Errorf("largest chunk = %d bytes, want %d — the pooled buffer is not being used",
			w.largest, hashBufferSize)
	}
}

type chunkRecorder struct{ largest int }

func (c *chunkRecorder) Write(p []byte) (int, error) {
	if len(p) > c.largest {
		c.largest = len(p)
	}
	return len(p), nil
}

func TestReadCost(t *testing.T) {
	tests := []struct {
		class  volume.Class
		budget int64
		want   int64
	}{
		// a spinning disk pays the whole budget: one read at a time
		{volume.ClassRotational, 16, 16},
		{volume.ClassRotational, 10, 10},
		{volume.ClassRemovable, 16, 8},
		{volume.ClassUnknown, 16, 4},
		{volume.ClassSolidState, 16, 1},
		{volume.ClassNetwork, 16, 1},
		// a budget smaller than the class' target must not price a file above
		// the budget — Acquire would block on it forever
		{volume.ClassRotational, 1, 1},
		{volume.ClassRemovable, 1, 1},
		{volume.ClassUnknown, 2, 1},
		{volume.ClassUnknown, 3, 1},
	}
	for _, tt := range tests {
		got := readCost(tt.class, tt.budget)
		if got != tt.want {
			t.Errorf("readCost(%v, %d) = %d, want %d", tt.class, tt.budget, got, tt.want)
		}
		if got < 1 || got > tt.budget {
			t.Errorf("readCost(%v, %d) = %d, outside [1, %d]", tt.class, tt.budget, got, tt.budget)
		}
	}
}

func TestHashFile_ResourceConstrainedSingleFileHelper(t *testing.T) {
	if os.Getenv("WANDERSORT_HASH_RESOURCE_HELPER") != "1" {
		t.Skip("helper subprocess")
	}

	underLimitPath := helperWritePatternFile(t, fileFitsWithinMemoryBytes, 0x21)
	overLimitPath := helperWritePatternFile(t, fileExceedsMemoryBytes, 0x22)

	underLimitHash, err := HashFile(context.Background(), underLimitPath)
	if err != nil {
		t.Fatalf("hashing %d-byte file below memory limit %s failed: %v", fileFitsWithinMemoryBytes, constrainedMemoryLimit, err)
	}
	overLimitHash, err := HashFile(context.Background(), overLimitPath)
	if err != nil {
		t.Fatalf("hashing %d-byte file above memory limit %s failed: %v", fileExceedsMemoryBytes, constrainedMemoryLimit, err)
	}

	if underLimitHash == "" || overLimitHash == "" {
		t.Fatal("hashes should not be empty under constrained resources")
	}
	if underLimitHash == overLimitHash {
		t.Fatalf("files with different sizes and content should not hash the same under constrained resources: %s", underLimitHash)
	}
}

func TestHashFile_ConcurrentLargeFilesUnderMemoryLimitHelper(t *testing.T) {
	if os.Getenv("WANDERSORT_HASH_RESOURCE_HELPER") != "1" {
		t.Skip("helper subprocess")
	}

	paths := make([]string, concurrentLargeFileCount)
	for i := range concurrentLargeFileCount {
		paths[i] = helperWritePatternFile(t, fileExceedsMemoryBytes, byte(0x30+i))
	}

	type result struct {
		index int
		hash  string
		err   error
	}

	results := make(chan result, concurrentLargeFileCount)
	var wg sync.WaitGroup
	for i, path := range paths {
		wg.Add(1)
		go func(index int, filePath string) {
			defer wg.Done()
			hash, err := HashFile(context.Background(), filePath)
			results <- result{index: index, hash: hash, err: err}
		}(i, path)
	}
	wg.Wait()
	close(results)

	seen := make(map[string]int, concurrentLargeFileCount)
	for result := range results {
		if result.err != nil {
			t.Fatalf("concurrent hash for file %d (%d bytes, memory limit %s) failed: %v", result.index, fileExceedsMemoryBytes, constrainedMemoryLimit, result.err)
		}
		if result.hash == "" {
			t.Fatalf("concurrent hash for file %d was empty", result.index)
		}
		if previous, exists := seen[result.hash]; exists {
			t.Fatalf("concurrent hashes collided for files %d and %d: %s", previous, result.index, result.hash)
		}
		seen[result.hash] = result.index
	}

	if len(seen) != concurrentLargeFileCount {
		t.Fatalf("expected %d successful concurrent hashes, got %d", concurrentLargeFileCount, len(seen))
	}
}

// A hash stops between reads once its context ends.
func TestHashFileStopsWhenCancelled(t *testing.T) {
	path := helperWritePatternFile(t, 4<<20, 0x11)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := HashFile(ctx, path); !errors.Is(err, context.Canceled) {
		t.Errorf("HashFile after cancel = %v, want context.Canceled", err)
	}
}

// Both hashes are the standard ones, so a value another tool reports for the
// same bytes compares equal.
func TestRunStoresStandardHashes(t *testing.T) {
	d := dbtest.New(t)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.AAE"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	dbtest.SeedFile(t, d, 1, root, "a.AAE", 5)
	got := runHashes(t, d)
	want := []sums{{
		md5:    "md5:5d41402abc4b2a76b9719d911017c592",
		sha256: "sha256:2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824",
	}}
	if !slices.Equal(got, want) {
		t.Errorf("hashes = %v, want %v", got, want)
	}
}

// A published pair: different bytes, one MD5. The scan tells them apart.
func TestRunTellsMD5TwinsApart(t *testing.T) {
	content, err := hex.DecodeString("d131dd02c5e6eec4693d9a0698aff95c2fcab58712467eab4004583eb8fb7f89" +
		"55ad340609f4b30283e488832571415a085125e8f7cdc99fd91dbdf280373c5b" +
		"d8823e3156348f5bae6dacd436c919c6dd53e2b487da03fd02396306d248cda0" +
		"e99f33420f577ee8ce54b67080a80d1ec69821bcb6a8839396f9652b6ff72a70")
	if err != nil {
		t.Fatal(err)
	}
	d := dbtest.New(t)
	root := t.TempDir()
	for i, name := range []string{"a.AAE", "b.AAE"} {
		if i == 1 {
			for _, at := range []int{19, 45, 59, 83, 109, 123} {
				content[at] ^= 0x80
			}
		}
		if err := os.WriteFile(filepath.Join(root, name), content, 0o644); err != nil {
			t.Fatal(err)
		}
		dbtest.SeedFile(t, d, int64(i+1), root, name, int64(len(content)))
	}
	got := runHashes(t, d)
	const md5OfBoth = "md5:79054025255fb1a26e4bc422aef54eb4"
	if len(got) != 2 || got[0].md5 != md5OfBoth || got[1].md5 != md5OfBoth || got[0].sha256 == got[1].sha256 {
		t.Errorf("hashes = %v; want MD5 %s twice and two SHA-256s", got, md5OfBoth)
	}
}

// runHashes reads every seeded file and returns their stored hashes by id.
func runHashes(t *testing.T, d *db.DB) []sums {
	t.Helper()
	if _, err := mustNew(t, d, installtest.Exiftool(t), 1).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := d.Writer.Flush(); err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		MD5    string `db:"file_hash"`
		SHA256 string `db:"file_sha256"`
	}
	if err := d.SQL.Select(&rows, `SELECT file_hash, file_sha256 FROM file_metadata ORDER BY file_id`); err != nil {
		t.Fatal(err)
	}
	var out []sums
	for _, r := range rows {
		out = append(out, sums{md5: r.MD5, sha256: r.SHA256})
	}
	return out
}

// Apple's id for a Live Photo is stored from its photo and its video alike; a
// file read and found to have none is told from one never asked.
func TestRunStoresTheLivePhotoID(t *testing.T) {
	const id = "0A1B2C3D-0000-4000-8000-00000000000F"
	d := dbtest.New(t)
	root := t.TempDir()
	for i, f := range []struct {
		name  string
		bytes []byte
	}{{"photo.jpg", appleJPEG(id)}, {"video.mov", appleMOV(id)}, {"plain.jpg", []byte("bytes")}, {"edit.AAE", []byte("bytes")}} {
		if err := os.WriteFile(filepath.Join(root, f.name), f.bytes, 0o644); err != nil {
			t.Fatal(err)
		}
		dbtest.SeedFile(t, d, int64(i+1), root, f.name, int64(len(f.bytes)))
	}
	if _, err := d.SQL.Exec(`UPDATE file_registry SET media_type = 'SIDECAR' WHERE file_name = 'edit.AAE'`); err != nil {
		t.Fatal(err)
	}
	runHashes(t, d)
	var got []*string
	if err := d.SQL.Select(&got, `SELECT live_photo_id FROM file_metadata ORDER BY file_id`); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{id, id, "", ""} {
		if len(got) != 4 || got[i] == nil || *got[i] != want {
			t.Fatalf("live_photo_id of file %d of %d is not %q", i+1, len(got), want)
		}
	}
}

// Files an earlier version read are asked for their id once, when a scan finds
// them again: only those an iPhone may have made, and without reading them whole.
func TestRunAsksFilesReadBeforeForTheLivePhotoID(t *testing.T) {
	const id = "0A1B2C3D-0000-4000-8000-00000000000F"
	d := dbtest.New(t)
	root := t.TempDir()
	files := []struct {
		name  string
		bytes []byte // nil: not there now
		set   string // of file_registry and file_metadata, as the scan before left them
		want  string // NULL while not asked
	}{
		{"photo.jpg", appleJPEG(id), `exif_make = 'Apple'`, id},
		{"video.mov", appleMOV(id), `exif_make = NULL`, id}, // shared, its make lost
		{"plain.jpg", []byte("bytes"), `exif_make = 'Apple'`, ""},
		{"camera.jpg", appleJPEG(id), `exif_make = 'Canon'`, "NULL"},
		{"gone.jpg", nil, `exif_make = 'Apple'`, "NULL"},
		{"copied.jpg", appleJPEG(id), `exif_make = 'Apple'`, "NULL"},
		{"elsewhere.jpg", appleJPEG(id), `exif_make = 'Apple'`, "NULL"},
	}
	for i, f := range files {
		if f.bytes != nil {
			if err := os.WriteFile(filepath.Join(root, f.name), f.bytes, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		dbtest.SeedFile(t, d, int64(i+1), root, f.name, 1)
		if _, err := d.SQL.Exec(`INSERT INTO file_metadata (file_id, file_hash) VALUES (?, ?)`, i+1, f.name); err != nil {
			t.Fatal(err)
		}
		if _, err := d.SQL.Exec(`UPDATE file_metadata SET `+f.set+` WHERE file_id = ?`, i+1); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.SQL.Exec(`UPDATE file_registry SET last_seen_scan = CASE file_name WHEN 'elsewhere.jpg' THEN 4 ELSE 5 END,
		placed = file_name = 'copied.jpg', file_extension = substr(file_name, -4)`); err != nil {
		t.Fatal(err)
	}
	run := func() (asked int) {
		t.Helper()
		e := mustNew(t, d, installtest.Exiftool(t), 2)
		e.LastScan = 4
		var mu sync.Mutex
		e.Progress = func(h Handled) {
			mu.Lock()
			defer mu.Unlock()
			asked = h.Total
			if h.Content != "" {
				t.Errorf("%s, not read again, has the content %q", h.File, h.Content)
			}
		}
		if read, err := e.Run(context.Background()); err != nil || read != 0 {
			t.Fatalf("Run = %d, %v; want no file read", read, err)
		}
		return asked
	}
	if asked := run(); asked != 4 {
		t.Errorf("asked %d files, want the 4 this scan found that an iPhone may have made", asked)
	}
	for i, f := range files {
		var got, hash string
		if err := d.SQL.QueryRow(`SELECT COALESCE(live_photo_id, 'NULL'), file_hash FROM file_metadata WHERE file_id = ?`, i+1).Scan(&got, &hash); err != nil {
			t.Fatal(err)
		}
		if got != f.want || hash != f.name {
			t.Errorf("%s: id %q, hash %q; want id %q and the hash it had", f.name, got, hash, f.want)
		}
	}
	if asked := run(); asked != 1 {
		t.Errorf("the next scan asks %d files, want only the one it couldn't", asked)
	}
	var failures int
	if err := d.SQL.Get(&failures, `SELECT count(*) FROM errors`); err != nil || failures != 0 {
		t.Errorf("%d files count as not read (%v), want none: they were", failures, err)
	}
}

// appleJPEG is a JPEG header holding an iPhone's maker note with id alone.
func appleJPEG(id string) []byte {
	be := binary.BigEndian
	entry := func(tag, kind uint16, n, value uint32) []byte {
		return be.AppendUint32(be.AppendUint32(be.AppendUint16(be.AppendUint16(nil, tag), kind), n), value)
	}
	const ascii, long, undefined = 2, 4, 7
	text := append([]byte(id), 0)
	note := append([]byte("Apple iOS\x00\x00\x01MM\x00\x01"), entry(0x11, ascii, uint32(len(text)), 32)...)
	note = append(append(note, 0, 0, 0, 0), text...)

	tiff := append([]byte("MM\x00\x2a\x00\x00\x00\x08\x00\x02"), entry(0x10f, ascii, 6, 38)...)
	tiff = append(append(tiff, entry(0x8769, long, 1, 44)...), 0, 0, 0, 0)
	tiff = append(tiff, "Apple\x00\x00\x01"...)
	tiff = append(append(tiff, entry(0x927c, undefined, uint32(len(note)), 62)...), 0, 0, 0, 0)
	exif := append(append([]byte("Exif\x00\x00"), tiff...), note...)
	jpeg := be.AppendUint16([]byte("\xff\xd8\xff\xe1"), uint16(len(exif)+2))
	return append(append(jpeg, exif...), "\xff\xd9"...)
}

// box is a QuickTime atom: its length, its name, then body.
func box(name string, body ...string) string {
	b := strings.Join(body, "")
	return string(binary.BigEndian.AppendUint32(nil, uint32(len(b)+8))) + name + b
}

// turnedMOV is a QuickTime file of one 1920x1080 video track, with the first two
// rows of the matrix it is shown through.
func turnedMOV(a, b, c, d int32) []byte {
	const one = 1 << 16 // 16.16 fixed point
	var tkhd []byte
	for _, v := range []int32{0, 0, 0, 1, 0, 0, 0, 0, 0, 0, a * one, b * one, 0, c * one, d * one, 0, 0, 0, 1 << 30, 1920 * one, 1080 * one} {
		tkhd = binary.BigEndian.AppendUint32(tkhd, uint32(v))
	}
	return []byte(box("ftyp", "qt  \x00\x00\x00\x00qt  ") + box("moov", box("trak",
		box("tkhd", string(tkhd)),
		box("mdia", box("hdlr", strings.Repeat("\x00", 4), "mhlrvide", strings.Repeat("\x00", 13))))))
}

// A scan asks a video how it is turned, and keeps the orientation that shows it so.
func TestRunKeepsHowAVideoIsTurned(t *testing.T) {
	d, root := dbtest.New(t), t.TempDir()
	files := []struct {
		name string
		mov  []byte
		want int
	}{
		{"lying.mov", turnedMOV(1, 0, 0, 1), 1},
		{"upright.mov", turnedMOV(0, 1, -1, 0), 6}, // a phone held upright
		{"other-way.mov", turnedMOV(0, -1, 1, 0), 8},
	}
	for i, f := range files {
		if err := os.WriteFile(filepath.Join(root, f.name), f.mov, 0o644); err != nil {
			t.Fatal(err)
		}
		dbtest.SeedFile(t, d, int64(i+1), root, f.name, int64(len(f.mov)))
		if _, err := d.SQL.Exec(`UPDATE file_registry SET media_type = ? WHERE id = ?`, classifier.MediaTypeVideo, i+1); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := mustNew(t, d, installtest.Exiftool(t), 1).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	for i, f := range files {
		var got struct{ Width, Height, Orientation int }
		if err := d.SQL.Get(&got, `SELECT COALESCE(exif_image_width, 0) AS width, COALESCE(exif_image_height, 0) AS height,
			COALESCE(exif_orientation, 0) AS orientation FROM file_metadata WHERE file_id = ?`, i+1); err != nil {
			t.Fatal(err)
		}
		if got.Width != 1920 || got.Height != 1080 || got.Orientation != f.want {
			t.Errorf("%s: recorded %+v, want 1920x1080 with orientation %d", f.name, got, f.want)
		}
	}
}

// A HEIC keeps its turn when its EXIF is stripped (sips from a JPEG of 64x32 with
// orientation 6, then exiftool -all=).
func TestRunKeepsHowAStrippedHEICIsTurned(t *testing.T) {
	d, root := dbtest.New(t), t.TempDir()
	heic, err := os.ReadFile("testdata/stripped.heic")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.heic"), heic, 0o644); err != nil {
		t.Fatal(err)
	}
	dbtest.SeedFile(t, d, 1, root, "a.heic", int64(len(heic)))
	if _, err := mustNew(t, d, installtest.Exiftool(t), 1).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := d.SQL.Get(&got, `SELECT exif_image_width || 'x' || exif_image_height || ' ' || exif_orientation FROM file_metadata`); err != nil || got != "64x32 6" {
		t.Errorf("recorded %q, %v; want 64x32 with orientation 6", got, err)
	}
}

// appleMOV is a QuickTime file with no track, holding id as an iPhone writes it.
func appleMOV(id string) []byte {
	return []byte(box("ftyp", "qt  \x00\x00\x00\x00qt  ") + box("moov", box("meta",
		box("hdlr", strings.Repeat("\x00", 8), "mdta", strings.Repeat("\x00", 13)),
		box("keys", "\x00\x00\x00\x00\x00\x00\x00\x01", box("mdta", "com.apple.quicktime.content.identifier")),
		box("ilst", box("\x00\x00\x00\x01", box("data", "\x00\x00\x00\x01\x00\x00\x00\x00", id))))))
}

// The long videos still to read are told as the run starts, and counted down as each ends, one that fails too.
func TestProgressCountsTheHugeVideosLeft(t *testing.T) {
	d, root := dbtest.New(t), t.TempDir()
	const gb = 1_000_000_000
	for i, f := range []struct {
		name, media string
		size        int64
	}{
		{"a.mov", classifier.MediaTypeVideo, 3 * gb}, // none is there, so each fails at once
		{"b.mov", classifier.MediaTypeVideo, 2 * gb},
		{"c.tif", classifier.MediaTypeImage, gb},
		{"d.mov", classifier.MediaTypeVideo, 1},
	} {
		dbtest.SeedFile(t, d, int64(i+1), root, f.name, f.size)
		if _, err := d.SQL.Exec(`UPDATE file_registry SET media_type = ? WHERE id = ?`, f.media, i+1); err != nil {
			t.Fatal(err)
		}
	}
	e := mustNew(t, d, installtest.Exiftool(t), 1)
	type left struct {
		videos int
		bytes  int64
	}
	var heard []left
	e.Progress = func(h Handled) { heard = append(heard, left{h.HugeVideos, h.HugeBytes}) }
	if _, err := e.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if want := []left{{2, 5 * gb}, {1, 2 * gb}, {0, 0}, {0, 0}, {0, 0}}; !slices.Equal(heard, want) {
		t.Errorf("large videos left = %v, want %v", heard, want)
	}
}
