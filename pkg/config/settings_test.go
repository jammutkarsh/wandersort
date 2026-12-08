package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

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

// Ignored folders change what a scan records, not how the plan is laid out.
func TestSamePlan(t *testing.T) {
	base := Settings{Rules: []string{"date"}, FolderRules: []FolderRule{{Source: "/a"}, {Source: "/t", SendTo: "T"}}}
	tests := []struct {
		name  string
		other Settings
		same  bool
	}{
		{"another ignored folder", Settings{Rules: []string{"date"}, FolderRules: []FolderRule{{Source: "/t", SendTo: "T"}, {Source: "/b"}}}, true},
		{"another layout", Settings{Rules: []string{"location"}, FolderRules: base.FolderRules}, false},
		{"a folder sent elsewhere", Settings{Rules: []string{"date"}, FolderRules: []FolderRule{{Source: "/a"}, {Source: "/t", SendTo: "U"}}}, false},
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
	here := path.ToSourcePath(t.TempDir())
	gone := path.ToSourcePath(filepath.Join(t.TempDir(), "unplugged"))
	s := Settings{FolderRules: []FolderRule{{Source: gone, SendTo: "Gone"}, {Source: here}, {Source: "/<other>"}}}
	if got, want := s.FolderRulesHere(), []FolderRule{{Source: here}}; !slices.Equal(got, want) {
		t.Errorf("FolderRulesHere = %+v, want %+v", got, want)
	}
	if len(s.FolderRules) != 3 {
		t.Errorf("listing changed the rules: %+v", s.FolderRules)
	}
	shared := s // a copy of the settings shares the rules
	s.DropFolderRule(gone)
	if want := []FolderRule{{Source: here}, {Source: "/<other>"}}; !slices.Equal(s.FolderRules, want) || shared.FolderRules[0].Source != gone {
		t.Errorf("after dropping %s: rules %+v (a copy %+v); want %+v, the copy untouched", gone, s.FolderRules, shared.FolderRules, want)
	}
}

// A rule matches its folder as the drive spells it now as well as stored;
// one whose folder is gone keeps its stored spelling alone.
func TestOnDisk(t *testing.T) {
	r := path.New()
	base, err := r.RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	old, now := filepath.Join(base, "Walls"), filepath.Join(base, "walls")
	if err := os.Mkdir(old, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(old, now); err != nil {
		t.Fatal(err)
	}
	gone := FolderRule{Source: path.ToSourcePath(filepath.Join(base, "unplugged"))}
	renamed := FolderRule{Source: path.ToSourcePath(old), SendTo: "Walls"}
	s := Settings{FolderRules: []FolderRule{gone, renamed}}
	want := []FolderRule{gone, renamed}
	if _, err := os.Stat(old); err == nil { // the drive folds case: one folder, two spellings
		want = append(want, FolderRule{Source: path.ToSourcePath(now), SendTo: "Walls"})
	}
	if got := s.OnDisk(r).FolderRules; !slices.Equal(got, want) {
		t.Errorf("OnDisk rules = %+v, want %+v", got, want)
	}
	if len(s.FolderRules) != 2 {
		t.Errorf("OnDisk changed the settings it read: %+v", s.FolderRules)
	}
}
