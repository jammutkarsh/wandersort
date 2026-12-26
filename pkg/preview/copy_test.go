package preview

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The size cap is what keeps a peek at a 600GB folder from filling the disk,
// so it gets the one check: copying stops once maxBytes is reached.
func TestCopyFilesStopsAtMaxBytes(t *testing.T) {
	src := t.TempDir()
	dest := filepath.Join(t.TempDir(), "preview")

	var paths []string
	for _, name := range []string{"a.jpg", "b.jpg", "c.jpg"} {
		p := filepath.Join(src, name)
		if err := os.WriteFile(p, make([]byte, 100), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}

	// 150 bytes admits the first file, then the second (the cap is checked
	// before each copy, not after), and stops before the third
	copied, err := copyFiles(context.Background(), paths, dest, 150)
	if err != nil {
		t.Fatalf("copyFiles: %v", err)
	}
	if copied != 2 {
		t.Errorf("copied = %d, want 2", copied)
	}

	entries, err := os.ReadDir(dest)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Errorf("dest holds %d files, want 2", len(entries))
	}
}

// A photo that is gone doesn't keep the rest of its folder from being looked
// at, and is there again in the next peek once it is back. With every photo
// gone there is nothing to open.
func TestCopyLeavesOutPhotosThatAreGone(t *testing.T) {
	useRoot(t)
	src := t.TempDir()
	var photos []string
	for _, name := range []string{"a.jpg", "b.jpg", "c.jpg"} {
		photos = append(photos, filepath.Join(src, name))
	}
	put := func(names ...string) {
		t.Helper()
		for _, name := range names {
			if err := os.WriteFile(filepath.Join(src, name), []byte(name), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	shows := func(want ...string) {
		t.Helper()
		dir, err := Copy(context.Background(), "lib", photos)
		if err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, e := range entries {
			got = append(got, e.Name())
		}
		if !slices.Equal(got, want) {
			t.Errorf("the preview shows %v, want %v", got, want)
		}
	}

	if dir, err := Copy(context.Background(), "lib", photos); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("with every photo gone: %q, %v; want the missing file's error", dir, err)
	}
	put("b.jpg", "c.jpg")
	shows("b.jpg", "c.jpg")
	put("a.jpg")
	shows("a.jpg", "b.jpg", "c.jpg")
}

// Of two photos of one name only the first is copied, so the second doesn't
// bring the size limit nearer: the copy goes on to photos the look before it
// must have reached, a gone one among them.
func TestPlannedReachesEveryPhotoCopied(t *testing.T) {
	src := t.TempDir()
	var photos []string
	for _, rel := range []string{"100/a.mov", "101/a.mov", "102/gone.jpg", "102/b.jpg", "102/c.jpg", "102/d.jpg"} {
		p := filepath.Join(src, filepath.FromSlash(rel))
		photos = append(photos, p)
		if rel == "102/gone.jpg" {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, 130), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const limit = 250
	pick, _, _ := planned(photos, limit)
	dest := filepath.Join(t.TempDir(), "preview")
	if _, err := copyFiles(context.Background(), pick, dest, limit); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.mov", "b.jpg"} {
		if _, err := os.Stat(filepath.Join(dest, name)); err != nil {
			t.Error(err)
		}
	}
}

// TestCopyFilesStopsOnCanceledContext covers the ctx.Err() check between files
// — a canceled context stops the copy loop rather than running to completion.
func TestCopyFilesStopsOnCanceledContext(t *testing.T) {
	src := t.TempDir()
	dest := filepath.Join(t.TempDir(), "preview")
	p := filepath.Join(src, "a.jpg")
	if err := os.WriteFile(p, make([]byte, 10), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	copied, err := copyFiles(ctx, []string{p}, dest, maxPreviewBytes)
	if err == nil {
		t.Fatal("expected the canceled context's error")
	}
	if copied != 0 {
		t.Errorf("copied = %d, want 0 before any file is touched", copied)
	}
}
