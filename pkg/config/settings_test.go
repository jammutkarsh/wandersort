package config

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/db/dbtest"
	"github.com/jammutkarsh/wandersort/pkg/path"
)

// A folder is ignored with everything below it; a folder sent elsewhere is
// not ignored, nor is a sibling whose name starts the same.
func TestIgnoredFolder(t *testing.T) {
	s := Settings{FolderRules: []FolderRule{
		{Source: "/photos/wallpapers"},
		{Source: "/photos/trips", SendTo: "Trips"},
	}}
	tests := []struct {
		dir    string
		folder string
	}{
		{"/photos/wallpapers", "/photos/wallpapers"},
		{"/photos/wallpapers/2024/a", "/photos/wallpapers"},
		{"/photos/wallpapers-old", ""},
		{"/photos", ""},
		{"/photos/trips", ""},
	}
	for _, tt := range tests {
		folder, ok := s.IgnoredFolder(filepath.FromSlash(tt.dir))
		if folder != tt.folder || ok != (tt.folder != "") {
			t.Errorf("IgnoredFolder(%q) = %q, %v; want %q", tt.dir, folder, ok, tt.folder)
		}
	}

	everything := Settings{FolderRules: []FolderRule{{Source: "/"}}}
	if _, ok := everything.IgnoredFolder(filepath.FromSlash("/photos")); !ok {
		t.Error("ignoring / must ignore every folder")
	}
}

// A folder is stored as its canonical path however it was typed, once, and
// becomes the one decision about that folder.
func TestIgnoreFolder(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "Wallpapers")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "photo.jpg"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := path.New()
	canonical, err := r.RealPath(real)
	if err != nil {
		t.Fatal(err)
	}
	source := path.ToSourcePath(canonical)

	s := Settings{FolderRules: []FolderRule{
		{Source: source, SendTo: "Backgrounds"},
		{Source: "/elsewhere", SendTo: "Trips"},
	}}
	for _, typed := range []string{filepath.Join(base, "link") + string(filepath.Separator), real} {
		if _, err := s.IgnoreFolder(r, typed); err != nil {
			t.Fatalf("IgnoreFolder(%q): %v", typed, err)
		}
	}
	want := []FolderRule{{Source: "/elsewhere", SendTo: "Trips"}, {Source: source}}
	if !slices.Equal(s.FolderRules, want) {
		t.Errorf("rules = %+v, want %+v", s.FolderRules, want)
	}

	if _, err := s.IgnoreFolder(r, filepath.Join(base, "missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing folder = %v, want fs.ErrNotExist", err)
	}
	if _, err := s.IgnoreFolder(r, filepath.Join(base, "photo.jpg")); !errors.Is(err, path.ErrNotDirectory) {
		t.Errorf("a file = %v, want path.ErrNotDirectory", err)
	}
	if !slices.Equal(s.FolderRules, want) {
		t.Errorf("a refused folder changed the rules: %+v", s.FolderRules)
	}
}

// Folder rules wait for the next scan; everything else is the plan's now.
func TestSamePlan(t *testing.T) {
	base := Settings{Rules: []string{"date"}, FolderRules: []FolderRule{{Source: "/a"}, {Source: "/t", SendTo: "T"}}}
	tests := []struct {
		name  string
		other Settings
		same  bool
	}{
		{"another ignored folder", Settings{Rules: []string{"date"}, FolderRules: []FolderRule{{Source: "/t", SendTo: "T"}, {Source: "/b"}}}, true},
		{"another layout", Settings{Rules: []string{"location"}, FolderRules: base.FolderRules}, false},
		{"a folder sent elsewhere", Settings{Rules: []string{"date"}, FolderRules: []FolderRule{{Source: "/a"}, {Source: "/t", SendTo: "U"}}}, true},
		{"no rules", Settings{Rules: []string{"date"}}, true},
	}
	for _, tt := range tests {
		if got := base.SamePlan(tt.other); got != tt.same {
			t.Errorf("%s: SamePlan = %v, want %v", tt.name, got, tt.same)
		}
	}
}

// A rule whose folder isn't here (a drive unplugged) stays saved but isn't
// listed; dropping a folder's rule removes only that one, whatever it is.
func TestFolderRulesHereAndDropped(t *testing.T) {
	r := path.New()
	base, err := r.RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	here := path.ToSourcePath(base) // canonical, as rules store folders
	gone := path.ToSourcePath(filepath.Join(base, "unplugged"))
	s := Settings{FolderRules: []FolderRule{{Source: gone, SendTo: "Gone"}, {Source: here}, {Source: "/<other>"}}}
	if got, want := s.FolderRulesHere(context.Background(), DiskSpelling), []FolderRule{{Source: here}}; !slices.Equal(got, want) {
		t.Errorf("FolderRulesHere = %+v, want %+v", got, want)
	}
	if len(s.FolderRules) != 3 {
		t.Errorf("listing changed the rules: %+v", s.FolderRules)
	}
	shared := s // a copy of the settings shares the rules
	s.DropFolderRule(r, path.FromSourcePath(gone))
	if want := []FolderRule{{Source: here}, {Source: "/<other>"}}; !slices.Equal(s.FolderRules, want) || shared.FolderRules[0].Source != gone {
		t.Errorf("after dropping %s: rules %+v (a copy %+v); want %+v, the copy untouched", gone, s.FolderRules, shared.FolderRules, want)
	}
}

// A rule matches its folder under every spelling a scan, plan or copy meets:
// stored, as the drive spells it now, and as files were recorded under it,
// a parent's spelling included. A folder gone keeps its stored spelling alone.
func TestResolved(t *testing.T) {
	d := dbtest.New(t)
	dbtest.SeedFile(t, d, 1, "/x/Walls", "a.jpg", 1)     // recorded before a rename
	dbtest.SeedFile(t, d, 2, "/X/walls/sub", "b.jpg", 1) // a parent's other spelling
	dbtest.SeedFile(t, d, 3, "/x/Walls2", "c.jpg", 1)    // another folder
	onDisk := func(dir string) (string, error) {
		if strings.EqualFold(path.ToSourcePath(dir), "/x/walls") {
			return "/x/walls", nil
		}
		return "", fs.ErrNotExist
	}
	gone := FolderRule{Source: "/unplugged"}
	walls := FolderRule{Source: "/x/WALLS", SendTo: "Walls"}
	s := Settings{FolderRules: []FolderRule{gone, walls}}
	want := []FolderRule{gone, walls, {Source: "/x/walls", SendTo: "Walls"}, {Source: "/X/walls", SendTo: "Walls"}, {Source: "/x/Walls", SendTo: "Walls"}}
	if got := s.Resolved(context.Background(), d, onDisk).FolderRules; !slices.Equal(got, want) {
		t.Errorf("Resolved rules = %+v, want %+v", got, want)
	}
	if len(s.FolderRules) != 2 {
		t.Errorf("Resolved changed the settings it read: %+v", s.FolderRules)
	}
}

// A folder that never answers (a hung network share) costs at most until the
// caller stops: its rule keeps its stored spelling, and the rest still resolve.
func TestResolvedGivesUpOnAFolderThatDoesNotAnswer(t *testing.T) {
	hung := make(chan struct{})
	defer close(hung)
	spell := func(dir string) (string, error) {
		if path.ToSourcePath(dir) == "/share/walls" {
			<-hung
		}
		return path.ToSourcePath(strings.ToLower(dir)), nil
	}
	s := Settings{FolderRules: []FolderRule{{Source: "/share/walls"}, {Source: "/x/Junk"}}}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	done := make(chan []FolderRule, 1)
	go func() { done <- s.Resolved(ctx, nil, spell).FolderRules }()
	select {
	case got := <-done:
		want := []FolderRule{{Source: "/share/walls"}, {Source: "/x/Junk"}, {Source: "/x/junk"}}
		if !slices.Equal(got, want) {
			t.Errorf("Resolved rules = %+v, want %+v: the hung folder costs the others nothing", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Resolved waited on a folder that never answers")
	}
}

// A rule whose folder doesn't answer still matches the files recorded under
// its other spellings, unchecked: a copy that leaves one out tries again
// next time, while one that copies an ignored file can't take it back.
func TestResolvedMatchesRecordedSpellingsOfAFolderThatDoesNotAnswer(t *testing.T) {
	d := dbtest.New(t)
	dbtest.SeedFile(t, d, 1, "/share/junk", "a.jpg", 1) // recorded before a rename in letter case
	hung := make(chan struct{})
	defer close(hung)
	spell := func(string) (string, error) { <-hung; return "", nil }
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	s := Settings{FolderRules: []FolderRule{{Source: "/share/Junk"}}}
	want := []FolderRule{{Source: "/share/Junk"}, {Source: "/share/junk"}}
	if got := s.Resolved(ctx, d, spell).FolderRules; !slices.Equal(got, want) {
		t.Errorf("Resolved rules = %+v, want %+v", got, want)
	}
}

// caseRenamed makes base/Junk, renames it base/junk, and skips the test on a
// drive that tells letter case apart (there they are two folders).
func caseRenamed(t *testing.T) (old, now string) {
	t.Helper()
	base, err := path.New().RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	old, now = filepath.Join(base, "Junk"), filepath.Join(base, "junk")
	if err := os.Mkdir(old, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(old, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); err != nil {
		t.Skip("this drive tells letter case apart: the renamed folder is another folder")
	}
	return old, now
}

// A folder's rule is found under the spelling it was saved, after a rename
// in letter case, and changing it keeps that spelling.
func TestFolderRuleOfFollowsACaseRename(t *testing.T) {
	r := path.New()
	old, now := caseRenamed(t)
	saved := FolderRule{Source: path.ToSourcePath(old)}
	s := Settings{FolderRules: []FolderRule{saved}}
	if got, ok := s.FolderRuleOf(r, now); !ok || got != saved {
		t.Errorf("FolderRuleOf(%s) = %+v, %v; want %+v", now, got, ok, saved)
	}
	if rule, err := s.Decide(r, now, "junk"); err != nil || rule.Source != saved.Source || len(s.FolderRules) != 1 {
		t.Errorf("Decide = %+v, %v; rules %+v; want the one rule changed, spelled as saved", rule, err, s.FolderRules)
	}
}

// Two rules naming one folder under two spellings (a whole-settings save may
// hold both) are both one folder's: dropping it drops both, deciding about
// it leaves one.
func TestRulesOfOneFolderUnderTwoSpellings(t *testing.T) {
	r := path.New()
	old, now := caseRenamed(t)
	both := []FolderRule{{Source: path.ToSourcePath(old)}, {Source: path.ToSourcePath(now), SendTo: "junk"}}
	s := Settings{FolderRules: slices.Clone(both)}
	s.DropFolderRule(r, now)
	if len(s.FolderRules) != 0 {
		t.Errorf("after dropping the folder's rule: %+v, want none", s.FolderRules)
	}
	s = Settings{FolderRules: slices.Clone(both)}
	if _, err := s.IgnoreFolder(r, now); err != nil || len(s.FolderRules) != 1 {
		t.Errorf("after ignoring the folder: %+v (%v), want one rule", s.FolderRules, err)
	}
}

// A look that answers just as the caller stops gives a spelling nobody reads:
// run under -race, it shows the given-up look never shares what it writes.
func TestResolvedGivesUpCleanly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	spell := func(dir string) (string, error) {
		<-ctx.Done() // answers as the caller stops
		return path.ToSourcePath(strings.ToLower(dir)), nil
	}
	s := Settings{FolderRules: []FolderRule{{Source: "/x/Junk"}}}
	done := make(chan []FolderRule, 1)
	go func() { done <- s.Resolved(ctx, nil, spell).FolderRules }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	if got := <-done; !slices.Equal(got, s.FolderRules) && !slices.Equal(got, append(slices.Clone(s.FolderRules), FolderRule{Source: "/x/junk"})) {
		t.Errorf("Resolved rules = %+v", got)
	}
	time.Sleep(20 * time.Millisecond) // let the given-up look write
}

// WithinBudget says why it stopped waiting: the caller's cancel as itself,
// a folder that ran out of time as ErrNoAnswer, worded for a person.
func TestWithinBudgetSaysWhyItStopped(t *testing.T) {
	hung := make(chan struct{})
	defer close(hung)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := WithinBudget(ctx, func() error { <-hung; return nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("WithinBudget after a cancel = %v, want context.Canceled", err)
	}
	if !strings.HasPrefix(ErrNoAnswer.Error(), "a folder ") {
		t.Errorf("ErrNoAnswer = %q, want it to name what didn't answer", ErrNoAnswer)
	}
}

// A look that panics is an error, not a crash that leaves the terminal raw:
// WithinBudget hands it back, and Resolved keeps that rule's stored spelling.
func TestALookThatPanicsIsAnError(t *testing.T) {
	if err := WithinBudget(context.Background(), func() error { panic("disk driver") }); err == nil || !strings.Contains(err.Error(), "disk driver") {
		t.Errorf("WithinBudget of a panic = %v, want an error naming it", err)
	}
	s := Settings{FolderRules: []FolderRule{{Source: "/x/Junk"}}}
	if got := s.Resolved(context.Background(), nil, func(string) (string, error) { panic("disk driver") }).FolderRules; !slices.Equal(got, s.FolderRules) {
		t.Errorf("Resolved with a panicking look = %+v, want the stored rules", got)
	}
}

// Listing the rules whose folders are here never waits on one that doesn't
// answer (a hung network share): it is left off the list, the rest listed.
func TestFolderRulesHereLeavesOutAFolderThatDoesNotAnswer(t *testing.T) {
	hung := make(chan struct{})
	defer close(hung)
	spell := func(dir string) (string, error) {
		if path.ToSourcePath(dir) == "/share" {
			<-hung
		}
		return path.ToSourcePath(dir), nil
	}
	s := Settings{FolderRules: []FolderRule{{Source: "/share"}, {Source: "/x/walls", SendTo: "walls"}}}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	done := make(chan []FolderRule, 1)
	go func() { done <- s.FolderRulesHere(ctx, spell) }()
	select {
	case got := <-done:
		if want := []FolderRule{{Source: "/x/walls", SendTo: "walls"}}; !slices.Equal(got, want) {
			t.Errorf("FolderRulesHere = %+v, want %+v", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("FolderRulesHere waited on a folder that never answers")
	}
}
