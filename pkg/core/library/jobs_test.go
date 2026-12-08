package library

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/core/execute"
	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/core/workflow"
	"github.com/jammutkarsh/wandersort/pkg/install/installtest"
	"github.com/jammutkarsh/wandersort/pkg/path"
)

// writeSources makes each file (slash-separated, under base) with bytes of its
// own, last modified at when.
func writeSources(t *testing.T, base string, when time.Time, rels ...string) {
	t.Helper()
	for _, rel := range rels {
		p := filepath.Join(base, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("bytes of "+rel), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
	}
}

// libraryFiles is every file copied into the library, relative to it, slash-separated.
func libraryFiles(t *testing.T, s *Session) []string {
	t.Helper()
	var got []string
	err := filepath.WalkDir(s.OutputDir(), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && filepath.Ext(p) == ".jpg" {
			rel, _ := filepath.Rel(s.OutputDir(), p)
			got = append(got, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// A folder ignored after its files were planned leaves the plan when the next
// plan is made, not before: a scan that stops before its plan step leaves the
// plan, and the Organise edits made on it, as they were, and the copy after
// applies those edits and leaves the ignored files out.
func TestStoppedScanKeepsEditsAfterAnIgnore(t *testing.T) {
	ctx := context.Background()
	exiftool := installtest.Exiftool(t)
	s := testSession(t)
	r := path.New()
	base, err := r.RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeSources(t, base, time.Date(2024, 6, 3, 12, 0, 0, 0, time.UTC), "keep/a.jpg")
	writeSources(t, base, time.Date(2020, 1, 5, 12, 0, 0, 0, time.UTC), "Screenshots/b.jpg")
	deps := workflow.Deps{
		Exiftool: func(context.Context) (string, error) { return exiftool, nil },
		Location: noPlaces,
	}
	if _, err := s.Scan(ctx, []string{base}, false, deps); err != nil {
		t.Fatal(err)
	}

	rv, err := s.Review(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var day *vfs.Node
	for _, year := range rv.Tree() {
		if year.Name == "2024" {
			day = &year.Children[0].Children[0]
		}
	}
	if day == nil || day.Fixed() {
		t.Fatalf("no day folder under 2024 in %+v", rv.Tree())
	}
	if _, err := rv.Apply(vfs.Edit{Op: vfs.OpRename, Node: day.ID, To: "Trip"}); err != nil {
		t.Fatal(err)
	}
	settings := s.Settings()
	if _, err := settings.IgnoreFolder(r, filepath.Join(base, "Screenshots")); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSettings(ctx, settings, noPlaces); err != nil {
		t.Fatal(err)
	}

	writeSources(t, base, time.Date(2024, 7, 1, 12, 0, 0, 0, time.UTC), "later/c.jpg")
	stopped := workflow.Deps{
		Exiftool: func(context.Context) (string, error) { return "", errors.New("download failed") },
		Location: noPlaces,
	}
	if _, err := s.Scan(ctx, []string{base}, false, stopped); err == nil {
		t.Fatal("a scan without exiftool finished; want it stopped before its plan")
	}
	if res, err := s.Copy(ctx, execute.Options{}); err != nil || res.Done != 1 {
		t.Fatalf("copy = %+v, %v; want the one file not ignored copied", res.Report, err)
	}
	if got := libraryFiles(t, s); len(got) != 1 || filepath.Base(filepath.Dir(got[0])) != "Trip" {
		t.Errorf("library holds %v; want only a.jpg, in the folder renamed Trip", got)
	}
}
