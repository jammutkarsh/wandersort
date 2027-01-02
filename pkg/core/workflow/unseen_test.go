//go:build !windows

package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/jammutkarsh/wandersort/pkg/install/installtest"
	"github.com/jammutkarsh/wandersort/pkg/location"
	"github.com/jammutkarsh/wandersort/pkg/path"
)

// A folder the walk can't open is named in the result: nothing in it was
// added, and a card wiped on the word of a clean run would take it along.
func TestScanReportsWhatItCouldNotOpen(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens a folder whatever its permissions")
	}
	root := t.TempDir()
	shut := filepath.Join(root, "shut")
	if err := os.Mkdir(shut, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(shut, 0o700) })
	real, err := path.New().RealPath(root)
	if err != nil {
		t.Fatal(err)
	}

	wf, _ := newTestWorkflow(t)
	res := Result{Roots: []string{real}}
	for _, phase := range wf.workflowPhases(&res, false) {
		if phase.kind == workflowPhaseScan {
			if _, err := phase.run(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
	}
	if want := []string{filepath.Join(real, "shut")}; !slices.Equal(res.Unseen, want) {
		t.Errorf("Unseen = %v, want %v", res.Unseen, want)
	}
}

// A file found but not read is named in the result, each time it fails again
// and in a scan stopped after it failed; one a stop left unreached is not, nor
// is a file of another folder, even when this scan found nothing at all.
func TestScanNamesTheFilesItCouldNotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file whatever its permissions")
	}
	exiftool := installtest.Exiftool(t)
	base, err := path.New().RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	card, other, empty := filepath.Join(base, "card"), filepath.Join(base, "other"), filepath.Join(base, "empty")
	for _, dir := range []string{card, other, empty} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(file string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(file, []byte("bytes of "+file), mode); err != nil {
			t.Fatal(err)
		}
	}
	shut := filepath.Join(card, "shut.jpg")
	write(shut, 0)
	write(filepath.Join(other, "a.jpg"), 0o644)

	wf, _ := newTestWorkflow(t)
	ready := Deps{
		Exiftool: func(context.Context) (string, error) { return exiftool, nil },
		Location: func(context.Context) (*location.Resolver, error) { return nil, nil },
	}
	scan := func(ctx context.Context, when string, deps Deps, root string, want ...string) Result {
		t.Helper()
		wf.deps = deps
		res, err := wf.RunScan(ctx, []string{root}, false)
		if stopped := ctx.Err() != nil; stopped != errors.Is(err, context.Canceled) || (!stopped && err != nil) {
			t.Fatalf("%s: err = %v, want stopped %v", when, err, stopped)
		}
		if !slices.Equal(res.NotRead, want) {
			t.Errorf("%s: NotRead = %v, want %v", when, res.NotRead, want)
		}
		return res
	}

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	stopOnRead := ready
	stopOnRead.OnProgress = func(p Progress) {
		if p.Phase == PhaseRead && p.File != "" {
			stop()
		}
	}
	scan(ctx, "stopped once it failed", stopOnRead, card, shut)

	bg := context.Background()
	if res := scan(bg, "failed again", ready, card, shut); res.Pending != 0 || res.LeftBehind != 1 {
		t.Errorf("nothing readable: Pending %d, LeftBehind %d; want 0 and 1", res.Pending, res.LeftBehind)
	}
	if res := scan(bg, "another folder", ready, other); res.Pending != 1 || res.LeftBehind != 1 {
		t.Errorf("another folder: Pending %d, LeftBehind %d; want 1 and 1", res.Pending, res.LeftBehind)
	}
	write(filepath.Join(card, "new.jpg"), 0o644)
	ctx, stop = context.WithCancel(bg)
	stopBeforeRead := ready
	stopBeforeRead.Exiftool = func(ctx context.Context) (string, error) { stop(); return "", ctx.Err() }
	scan(ctx, "stopped before reading", stopBeforeRead, card, shut)
	scan(bg, "an empty folder", ready, empty)

	if err := os.Chmod(shut, 0o644); err != nil {
		t.Fatal(err)
	}
	if res := scan(bg, "readable again", ready, card); res.Pending != 3 || res.LeftBehind != 0 {
		t.Errorf("readable again: Pending %d, LeftBehind %d; want 3 and 0", res.Pending, res.LeftBehind)
	}
}
