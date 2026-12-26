package library

import (
	"context"
	"errors"
	"image"
	"image/jpeg"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/core/execute"
	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/core/workflow"
	"github.com/jammutkarsh/wandersort/pkg/install/installtest"
	"github.com/jammutkarsh/wandersort/pkg/logger"
	"github.com/jammutkarsh/wandersort/pkg/path"
	"github.com/jammutkarsh/wandersort/pkg/volume"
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
	if err := s.SaveSettings(ctx, s.OutputDir(), s.Settings(), settings, noPlaces, false); err != nil {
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

// A rule's folder on a network share that never answers holds neither the
// scan nor a quit: the scan stops looking once the session shuts down, and
// Shutdown returns.
func TestShutdownNeverWaitsOnAHungRuleFolder(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg, err := config.New()
	if err != nil {
		t.Fatal(err)
	}
	// no t.Cleanup(Close): if the break hangs, a cleanup would hang with it
	s := New(cfg, logger.NewNoopLogger(), nil)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	share, photos := t.TempDir(), t.TempDir()
	settings := s.Settings()
	if _, err := settings.IgnoreFolder(path.New(), share); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSettings(ctx, s.OutputDir(), s.Settings(), settings, noPlaces, false); err != nil {
		t.Fatal(err)
	}
	hung := make(chan struct{})
	defer close(hung)
	asked := make(chan struct{}, 1)
	deps := workflow.Deps{
		Spell: func(string) (string, error) {
			select {
			case asked <- struct{}{}:
			default:
			}
			<-hung
			return "", errors.New("the share went away")
		},
		Exiftool: func(context.Context) (string, error) { return "", errors.New("not needed") },
		Location: noPlaces,
	}
	go func() { _, _ = s.Scan(ctx, []string{photos}, false, deps) }()
	<-asked
	shut := make(chan struct{})
	go func() { s.Shutdown(); close(shut) }()
	select {
	case <-shut:
	case <-time.After(2 * time.Second):
		t.Fatal("Shutdown waited on a rule folder that never answers")
	}
}

// A rule folder that never answers costs the other rules nothing: a folder
// ignored and since renamed in letter case (on a drive that folds case) stays
// ignored through the plan and the copy, with a hung share's rule before it.
func TestAHungRuleFolderKeepsTheOthersApplying(t *testing.T) {
	ctx := context.Background()
	exiftool := installtest.Exiftool(t)
	s := testSession(t)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	r := path.New()
	base, err := r.RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeSources(t, base, time.Date(2024, 6, 3, 12, 0, 0, 0, time.UTC), "keep/a.jpg", "Junk/b.jpg")
	share := path.ToSourcePath(filepath.Join(base, "share")) // a network share, hung
	settings := s.Settings()
	settings.FolderRules = []config.FolderRule{{Source: share}}
	if _, err := settings.IgnoreFolder(r, filepath.Join(base, "Junk")); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSettings(ctx, s.OutputDir(), s.Settings(), settings, noPlaces, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(base, "Junk"), filepath.Join(base, "junk")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "Junk")); err != nil {
		t.Skip("this drive tells letter case apart: the renamed folder is another folder")
	}
	hung := make(chan struct{})
	defer close(hung)
	deps := workflow.Deps{
		Spell: func(dir string) (string, error) {
			if path.ToSourcePath(dir) == share {
				<-hung
			}
			return config.DiskSpelling(dir)
		},
		Exiftool: func(context.Context) (string, error) { return exiftool, nil },
		Location: noPlaces,
	}
	if _, err := s.Scan(ctx, []string{base}, false, deps); err != nil {
		t.Fatal(err)
	}
	if p, err := s.CopyPlan(ctx); err != nil || p.Files != 1 {
		t.Errorf("CopyPlan = %+v, %v; want only the file outside the ignored folder planned", p, err)
	}
	if res, err := s.Copy(ctx, execute.Options{}); err != nil || res.Done != 1 {
		t.Errorf("copy = %+v, %v; want only that file copied", res.Report, err)
	}
	if got := libraryFiles(t, s); len(got) != 1 || filepath.Base(got[0]) != "a.jpg" {
		t.Errorf("library holds %v; want only a.jpg", got)
	}
}

// A scan names the folders it skipped as ignored: a rule names a path, so
// another card mounted at that path is skipped too, and its owner must hear so.
func TestScanNamesTheIgnoredFoldersItSkipped(t *testing.T) {
	ctx := context.Background()
	exiftool := installtest.Exiftool(t)
	s := testSession(t)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	r := path.New()
	base, err := r.RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeSources(t, base, time.Date(2024, 6, 3, 12, 0, 0, 0, time.UTC), "keep/a.jpg", "Junk/b.jpg")
	settings := s.Settings()
	if _, err := settings.IgnoreFolder(r, filepath.Join(base, "Junk")); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSettings(ctx, s.OutputDir(), s.Settings(), settings, noPlaces, false); err != nil {
		t.Fatal(err)
	}
	deps := workflow.Deps{
		Exiftool: func(context.Context) (string, error) { return exiftool, nil },
		Location: noPlaces,
	}
	res, err := s.Scan(ctx, []string{base}, false, deps)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(base, "Junk")}; !slices.Equal(res.Ignored, want) {
		t.Errorf("Ignored = %v, want %v", res.Ignored, want)
	}
}

// A preview re-plans only when the save would, and writes nothing.
func TestPreviewSettingsReplansOnlyWhenTheSaveWould(t *testing.T) {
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
	saved := s.Settings()

	ignore := func(st *config.Settings) error {
		_, err := st.IgnoreFolder(r, filepath.Join(base, "Screenshots"))
		return err
	}
	if p, err := s.PreviewSettings(ctx, ignore, noPlaces); err != nil || p.Replans || p.Tree != nil {
		t.Fatalf("preview of an ignore = %+v, %v; want no re-plan", p, err)
	}

	layout := func(st *config.Settings) error {
		st.Rules = []string{vfs.RuleDate}
		return nil
	}
	p, err := s.PreviewSettings(ctx, layout, noPlaces)
	if err != nil || !p.Replans || len(p.Tree) == 0 {
		t.Fatalf("preview of a layout change = %+v, %v; want the re-planned tree", p, err)
	}
	onDisk, err := config.LoadSettings(ctx, s.DB())
	if err != nil {
		t.Fatal(err)
	}
	if !s.Settings().Equal(saved) || !onDisk.Equal(saved) {
		t.Error("PreviewSettings changed the library's settings")
	}
}

// The planned one of two identical photos is deleted: the copy fails it, and
// what the failure advises is what gets the other one copied. A scan of the
// other's folder alone doesn't.
func TestAdviceForADeletedPhotoWithAnotherCopy(t *testing.T) {
	ctx := context.Background()
	exiftool := installtest.Exiftool(t)
	deps := workflow.Deps{
		Exiftool: func(context.Context) (string, error) { return exiftool, nil },
		Location: noPlaces,
	}
	for _, tc := range []struct{ name, deleted, rescan string }{
		{"its folder still there", "trip/photo.jpg", "trip"},
		{"its folder gone too, the one above scanned", "trip", "."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testSession(t)
			base, err := path.New().RealPath(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if volume.Proven(base) == "" {
				t.Skip("this disk's id proves nothing")
			}
			when := time.Date(2024, 6, 3, 12, 0, 0, 0, time.UTC)
			writeSources(t, base, when, "trip/photo.jpg", "backup/photo (1).jpg")
			if err := os.WriteFile(filepath.Join(base, "backup", "photo (1).jpg"), []byte("bytes of trip/photo.jpg"), 0o644); err != nil {
				t.Fatal(err)
			}
			scan := func(dir string) {
				t.Helper()
				if _, err := s.Scan(ctx, []string{filepath.Join(base, dir)}, false, deps); err != nil {
					t.Fatal(err)
				}
			}
			fails := func() {
				t.Helper()
				res, err := s.Copy(ctx, execute.Options{})
				if err != nil {
					t.Fatal(err)
				}
				reasons := res.Failures.ByReason()
				const advice = "Add the folder it was deleted from again"
				if res.Failed != 1 || len(reasons) != 1 || !strings.HasPrefix(reasons[0].Next, advice) {
					t.Fatalf("copy = %+v, failures %+v; want 1, advised %q", res.Report, reasons, advice)
				}
			}
			scan(".")
			if err := os.RemoveAll(filepath.Join(base, filepath.FromSlash(tc.deleted))); err != nil {
				t.Fatal(err)
			}
			fails()
			scan("backup")
			fails()
			scan(tc.rescan)
			if res, err := s.Copy(ctx, execute.Options{}); err != nil || res.Done != 1 || res.Failed != 0 {
				t.Errorf("after the advice: copy = %+v, %v; want the other photo copied", res.Report, err)
			}
		})
	}
}

// Two memory cards mounted in turn at one path, each with a photo of one name
// taken within minutes and its own edit: the plan ends, and every file is
// copied in whole, each edit beside its own photo. Only the volume the first
// card's files were read from is made up.
func TestTwoCardsAtOnePathAreAllCopied(t *testing.T) {
	ctx := context.Background()
	exiftool := installtest.Exiftool(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg, err := config.New()
	if err != nil {
		t.Fatal(err)
	}
	// no t.Cleanup(Close): if the plan never ends, a cleanup would wait on it
	s := New(cfg, logger.NewNoopLogger(), nil)
	mount, err := path.New().RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	insert := func(card string) {
		t.Helper()
		photo := filepath.Join(mount, "IMG_0001.JPG")
		if err := os.RemoveAll(photo); err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(photo)
		if err != nil {
			t.Fatal(err)
		}
		if err := jpeg.Encode(f, image.NewGray(image.Rect(0, 0, 8, 8)), nil); err != nil {
			t.Fatal(err)
		}
		f.Close()
		taken := map[string]string{"a": "2024:06:03 10:00:00", "b": "2024:06:03 10:02:00"}[card]
		if out, err := exec.Command(exiftool, "-overwrite_original", "-Model=<device>", "-Artist=card "+card, "-DateTimeOriginal="+taken, photo).CombinedOutput(); err != nil {
			t.Fatalf("tag the test photo: %v: %s", err, out)
		}
		if err := os.WriteFile(filepath.Join(mount, "IMG_0001.AAE"), []byte("edit of card "+card), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	deps := workflow.Deps{
		Exiftool: func(context.Context) (string, error) { return exiftool, nil },
		Location: noPlaces,
	}
	scan := func() {
		t.Helper()
		scanned := make(chan error, 1)
		go func() {
			_, err := s.Scan(ctx, []string{mount}, false, deps)
			scanned <- err
		}()
		select {
		case err := <-scanned:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("the plan never ends")
		}
	}
	read := func(p string) string {
		t.Helper()
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	want := map[string]string{} // each edit → its photo
	insert("a")
	want["edit of card a"] = read(filepath.Join(mount, "IMG_0001.JPG"))
	scan()
	if _, err := s.DB().SQL.ExecContext(ctx, `UPDATE file_registry SET volume_uuid = 'card-a'`); err != nil {
		t.Fatal(err)
	}
	insert("b")
	want["edit of card b"] = read(filepath.Join(mount, "IMG_0001.JPG"))
	scan()

	if _, err := s.Copy(ctx, execute.Options{}); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"IMG_0001.JPG": want["edit of card a"], "IMG_0001.AAE": "edit of card a"} {
		if err := os.WriteFile(filepath.Join(mount, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Copy(ctx, execute.Options{}); err != nil {
		t.Fatal(err)
	}
	photos, err := filepath.Glob(filepath.Join(s.OutputDir(), "2024", "*", "*", "*.JPG"))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, photo := range photos {
		got[read(strings.TrimSuffix(photo, ".JPG")+".AAE")] = read(photo)
	}
	if !maps.Equal(got, want) {
		t.Errorf("the library holds %d photos with their edits (%v), want both cards', each with its own", len(got), photos)
	}
	s.Close()
}
