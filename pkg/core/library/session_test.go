package library

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/core/verify"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/core/execute"
	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/core/workflow"
	"github.com/jammutkarsh/wandersort/pkg/db"
	"github.com/jammutkarsh/wandersort/pkg/db/dbtest"
	"github.com/jammutkarsh/wandersort/pkg/install/installtest"
	"github.com/jammutkarsh/wandersort/pkg/location"
	"github.com/jammutkarsh/wandersort/pkg/lock"
	"github.com/jammutkarsh/wandersort/pkg/logger"
	"github.com/jammutkarsh/wandersort/pkg/path"
)

// testSession is a session over a fresh default library, with $HOME moved to a temp folder.
func testSession(t *testing.T) *Session {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg, err := config.New()
	if err != nil {
		t.Fatal(err)
	}
	s := New(cfg, logger.NewNoopLogger(), testLogFile(t, t.TempDir()))
	t.Cleanup(s.Close) // Windows can't remove an open database
	return s
}

// testLogFile is a log file in dir, closed before the test's temp folders are
// removed: Windows can't remove an open file.
func testLogFile(t *testing.T, dir string) *logger.File {
	t.Helper()
	f := logger.NewFile(dir)
	t.Cleanup(func() { f.Close() })
	return f
}

// A library's rules come back with it, and opening it makes it the most recently used one.
func TestOpenLoadsThatLibrarysSettings(t *testing.T) {
	ctx := context.Background()
	s := testSession(t)
	if err := s.Open(ctx); err != nil {
		t.Fatalf("Open: %v", err)
	}
	want := config.Settings{Rules: []string{"device"}, CollapseLevels: true}
	if err := config.SaveSettings(ctx, s.DB(), want); err != nil {
		t.Fatal(err)
	}
	s.Close()

	// A second session over the same folder, without moving $HOME (which would
	// lose the history the first wrote): only the library says what its rules are.
	cfg, err := config.New()
	if err != nil {
		t.Fatal(err)
	}
	cfg.SetOutput(s.OutputDir())
	next := New(cfg, logger.NewNoopLogger(), nil)
	if err := next.Open(ctx); err != nil {
		t.Fatalf("Open (second session): %v", err)
	}
	defer next.Close()
	if !next.Settings().Equal(want) {
		t.Errorf("settings = %+v, want the library's own %+v", next.Settings(), want)
	}
	if hist := next.Configuration().History(); len(hist) == 0 || hist[0] != cfg.OutputDir() {
		t.Errorf("history = %v, want the library just opened at the front", hist)
	}
}

// The check runs before the lock, so a folder that is not a library gets no
// lock file and no database. The attempt itself is worth a log, so the run's
// log is persisted all the same.
func TestOpenRefusedWritesNothing(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "IMG_0001.JPG"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(&config.Configuration{AppDBPath: filepath.Join(dir, ".wandersort.db")}, logger.NewNoopLogger(), testLogFile(t, t.TempDir()))
	if err := s.Open(context.Background()); err == nil {
		t.Fatal("Open must refuse a folder holding someone else's files")
	}
	if s.LogFile().Path() == "" {
		t.Error("Open must persist the run's log")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("refused folder holds %d entries, want only the user's file", len(entries))
	}
}

// noPlaces stands in for the location database: these libraries name no places.
func noPlaces(context.Context) (*location.Resolver, error) { return nil, nil }

// A setting reaches the library together with the plan built from it; a save
// that fails leaves the library's settings and the session's as they were.
func TestSaveSettings(t *testing.T) {
	for _, tc := range []struct {
		name  string
		saved bool
	}{
		{"saved with the plan", true},
		{"a write that fails keeps the old settings", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := testSession(t)
			if err := s.Open(ctx); err != nil {
				t.Fatal(err)
			}
			if !tc.saved {
				// aborts the save's transaction from inside, where the plan is written
				if _, err := s.DB().SQL.ExecContext(ctx, `CREATE TRIGGER fail_save BEFORE INSERT ON library_settings
					BEGIN SELECT RAISE(ABORT, 'disk gone'); END`); err != nil {
					t.Fatal(err)
				}
			}
			old := s.Settings()
			changed := old
			changed.Rules = []string{"device"}
			// saved off the goroutine that keeps reading, as a UI would
			result := make(chan error, 1)
			go func() { result <- s.SaveSettings(ctx, s.OutputDir(), s.Settings(), changed, noPlaces, false) }()
			var err error
		reading:
			for {
				select {
				case err = <-result:
					break reading
				default:
					_, _ = s.Settings(), s.DB()
				}
			}
			if (err == nil) != tc.saved {
				t.Fatalf("SaveSettings = %v, want saved %v", err, tc.saved)
			}
			want := old
			if tc.saved {
				want = changed
			}
			onDisk, err := config.LoadSettings(ctx, s.DB())
			if err != nil {
				t.Fatal(err)
			}
			if !onDisk.Equal(want) || !s.Settings().Equal(want) {
				t.Errorf("library %v, session %v; want %v in both", onDisk.Rules, s.Settings().Rules, want.Rules)
			}
		})
	}
}

// Ignored folders shape what the next scan records, not the plan: a change to
// them alone is saved without re-planning, so the review's edits stay. A
// change to the layout re-plans, which voids them.
func TestSaveSettingsReplansOnlyForThePlan(t *testing.T) {
	for _, tc := range []struct {
		name      string
		change    func(t *testing.T, s *config.Settings)
		editsKept bool
	}{
		{"an ignored folder", func(t *testing.T, s *config.Settings) {
			if _, err := s.IgnoreFolder(path.New(), t.TempDir()); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"the layout", func(t *testing.T, s *config.Settings) { s.Rules = []string{"device"} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := testSession(t)
			if err := s.Open(ctx); err != nil {
				t.Fatal(err)
			}
			draft := filepath.Join(s.OutputDir(), vfs.DraftFileName)
			if err := os.WriteFile(draft, []byte(`{"seq":1,"op":"drop"}`+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			changed := s.Settings()
			tc.change(t, &changed)
			if err := s.SaveSettings(ctx, s.OutputDir(), s.Settings(), changed, noPlaces, true); err != nil {
				t.Fatal(err)
			}
			onDisk, err := config.LoadSettings(ctx, s.DB())
			if err != nil {
				t.Fatal(err)
			}
			if !onDisk.Equal(changed) || !s.Settings().Equal(changed) {
				t.Errorf("library %+v, session %+v; want %+v in both", onDisk, s.Settings(), changed)
			}
			if edits, err := vfs.CountEdits(s.OutputDir()); err != nil || (edits == 1) != tc.editsKept {
				t.Errorf("review edits left = %d (%v), want kept %v", edits, err, tc.editsKept)
			}
		})
	}
}

// A folder rule names its folder by its full path, as config.FolderSource
// gives it: an empty or relative one would match files already in the
// library, so a save refuses it, the plan's and the settings-only one alike,
// and the library keeps what it had.
func TestSaveSettingsRefusesARuleWithoutAFullPath(t *testing.T) {
	ctx := context.Background()
	for _, rule := range []config.FolderRule{
		{Source: ""},
		{Source: "Wallpapers"},
		{Source: "Wallpapers", SendTo: "Wallpapers"},
		{Source: "/photos/../walls"},
	} {
		s := testSession(t)
		if err := s.Open(ctx); err != nil {
			t.Fatal(err)
		}
		changed := s.Settings()
		changed.FolderRules = []config.FolderRule{rule}
		err := s.SaveSettings(ctx, s.OutputDir(), s.Settings(), changed, noPlaces, false)
		if refusal := (*config.FolderRuleError)(nil); !errors.As(err, &refusal) {
			t.Errorf("rule %+v: SaveSettings = %v, want a FolderRuleError", rule, err)
		}
		if onDisk, err := config.LoadSettings(ctx, s.DB()); err != nil || len(onDisk.FolderRules) > 0 || len(s.Settings().FolderRules) > 0 {
			t.Errorf("rule %+v: library holds %+v (%v), session %+v; want no rule saved", rule, onDisk.FolderRules, err, s.Settings().FolderRules)
		}
	}
}

// A preview on example files changes no setting the session holds, and refuses
// a folder rule a save would refuse.
func TestPreviewExampleOnlyLooks(t *testing.T) {
	ctx := context.Background()
	s := testSession(t)
	saved := config.DefaultSettings()
	saved.HomeTown = "Pune"
	saved.FolderRules = []config.FolderRule{{Source: path.ToSourcePath(t.TempDir())}}
	s.cfg.Settings = copySettings(saved)

	tree, err := s.PreviewExample(ctx, func(edit *config.Settings) error {
		edit.Rules, edit.HomeTown, edit.CollapseLevels = []string{vfs.RuleDevice}, "Goa", false
		edit.FolderRules[0].SendTo = "Walls"
		return nil
	})
	if err != nil || len(tree) != 1 || tree[0].Children[0].Children[0].Level != vfs.RuleDevice {
		t.Fatalf("PreviewExample = %+v, %v; want the example under the edited layout", tree, err)
	}
	if !s.Settings().Equal(saved) {
		t.Errorf("settings after a preview = %+v, want them as saved: %+v", s.Settings(), saved)
	}

	source := saved.FolderRules[0].Source
	for _, rule := range []config.FolderRule{
		{Source: "wallpapers", SendTo: "Walls"},
		{Source: source, SendTo: "2024"},
		{Source: source, SendTo: "a/b"},
		{Source: source, SendTo: "Unsorted"},
	} {
		_, err := s.PreviewExample(ctx, func(edit *config.Settings) error {
			edit.FolderRules = []config.FolderRule{rule}
			return nil
		})
		if refused := (*config.FolderRuleError)(nil); !errors.As(err, &refused) {
			t.Errorf("rule %+v = %v, want a FolderRuleError", rule, err)
		}
	}
}

// gatedPlaces is a places func that says when it is asked, then waits for
// release: a save asked for is then not yet holding the library.
func gatedPlaces() (places func(context.Context) (*location.Resolver, error), asked <-chan struct{}, release func()) {
	ask, free := make(chan struct{}, 1), make(chan struct{})
	var once sync.Once
	return func(context.Context) (*location.Resolver, error) {
		ask <- struct{}{}
		<-free
		return nil, nil
	}, ask, func() { once.Do(func() { close(free) }) }
}

// ignoring is the settings change that ignores dir.
func ignoring(dir string) func(*config.Settings) error {
	return func(s *config.Settings) error {
		_, err := s.IgnoreFolder(path.New(), dir)
		return err
	}
}

// A settings change asked for one library never lands in another: a switch
// made before it is saved, before it is asked for or while it waits, refuses it.
func TestUpdateSettingsStaysWithItsLibrary(t *testing.T) {
	ctx := context.Background()
	for _, meanwhile := range []bool{false, true} {
		s := testSession(t)
		if err := s.Open(ctx); err != nil {
			t.Fatal(err)
		}
		asked, other, skip := s.OutputDir(), filepath.Join(t.TempDir(), "other"), t.TempDir()
		var err error
		if meanwhile {
			places, waiting, release := gatedPlaces()
			saved := make(chan error, 1)
			go func() { saved <- s.UpdateSettings(ctx, asked, ignoring(skip), places, false) }()
			<-waiting
			switchErr := s.Switch(ctx, other)
			release()
			if err = <-saved; switchErr != nil {
				t.Fatal(switchErr)
			}
		} else {
			if err := s.Switch(ctx, other); err != nil {
				t.Fatal(err)
			}
			err = s.UpdateSettings(ctx, asked, ignoring(skip), noPlaces, false)
		}
		if !errors.Is(err, ErrLibraryChanged) {
			t.Errorf("switched while it waited %v: UpdateSettings = %v, want ErrLibraryChanged", meanwhile, err)
		}
		onDisk, err := config.LoadSettings(ctx, s.DB())
		if err != nil {
			t.Fatal(err)
		}
		if len(onDisk.FolderRules)+len(s.Settings().FolderRules) > 0 {
			t.Errorf("switched while it waited %v: the change for %s landed in %s", meanwhile, asked, s.OutputDir())
		}
	}
}

// Two changes asked for at once both land: each is made to the settings as
// they are once its save holds the library, not as they were when asked for.
func TestUpdateSettingsKeepsAChangeMadeMeanwhile(t *testing.T) {
	ctx := context.Background()
	s := testSession(t)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	first, second := t.TempDir(), t.TempDir()
	places, waiting, release := gatedPlaces()
	defer release()
	saved := make(chan error, 1)
	go func() { saved <- s.UpdateSettings(ctx, s.OutputDir(), ignoring(first), places, false) }()
	<-waiting
	if err := s.UpdateSettings(ctx, s.OutputDir(), ignoring(second), noPlaces, false); err != nil {
		t.Fatal(err)
	}
	release()
	if err := <-saved; err != nil {
		t.Fatal(err)
	}
	onDisk, err := config.LoadSettings(ctx, s.DB())
	if err != nil {
		t.Fatal(err)
	}
	if len(onDisk.IgnoredFolders()) != 2 || len(s.Settings().IgnoredFolders()) != 2 {
		t.Errorf("ignored in the library %v, in the session %v; want both folders", onDisk.IgnoredFolders(), s.Settings().IgnoredFolders())
	}
}

// A whole-settings save is made from settings read earlier: it never undoes
// a change made since (a folder rule saved meanwhile) nor lands in a library
// switched to meanwhile; it refuses, and changes nothing.
func TestSaveSettingsRefusesSettingsReadBefore(t *testing.T) {
	ctx := context.Background()
	s := testSession(t)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	dir, base := s.OutputDir(), s.Settings()
	changed := base
	changed.CollapseLevels = false
	if err := s.UpdateSettings(ctx, dir, ignoring(t.TempDir()), noPlaces, false); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSettings(ctx, dir, base, changed, noPlaces, false); !errors.Is(err, ErrSettingsChanged) {
		t.Errorf("a save read before a rule was saved = %v, want ErrSettingsChanged", err)
	}
	if got := s.Settings(); !got.CollapseLevels || len(got.FolderRules) != 1 {
		t.Errorf("after the refused save: %+v, want the rule kept and nothing else changed", got)
	}

	base = s.Settings()
	if err := s.Switch(ctx, filepath.Join(t.TempDir(), "other")); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSettings(ctx, dir, base, changed, noPlaces, false); !errors.Is(err, ErrLibraryChanged) {
		t.Errorf("a save for the library switched away from = %v, want ErrLibraryChanged", err)
	}
	if !s.Settings().CollapseLevels {
		t.Error("the library switched to took the save")
	}
}

// A folder rule waits for the next scan: saving it plans nothing and keeps the
// Organise edits, and while a copy would go against it, one is refused. A rule
// that changes nothing planned refuses none, and taking it back ends the wait.
// The scan, of no folder too, sorts by the rules.
func TestFolderRulesWaitForAScan(t *testing.T) {
	ctx := context.Background()
	s := testSession(t)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	r := path.New()
	base, err := r.RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := func(name string) string {
		d := filepath.Join(base, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		return d
	}
	card, walls, junk, other := dir("card"), dir("card/walls"), dir("Junk"), dir("other")
	seed := func(id int64, in, name, hash string) {
		dbtest.SeedFile(t, s.DB(), id, path.ToSourcePath(in), name, 5)
		dbtest.SeedHash(t, s.DB(), id, hash)
	}
	planned := func(id int64, in, name string) {
		dbtest.SeedEntry(t, s.DB(), id, path.ToSourcePath(filepath.Join(in, name)), "2024/"+name)
	}
	seed(1, card, "IMG_1.jpg", "same") // the twin not planned
	seed(2, junk, "IMG_1.jpg", "same")
	planned(2, junk, "IMG_1.jpg")
	seed(3, walls, "sea.jpg", "sea")
	planned(3, walls, "sea.jpg")
	// the last copy could not bring these in: one the rules move, one they don't
	seed(4, walls, "sky.jpg", "sky")
	planned(4, walls, "sky.jpg")
	dbtest.SeedTransferError(t, s.DB(), 4, "drive gone")
	seed(5, dir("plain"), "hill.jpg", "hill")
	planned(5, dir("plain"), "hill.jpg")
	dbtest.SeedTransferError(t, s.DB(), 5, "drive gone")
	draft := filepath.Join(s.OutputDir(), vfs.DraftFileName)
	if err := os.WriteFile(draft, []byte(`{"seq":1,"op":"drop"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	copyAsIs := func(dir string) func(*config.Settings) error {
		return func(st *config.Settings) error { _, err := vfs.CopyAsIs(st, r, dir); return err }
	}
	drop := func(dirs ...string) func(*config.Settings) error {
		return func(st *config.Settings) error {
			for _, d := range dirs {
				st.DropFolderRule(r, d)
			}
			return nil
		}
	}
	for _, step := range []struct {
		name  string
		edit  func(*config.Settings) error
		waits bool
	}{
		{"a folder with nothing planned copied as is", copyAsIs(other), false},
		{"a planned folder copied as is", copyAsIs(card), true},
		{"a folder in it copied on its own", copyAsIs(walls), true},
		{"those rules taken back", drop(card, walls), false},
		{"the planned copy of a photo ignored", ignoring(junk), true},
		{"the ignore taken back", drop(junk), false},
		{"copied as is again", copyAsIs(card), true},
	} {
		if err := s.UpdateSettings(ctx, s.OutputDir(), step.edit, noPlaces, false); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		st := s.State(ctx)
		_, planErr := s.CopyPlan(ctx)
		if st.RulesWait != step.waits || st.CanCopy() == step.waits || errors.Is(planErr, ErrRulesWait) != step.waits || st.Edits != 1 {
			t.Errorf("%s: waits %v, can copy %v, CopyPlan %v, %d edits; want waits %v and the edit kept", step.name, st.RulesWait, st.CanCopy(), planErr, st.Edits, step.waits)
		}
	}
	if _, err := s.Copy(ctx, execute.Options{}); !errors.Is(err, ErrRulesWait) {
		t.Errorf("Copy = %v, want ErrRulesWait", err)
	}

	exiftool := installtest.Exiftool(t)
	if _, err := s.Scan(ctx, nil, false, workflow.Deps{
		Exiftool: func(context.Context) (string, error) { return exiftool, nil }, Location: noPlaces,
	}); err != nil {
		t.Fatal(err)
	}
	if st := s.State(ctx); st.RulesWait || !st.CanCopy() {
		t.Errorf("after the scan: waits %v, can copy %v; want a copy possible", st.RulesWait, st.CanCopy())
	}
	for id, want := range map[int64]string{3: "card/walls/sea.jpg", 4: "card/walls/sky.jpg", 5: "2024/hill.jpg"} {
		var target string
		if err := s.DB().SQL.GetContext(ctx, &target, `SELECT target_path FROM virtual_fs_entries WHERE file_id = ?`, id); err != nil || target != want {
			t.Errorf("after the scan file %d goes to %q (%v), want %q", id, target, err, want)
		}
	}
}

// A rule saved for a folder renamed in letter case since the scan waits in the
// state too, not only once a copy is refused.
func TestStateSeesARenamedFoldersRuleWait(t *testing.T) {
	ctx := context.Background()
	s := testSession(t)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	was := path.ToSourcePath(filepath.Join(base, "Walls"))
	dbtest.SeedFile(t, s.DB(), 1, was, "sea.jpg", 5)
	dbtest.SeedHash(t, s.DB(), 1, "sea")
	dbtest.SeedEntry(t, s.DB(), 1, was+"/sea.jpg", "2024/sea.jpg")
	if err := s.UpdateSettings(ctx, s.OutputDir(), func(st *config.Settings) error {
		st.FolderRules = []config.FolderRule{{Source: path.ToSourcePath(filepath.Join(base, "walls")), SendTo: "walls"}}
		return nil
	}, noPlaces, false); err != nil {
		t.Fatal(err)
	}
	_, planErr := s.CopyPlan(ctx)
	if st := s.State(ctx); !st.RulesWait || st.CanCopy() || !errors.Is(planErr, ErrRulesWait) {
		t.Errorf("waits %v, can copy %v, CopyPlan %v; want a scan asked for", st.RulesWait, st.CanCopy(), planErr)
	}
}

// A save that would re-plan over Organise edits saves nothing and leaves the
// edits and the open review as they were, an edit made while it waited for the
// location database included, until it is told to go ahead. A change to ignored
// folders alone loses no edit, so it is saved.
func TestSettingsSaveNeverDropsEditsUnasked(t *testing.T) {
	ctx := context.Background()
	s, day := reviewSession(t)
	r, err := s.Review(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	rename := vfs.Edit{Op: vfs.OpRename, Node: day, To: "Trip"}
	byDevice := func(st *config.Settings) error { st.Rules = []string{vfs.RuleDevice}; return nil }

	places, waiting, release := gatedPlaces()
	saved := make(chan error, 1)
	go func() { saved <- s.UpdateSettings(ctx, s.OutputDir(), byDevice, places, false) }()
	<-waiting
	_, editErr := r.Apply(rename)
	release()
	if err := <-saved; editErr != nil || !errors.Is(err, ErrDiscardsEdits) {
		t.Fatalf("edit while the save waited = %v, then the save = %v; want the edit made and ErrDiscardsEdits", editErr, err)
	}
	onDisk, err := config.LoadSettings(ctx, s.DB())
	if err != nil {
		t.Fatal(err)
	}
	if n, err := vfs.CountEdits(s.OutputDir()); err != nil || n != 1 || !onDisk.Equal(config.DefaultSettings()) || !s.Settings().Equal(onDisk) {
		t.Errorf("after the refusal: %d edits (%v), settings %+v; want the one edit and the old settings", n, err, onDisk)
	}
	if err := s.UpdateSettings(ctx, s.OutputDir(), ignoring(t.TempDir()), noPlaces, false); err != nil {
		t.Errorf("ignoring a folder = %v, want it saved: it re-plans nothing", err)
	}
	if _, err := r.Undo(); err != nil {
		t.Errorf("the review open through both saves: %v, want it still good", err)
	}
	if _, err := r.Apply(rename); err != nil {
		t.Fatal(err)
	}

	// once the save holds the library no edit can slip in before the re-plan
	var held error
	if err := s.UpdateSettings(ctx, s.OutputDir(), func(st *config.Settings) error {
		if s.Work.Rewriting() {
			_, held = r.Undo()
		}
		return byDevice(st)
	}, noPlaces, true); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(held, ErrReplanning) {
		t.Errorf("an edit while the save holds the library = %v, want ErrReplanning", held)
	}
	if n, err := vfs.CountEdits(s.OutputDir()); err != nil || n != 0 || !r.Stale() || !slices.Equal(s.Settings().Rules, []string{vfs.RuleDevice}) {
		t.Errorf("told to go ahead: %d edits (%v), review stale %v, settings %+v; want it re-planned", n, err, r.Stale(), s.Settings())
	}

	if err := os.WriteFile(filepath.Join(s.OutputDir(), vfs.DraftFileName), []byte("torn\n{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateSettings(ctx, s.OutputDir(), func(st *config.Settings) error { st.Rules = nil; return nil }, noPlaces, false); !errors.Is(err, ErrDiscardsEdits) {
		t.Errorf("over a draft that can't be read = %v, want ErrDiscardsEdits", err)
	}
}

// A new folder starts an empty library with the same settings; an organised one opens with its own.
func TestSwitch(t *testing.T) {
	ctx := context.Background()
	s := testSession(t)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	first := s.OutputDir()
	settings := s.Settings()
	settings.Rules = []string{"date"}
	if err := s.SaveSettings(ctx, s.OutputDir(), s.Settings(), settings, noPlaces, false); err != nil {
		t.Fatal(err)
	}
	dbtest.SeedFile(t, s.DB(), 1, "/src", "a.jpg", 1)

	second := filepath.Join(t.TempDir(), "second")
	if err := s.Switch(ctx, second); err != nil {
		t.Fatal(err)
	}
	var files int
	if err := s.DB().SQL.GetContext(ctx, &files, `SELECT COUNT(*) FROM file_registry`); err != nil {
		t.Fatal(err)
	}
	if s.OutputDir() != second || files != 0 || !slices.Equal(s.Settings().Rules, []string{"date"}) {
		t.Errorf("new library at %q: files=%d rules=%v, want empty with the old rules", s.OutputDir(), files, s.Settings().Rules)
	}

	settings = s.Settings()
	settings.Rules = []string{"location"}
	if err := s.SaveSettings(ctx, s.OutputDir(), s.Settings(), settings, noPlaces, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Switch(ctx, first); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().SQL.GetContext(ctx, &files, `SELECT COUNT(*) FROM file_registry`); err != nil {
		t.Fatal(err)
	}
	if files != 1 || !slices.Equal(s.Settings().Rules, []string{"date"}) {
		t.Errorf("back in the first library: files=%d rules=%v, want its own file and rules", files, s.Settings().Rules)
	}
}

// "New" is decided by what the library holds, not by its file being there: a
// library left half made (created, settings never written) still takes the
// current settings, and one already holding files keeps the defaults it runs on.
func TestSwitchCarriesSettingsOnlyIntoAnUnusedLibrary(t *testing.T) {
	ctx := context.Background()
	carried := []string{"device"}
	for _, tc := range []struct {
		name string
		make func(t *testing.T, dbPath string)
		want []string
	}{
		{"half made", func(t *testing.T, dbPath string) {
			d, err := db.New(ctx, dbPath, logger.NewNoopLogger())
			if err != nil {
				t.Fatal(err)
			}
			if err := d.Close(); err != nil {
				t.Fatal(err)
			}
		}, carried},
		{"holding files", seedPlannedFile, config.DefaultSettings().Rules},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testSession(t)
			if err := s.Open(ctx); err != nil {
				t.Fatal(err)
			}
			settings := s.Settings()
			settings.Rules = carried
			if err := s.SaveSettings(ctx, s.OutputDir(), s.Settings(), settings, noPlaces, false); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(t.TempDir(), "library")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			tc.make(t, filepath.Join(dir, filepath.Base(config.DBPath(s.OutputDir()))))
			if err := s.Switch(ctx, dir); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(s.Settings().Rules, tc.want) {
				t.Errorf("rules = %v, want %v", s.Settings().Rules, tc.want)
			}
		})
	}
}

// A switch that fails leaves the session as it was: nothing open stays nothing
// open, and an open library is never closed.
func TestSwitchFailureRestores(t *testing.T) {
	ctx := context.Background()
	busy := filepath.Join(t.TempDir(), "busy")
	held, err := lock.AcquireOutput(busy)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()

	s := testSession(t)
	old := s.OutputDir()
	if err := s.Switch(ctx, busy); err == nil {
		t.Fatal("switched to a library another process holds")
	}
	if s.DB() != nil || s.LibraryExists() || s.OutputDir() != old {
		t.Errorf("with nothing open: open=%v exists=%v dir=%q, want nothing opened or created at %q",
			s.DB() != nil, s.LibraryExists(), s.OutputDir(), old)
	}

	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	before := s.DB()
	if err := s.Switch(ctx, busy); err == nil {
		t.Fatal("switched to a library another process holds")
	}
	if s.DB() != before || s.OutputDir() != old {
		t.Errorf("with a library open: same handle=%v dir=%q, want %q left open", s.DB() == before, s.OutputDir(), old)
	}
}

// The open library named another way (here a symlink) is the same library:
// opening it beside itself would find its own lock taken.
func TestSwitchToTheOpenLibrarySpelledOtherwise(t *testing.T) {
	ctx := context.Background()
	s := testSession(t)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	old, before := s.OutputDir(), s.DB()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(old, alias); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	if err := s.Switch(ctx, alias); err != nil {
		t.Fatalf("Switch to the open library through a symlink: %v", err)
	}
	if s.DB() != before || s.OutputDir() != old {
		t.Errorf("same handle=%v dir=%q, want the open library kept at %q", s.DB() == before, s.OutputDir(), old)
	}
}

func TestState(t *testing.T) {
	tests := []struct {
		name string
		fn   func(t *testing.T)
	}{
		// Reading the state must never be the thing that creates a library:
		// a session that only looks around writes nothing outside the logs.
		{"ReadsNothingIntoExistence", func(t *testing.T) {
			s := testSession(t)
			st := s.State(context.Background())
			if st.Exists || st.Open {
				t.Errorf("state = %+v, want an empty folder", st)
			}
			if _, err := os.Stat(config.DBPath(s.OutputDir())); !os.IsNotExist(err) {
				t.Error("reading the state created a database")
			}
			if st.CanReview() {
				t.Error("CanReview with no library at all")
			}
		}},
		// Before the library is open, the file being there is the whole
		// answer: finding out for real means opening it, which is what the
		// caller is deciding whether to do.
		{"AClosedLibraryIsAnsweredByItsFile", func(t *testing.T) {
			s := testSession(t)
			fakeLibrary(t, config.DBPath(s.OutputDir()))
			st := s.State(context.Background())
			if !st.Exists || st.Open || st.Planned != 0 {
				t.Errorf("state = %+v, want exists and shut", st)
			}
			if !st.CanReview() {
				t.Error("a library on disk should be reviewable before it is opened")
			}
		}},
		// Once it is open the count is the answer, so a library with nothing
		// left to plan stops claiming to have something to review.
		{"AnOpenLibraryIsAnsweredByItsCount", func(t *testing.T) {
			s := testSession(t)
			seedPlannedFile(t, config.DBPath(s.OutputDir()))
			if err := s.Open(context.Background()); err != nil {
				t.Fatal(err)
			}
			st := s.State(context.Background())
			if !st.Open || st.Planned != 1 {
				t.Fatalf("state = %+v, want one planned file", st)
			}
			if !st.CanReview() {
				t.Error("a planned file should be reviewable")
			}
			if _, err := s.DB().SQL.Exec(`UPDATE file_registry SET placed = 1`); err != nil {
				t.Fatal(err)
			}
			if st := s.State(context.Background()); st.Planned != 0 || st.CanReview() {
				t.Errorf("state = %+v, want nothing left to review once everything is placed", st)
			}
		}},
		// An unreadable draft still means something is waiting: execute is
		// where that surfaces, and the user needs telling either way.
		{"AnUnreadableDraftStillCounts", func(t *testing.T) {
			s := testSession(t)
			fakeLibrary(t, config.DBPath(s.OutputDir()))
			// A bad line that is not the last one: a torn final line is a
			// crash mid-append and heals itself, this is corruption.
			draft := filepath.Join(s.OutputDir(), vfs.DraftFileName)
			if err := os.WriteFile(draft, []byte("{not json\n{\"seq\":2,\"op\":\"drop\"}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := vfs.OpenDraft(s.OutputDir(), nil); err == nil {
				t.Fatal("this draft should be unreadable, or the test proves nothing")
			}
			if st := s.State(context.Background()); !st.HasEdits() {
				t.Errorf("state = %+v, want the draft counted", st)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, tt.fn)
	}
}

// fakeLibrary leaves an empty database file at dbPath: enough for anything that only stats it.
func fakeLibrary(t *testing.T, dbPath string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

// seedPlannedFile leaves a real library at dbPath holding one file that is planned and not yet placed.
func seedPlannedFile(t *testing.T, dbPath string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	d, err := db.New(context.Background(), dbPath, logger.NewNoopLogger())
	if err != nil {
		t.Fatal(err)
	}
	dbtest.SeedFile(t, d, 1, "/src", "A.jpg", 5)
	dbtest.SeedEntry(t, d, 1, "/src/A.jpg", "2024/A.jpg")
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
}

// A plan rewrite waits for work already on the library, keeps other work off
// it while it runs, and two of them run one after the other. Rewriting stays
// true until the last one ends.
func TestWorkGroupRewrite(t *testing.T) {
	var g WorkGroup
	reading, _ := g.StartOnLibrary()
	enterFirst, err := g.StartRewrite()
	enterSecond, err2 := g.StartRewrite()
	if err != nil || err2 != nil || !g.Rewriting() {
		t.Fatalf("rewrites registered: %v %v, rewriting=%v", err, err2, g.Rewriting())
	}

	firstIn := make(chan func())
	go func() { done, _ := enterFirst(); firstIn <- done }()
	select {
	case <-firstIn:
		t.Fatal("a rewrite started beside work running on the library")
	case <-time.After(50 * time.Millisecond):
	}
	reading()
	endFirst := <-firstIn

	secondIn := make(chan func())
	go func() { done, _ := enterSecond(); secondIn <- done }()
	// a read is refused, not queued: a re-plan may run for minutes
	read := make(chan error, 1)
	go func() {
		done, err := g.StartOnLibrary()
		if done != nil {
			done()
		}
		read <- err
	}()
	select {
	case err := <-read:
		if !errors.Is(err, ErrReplanning) {
			t.Errorf("read during a rewrite = %v, want ErrReplanning", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a read waited for a rewrite instead of being refused")
	}
	select {
	case <-secondIn:
		t.Fatal("two rewrites ran at once")
	case <-time.After(50 * time.Millisecond):
	}
	endFirst()
	if !g.Rewriting() {
		t.Error("Rewriting cleared while a second rewrite was still to run")
	}
	(<-secondIn)()
	if g.Rewriting() {
		t.Error("Rewriting still set after the last rewrite ended")
	}
}

// A rewrite registered but never entered (the program ended before its work
// ran) does not hold up shutdown, and entering it afterwards is refused.
func TestWorkGroupShutdownSkipsARewriteNeverEntered(t *testing.T) {
	var g WorkGroup
	enter, _ := g.StartRewrite()
	closed := make(chan struct{})
	go func() {
		g.CloseAndWait()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("shutdown waited for a rewrite that never entered")
	}
	if _, err := enter(); !errors.Is(err, ErrClosing) || g.Rewriting() {
		t.Errorf("a rewrite entered after shutdown, or still counts: rewriting=%v", g.Rewriting())
	}
}

// A library opened before that is no longer in its folder (its drive
// unplugged) is refused, not started afresh there or replaced by the default
// one: whether the folder went with the drive or an empty mount point stayed.
func TestOpenRefusesAMissingRememberedLibrary(t *testing.T) {
	tests := []struct {
		name       string
		mountPoint bool // an empty folder stays where the drive was mounted
	}{
		{"folder gone", false},
		{"empty mount point", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			s := testSession(t)
			gone := filepath.Join(t.TempDir(), "on-a-drive")
			if err := s.Switch(ctx, gone); err != nil {
				t.Fatal(err)
			}
			s.Close()
			if err := os.RemoveAll(gone); err != nil {
				t.Fatal(err)
			}
			if tt.mountPoint {
				if err := os.Mkdir(gone, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			noLibraryStarted := func(step string) {
				t.Helper()
				if _, err := os.Stat(config.DBPath(gone)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s started a new library in the missing one's folder: %v", step, err)
				}
				if _, err := os.Stat(gone); tt.mountPoint == errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s changed whether the folder exists: %v", step, err)
				}
			}

			cfg, err := config.New()
			if err != nil {
				t.Fatal(err)
			}
			if cfg.OutputDir() != gone {
				t.Fatalf("library chosen = %q, want the most recent %q", cfg.OutputDir(), gone)
			}
			next := New(cfg, logger.NewNoopLogger(), nil)
			t.Cleanup(next.Close)
			if err := next.Open(ctx); !errors.Is(err, config.ErrLibraryMissing) {
				t.Fatalf("Open = %v, want ErrLibraryMissing", err)
			}
			noLibraryStarted("Open")
			if err := next.Restore(ctx); !errors.Is(err, config.ErrLibraryMissing) {
				t.Errorf("Restore = %v, want ErrLibraryMissing", err)
			}
			noLibraryStarted("Restore")
			if err := s.Switch(ctx, filepath.Join(t.TempDir(), "other")); err != nil {
				t.Fatal(err)
			}
			if err := s.Switch(ctx, gone); !errors.Is(err, config.ErrLibraryMissing) {
				t.Errorf("Switch = %v, want ErrLibraryMissing", err)
			}
			noLibraryStarted("Switch")
		})
	}
}

// With the library history unreadable, a library that is there still opens and
// remembering its scanned folders stops nothing; a missing one is not started
// afresh, and is refused as missing again once the history can be read.
func TestUnreadableHistoryStopsNoLibraryThatIsThere(t *testing.T) {
	ctx := context.Background()
	s := testSession(t)
	gone := filepath.Join(t.TempDir(), "on-a-drive")
	if err := s.Switch(ctx, gone); err != nil {
		t.Fatal(err)
	}
	here := filepath.Join(t.TempDir(), "here")
	if err := s.Switch(ctx, here); err != nil {
		t.Fatal(err)
	}
	s.RememberSources([]string{here})
	s.Close()
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	appDir := filepath.Join(os.Getenv("HOME"), ".wandersort")
	lists := []string{filepath.Join(appDir, "libraries"), filepath.Join(appDir, "sources")}
	for _, list := range lists {
		if err := os.Chmod(list, 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.ReadFile(lists[0]); err == nil {
		t.Skip("this user can read any file")
	}

	if err := s.Open(ctx); err != nil {
		t.Errorf("Open of a library that is there = %v, want it open", err)
	}
	s.RememberSources([]string{gone})
	if err := s.Switch(ctx, gone); !errors.Is(err, config.ErrHistoryUnreadable) {
		t.Errorf("Switch to the missing library = %v, want ErrHistoryUnreadable", err)
	}
	for _, list := range lists {
		if err := os.Chmod(list, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Switch(ctx, gone); !errors.Is(err, config.ErrLibraryMissing) {
		t.Errorf("Switch once the history can be read = %v, want ErrLibraryMissing", err)
	}
}

// A plan rewrite reads the settings and the library while it waits or runs,
// so neither changes under it.
func TestRewriteRefusesSettingsAndSwitch(t *testing.T) {
	ctx := context.Background()
	s := testSession(t)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	settings := s.Settings()
	settings.Rules = []string{"date"}
	enter, _ := s.Work.StartRewrite()
	if err := s.SaveSettings(ctx, s.OutputDir(), s.Settings(), settings, noPlaces, false); !errors.Is(err, ErrReplanning) {
		t.Errorf("SaveSettings mid rewrite = %v, want ErrReplanning", err)
	}
	if err := s.Switch(ctx, filepath.Join(t.TempDir(), "other")); !errors.Is(err, ErrReplanning) {
		t.Errorf("Switch mid rewrite = %v, want ErrReplanning", err)
	}
	done, _ := enter()
	done()
	if err := s.SaveSettings(ctx, s.OutputDir(), s.Settings(), settings, noPlaces, false); err != nil {
		t.Errorf("SaveSettings once the rewrite ended: %v", err)
	}
}

// A save while a switch holds the library is refused, not queued behind it:
// it would land in the library switched to, with settings chosen for another.
func TestSaveSettingsRefusedWhileTheLibraryIsHeld(t *testing.T) {
	ctx := context.Background()
	s := testSession(t)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	stored := s.Settings()

	release, err := s.Work.HoldLibrary(JobSwitch)
	if err != nil {
		t.Fatalf("library not held: %v", err)
	}
	settings := s.Settings()
	settings.Rules = []string{"date"}
	saved := make(chan error, 1)
	go func() { saved <- s.SaveSettings(ctx, s.OutputDir(), s.Settings(), settings, noPlaces, false) }()
	select {
	case err = <-saved:
		release()
	case <-time.After(5 * time.Second):
		release()
		<-saved
		t.Fatal("a save queued behind the hold instead of being refused")
	}
	if busy, ok := errors.AsType[*BusyError](err); !ok || busy.Job != JobSwitch {
		t.Fatalf("save while a switch holds the library = %v, want a BusyError naming the switch", err)
	}
	got, err := config.LoadSettings(ctx, s.DB())
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(stored) || !s.Settings().Equal(stored) {
		t.Errorf("library holds rules %v (session %v), want its own %v", got.Rules, s.Settings().Rules, stored.Rules)
	}
}

// Jobs run one at a time and never beside a re-plan: a scan replacing the
// pending plan under a copy working through it would copy files the plan no
// longer holds. Each one started moves Plan on.
func TestWorkGroupJobs(t *testing.T) {
	var g WorkGroup
	plan := g.Plan()
	done, err := g.StartJob(JobScan)
	if err != nil {
		t.Fatal(err)
	}
	if g.Plan() == plan || g.Running() != JobScan {
		t.Errorf("after a scan started: plan %d (was %d), running %q", g.Plan(), plan, g.Running())
	}
	if wrong, err := g.StartJob(JobCopy); !errors.Is(err, ErrBusy) {
		if wrong != nil {
			wrong() // or the re-plan below waits on it for ever
		}
		t.Fatalf("copy beside a scan = %v, want ErrBusy", err)
	} else if busy, ok := errors.AsType[*BusyError](err); !ok || busy.Job != JobScan {
		t.Errorf("copy beside a scan = %#v, want a BusyError naming the scan", err)
	}
	if _, err := g.StartRewrite(); !errors.Is(err, ErrBusy) {
		t.Errorf("re-plan beside a scan = %v, want ErrBusy", err)
	}
	if _, err := g.HoldLibrary(JobSwitch); err == nil {
		t.Error("library held for a switch while a scan ran")
	} else if busy, ok := errors.AsType[*BusyError](err); !ok || busy.Job != JobScan {
		t.Errorf("hold beside a scan = %v, want a BusyError naming the scan", err)
	}
	done()

	enter, err := g.StartRewrite()
	if err != nil {
		t.Fatal(err)
	}
	if wrong, err := g.StartJob(JobCopy); !errors.Is(err, ErrReplanning) {
		if wrong != nil {
			wrong() // or entering the re-plan waits on it for ever
		}
		t.Fatalf("copy while a re-plan waits = %v, want ErrReplanning", err)
	}
	end, _ := enter()
	end()
	if done, err := g.StartJob(JobCopy); err != nil {
		t.Errorf("copy once the re-plan ended: %v", err)
	} else {
		done()
	}

	g.CloseAndWait()
	if _, err := g.StartJob(JobScan); !errors.Is(err, ErrClosing) {
		t.Errorf("scan after shutdown = %v, want ErrClosing", err)
	}
}

// A switch is refused while a job runs, and once shutdown began: nothing would
// release the lock it took.
func TestSwitchRefusedWhileBusyOrClosing(t *testing.T) {
	ctx := context.Background()
	s := testSession(t)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	done, err := s.Work.StartJob(JobCopy)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Switch(ctx, filepath.Join(t.TempDir(), "other")); !errors.Is(err, ErrBusy) {
		t.Errorf("Switch beside a copy = %v, want ErrBusy", err)
	}
	done()
	s.Work.CloseAndWait()
	other := filepath.Join(t.TempDir(), "after")
	if err := s.Switch(ctx, other); !errors.Is(err, ErrClosing) {
		t.Errorf("Switch after shutdown = %v, want ErrClosing", err)
	}
	if _, err := os.Stat(other); !errors.Is(err, os.ErrNotExist) {
		t.Error("a switch after shutdown made a library")
	}
}

// Shutdown waits for running work and refuses work that starts after it.
func TestWorkGroupShutdown(t *testing.T) {
	var g WorkGroup
	done, ok := g.Start()
	if !ok {
		t.Fatal("Start refused before shutdown")
	}
	finished := make(chan struct{})
	go func() {
		time.Sleep(50 * time.Millisecond)
		close(finished)
		done()
	}()
	g.CloseAndWait()
	select {
	case <-finished:
	default:
		t.Fatal("CloseAndWait returned before the running work finished")
	}
	if _, ok := g.Start(); ok {
		t.Error("work started after shutdown")
	}
}

// The library can't be switched while work runs on it, and work waits out a switch.
func TestWorkGroupHoldLibrary(t *testing.T) {
	var g WorkGroup
	// a short read is waited out, not refused: a front end polling a copy
	// plan must not make every switch look busy
	reading, err := g.StartOnLibrary()
	if err != nil {
		t.Fatalf("StartOnLibrary refused: %v", err)
	}
	held := make(chan func())
	go func() {
		release, err := g.HoldLibrary(JobSwitch)
		if err != nil {
			t.Errorf("hold refused beside a short read: %v", err)
		}
		held <- release
	}()
	select {
	case <-held:
		t.Fatal("library held while a read ran on it")
	case <-time.After(50 * time.Millisecond):
	}
	// no job starts while a hold waits: it would keep the hold waiting for good
	refused := make(chan error, 1)
	go func() {
		done, err := g.StartJob(JobScan)
		if done != nil {
			done()
		}
		refused <- err
	}()
	select {
	case err := <-refused:
		if !errors.Is(err, ErrBusy) {
			t.Fatalf("job beside a waiting hold = %v, want ErrBusy", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a job beside a waiting hold started and waited behind it")
	}
	reading()
	release := <-held

	started := make(chan struct{})
	go func() {
		done, _ := g.StartOnLibrary()
		close(started)
		done()
	}()
	select {
	case <-started:
		t.Fatal("work started on a library being switched")
	case <-time.After(50 * time.Millisecond):
	}
	release()
	<-started

	// a job is refused, not waited for: it may run for hours
	done, err := g.StartJob(JobCopy)
	if err != nil {
		t.Fatal(err)
	}
	if release, err := g.HoldLibrary(JobSwitch); err == nil {
		release()
		t.Error("library held while a copy ran on it")
	}
	done()
}

// Any goroutine may use the session while another switches libraries and
// saves settings: readers never see the library half swapped (none open, or a
// closed handle), and -race sees every field read under the session's lock.
func TestSessionConcurrentUse(t *testing.T) {
	ctx := context.Background()
	s := testSession(t)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	dirs := []string{s.OutputDir(), filepath.Join(t.TempDir(), "other")}

	stop := make(chan struct{})
	var readers sync.WaitGroup
	read := func(check func() bool) {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if !check() {
					return
				}
			}
		}()
	}
	for range 2 {
		read(func() bool {
			if !s.State(ctx).Open || s.DB() == nil {
				t.Error("a reader saw no library open mid switch")
				return false
			}
			return true
		})
		// getters alone: a lock taken just before would hide an unguarded read from -race
		read(func() bool { _ = s.Settings(); return true })
		read(func() bool { _ = s.OutputDir(); return true })
		read(func() bool { _ = s.Configuration(); return true })
	}

	for i := range 20 {
		if err := s.Switch(ctx, dirs[(i+1)%2]); err != nil {
			t.Fatal(err)
		}
		settings := s.Settings()
		settings.CollapseLevels = i%2 == 0
		if err := s.SaveSettings(ctx, s.OutputDir(), s.Settings(), settings, noPlaces, false); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	readers.Wait()
}

// Close waits for work running on the library before shutting its database.
func TestCloseWaitsForWorkOnTheLibrary(t *testing.T) {
	s := testSession(t)
	if err := s.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	done, _ := s.Work.StartOnLibrary()
	closed := make(chan struct{})
	go func() {
		s.Close()
		close(closed)
	}()
	select {
	case <-closed:
		t.Fatal("Close shut the library under running work")
	case <-time.After(50 * time.Millisecond):
	}
	if s.DB() == nil {
		t.Fatal("the database closed under running work")
	}
	done()
	<-closed
	if s.DB() != nil {
		t.Error("Close left the library open")
	}
}

// Shutdown stops the work running on the library before it waits for it, so
// a caller needs no cancel of its own to quit mid-copy.
func TestShutdownStopsRunningWork(t *testing.T) {
	s := testSession(t)
	done, err := s.Work.StartJob(JobCopy)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := s.bound(context.Background())
	defer cancel()
	go func() { // the copy: runs until its context ends
		<-ctx.Done()
		done()
	}()
	shut := make(chan struct{})
	go func() { s.Shutdown(); close(shut) }()
	select {
	case <-shut:
	case <-time.After(5 * time.Second):
		cancel() // let the stuck Shutdown finish
		t.Fatal("Shutdown waited for work it never stopped")
	}
	if _, err := s.Work.StartJob(JobScan); !errors.Is(err, ErrClosing) {
		t.Errorf("job after Shutdown = %v, want ErrClosing", err)
	}
	// nothing would close a library opened now
	if err := s.Open(context.Background()); !errors.Is(err, ErrClosing) {
		t.Errorf("Open after Shutdown = %v, want ErrClosing", err)
	}
	if s.DB() != nil {
		t.Error("a library was opened after Shutdown")
	}
}

// What a front end may start depends on the work running: nothing beside a
// job or a re-plan, and no review edit while a copy applies the draft.
func TestStateRules(t *testing.T) {
	planned := State{Open: true, Planned: 3}
	tests := []struct {
		name                              string
		running                           Job
		replanning                        bool
		organise, copy, scan, setSettings bool
	}{
		{"idle", "", false, true, true, true, true},
		{"copy running", JobCopy, false, false, false, false, false},
		{"scan running", JobScan, false, false, false, false, false},
		{"re-plan", "", true, false, false, false, false},
	}
	for _, tt := range tests {
		st := planned
		st.Running, st.Replanning = tt.running, tt.replanning
		got := [4]bool{st.CanOrganise(), st.CanCopy(), st.CanScan(), st.CanChangeSettings()}
		if want := [4]bool{tt.organise, tt.copy, tt.scan, tt.setSettings}; got != want {
			t.Errorf("%s: organise, copy, scan, settings = %v, want %v", tt.name, got, want)
		}
	}
	if (State{Open: true}).CanCopy() {
		t.Error("CanCopy with nothing planned")
	}
}

// Check forgets records and Reset wipes them, so neither runs beside a copy.
func TestCheckAndResetWaitForNoWork(t *testing.T) {
	ctx := context.Background()
	s := testSession(t)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	done, err := s.Work.StartJob(JobCopy)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if _, err := s.Check(ctx, verify.Options{}); !errors.Is(err, ErrBusy) {
		t.Errorf("check beside a copy = %v, want ErrBusy", err)
	}
	if err := s.Reset(ctx); !errors.Is(err, ErrBusy) {
		t.Errorf("reset beside a copy = %v, want ErrBusy", err)
	}
}

// A job beside a hold is refused, naming the hold in the way: the oldest one.
func TestJobBesideAHoldNamesIt(t *testing.T) {
	var g WorkGroup
	release, err := g.HoldLibrary(JobRestore)
	if err != nil {
		t.Fatal(err)
	}
	done, err := g.StartJob(JobScan)
	if busy, ok := errors.AsType[*BusyError](err); !ok || busy.Job != JobRestore {
		t.Errorf("scan beside a restore = %v, want a BusyError naming the restore", err)
	}
	release()
	if err == nil {
		done()
	}
	if done, err = g.StartJob(JobScan); err != nil {
		t.Fatalf("scan once the restore ended = %v", err)
	}
	done()
}

// A restore caught by shutdown is finished and reported as done, though the
// library isn't opened again; one asked for after shutdown is refused.
func TestRestoreAndShutdown(t *testing.T) {
	ctx := context.Background()
	s := testSession(t)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Backup(ctx, filepath.Join(s.OutputDir(), db.BackupFileName)); err != nil {
		t.Fatal(err)
	}
	// until what it polls for holds; a read keeps the restore waiting meanwhile
	until := func(what string, holds func() bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			s.Work.mu.Lock()
			ok := holds()
			s.Work.mu.Unlock()
			if ok {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("waited too long for %s", what)
			}
		}
	}
	reading, err := s.Work.StartOnLibrary()
	if err != nil {
		t.Fatal(err)
	}
	restored := make(chan error, 1)
	go func() { restored <- s.Restore(ctx) }()
	until("the restore to wait for the library", func() bool { return len(s.Work.holds) == 1 })
	stopped := make(chan struct{})
	go func() {
		s.Shutdown()
		close(stopped)
	}()
	until("shutdown to begin", func() bool { return s.Work.closed })
	reading()
	<-stopped
	select {
	case err := <-restored:
		if err != nil {
			t.Errorf("restore while shutting down = %v, want it done", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the restore never ended")
	}
	if s.DB() != nil {
		t.Error("a session shutting down opened the library again")
	}
	if err := s.Restore(ctx); !errors.Is(err, ErrClosing) {
		t.Errorf("restore after Shutdown = %v, want ErrClosing", err)
	}
}

// A settings change whose edit looks at a folder that never answers (a hung
// network share) never holds the library: the save gives up, says so, and a
// quit meanwhile returns at once.
func TestUpdateSettingsGivesUpOnAHungFolder(t *testing.T) {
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
	hung, held := make(chan struct{}), make(chan struct{}, 1)
	defer close(hung)
	calls := 0
	edit := func(st *config.Settings) error {
		calls++
		if calls == 1 {
			st.CollapseLevels = !st.CollapseLevels // a change, so the save goes on
			return nil
		}
		held <- struct{}{} // the second run is under the library hold
		<-hung
		return nil
	}
	saved := make(chan error, 1)
	go func() { saved <- s.UpdateSettings(ctx, s.OutputDir(), edit, noPlaces, false) }()
	<-held
	shut := make(chan struct{})
	go func() { s.Shutdown(); close(shut) }()
	select {
	case <-shut:
	case <-time.After(2 * time.Second):
		t.Fatal("Shutdown waited on a settings edit stuck on a folder")
	}
	if err := <-saved; !errors.Is(err, context.Canceled) {
		t.Errorf("UpdateSettings = %v, want it stopped by the shutdown (context.Canceled)", err)
	}
}

// A settings save that plans again says what it is doing; one that doesn't says nothing.
func TestSaveSettingsTellsThePlansSteps(t *testing.T) {
	ctx := context.Background()
	s, _ := reviewSession(t)
	var heard []vfs.Step
	s.OnPlanStep(func(step vfs.Step) { heard = append(heard, step) })

	if err := s.UpdateSettings(ctx, s.OutputDir(), ignoring(t.TempDir()), noPlaces, true); err != nil {
		t.Fatal(err)
	}
	if len(heard) != 0 {
		t.Errorf("a folder rule, which plans nothing, said %v", heard)
	}
	layout := func(c *config.Settings) error { c.Rules = []string{"device"}; return nil }
	if err := s.UpdateSettings(ctx, s.OutputDir(), layout, noPlaces, true); err != nil {
		t.Fatal(err)
	}
	if want := []vfs.Step{vfs.StepSort, vfs.StepSave}; !slices.Equal(heard, want) {
		t.Errorf("steps heard = %v, want %v", heard, want)
	}
}
