package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jammutkarsh/wandersort/pkg/db/dbtest"
)

// TestSettings covers the round trip through a library's own database: a
// library that never saw the wizard reads back the defaults, and a saved
// setting survives — including the false bools, which must be stored, not
// dropped as "unset".
func TestSettings(t *testing.T) {
	ctx := context.Background()
	database := dbtest.New(t)

	got, err := LoadSettings(ctx, database)
	if err != nil {
		t.Fatalf("LoadSettings on a fresh library: %v", err)
	}
	if !got.Equal(DefaultSettings()) {
		t.Fatalf("fresh library = %+v, want the defaults %+v", got, DefaultSettings())
	}

	want := Settings{
		Rules:                 []string{"date", "location"},
		CollapseLevels:        false,
		SavedPlacesDateOnly:   false,
		MergeSameLocationDays: true,
		HomeTown:              "Delhi",
		WorkTown:              "Gurugram",
		FolderRules:           []FolderRule{{Source: "/<folder>"}, {Source: "/<trip>", SendTo: "<library folder>"}},
	}
	if err := SaveSettings(ctx, database, want); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	if got, err = LoadSettings(ctx, database); err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if !got.Equal(want) {
		t.Fatalf("round trip = %+v, want %+v", got, want)
	}

	// Saving again replaces the one row rather than adding a second.
	want.Rules = nil
	if err := SaveSettings(ctx, database, want); err != nil {
		t.Fatalf("SaveSettings (second): %v", err)
	}
	if got, err = LoadSettings(ctx, database); err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if len(got.Rules) != 0 {
		t.Errorf("rules = %v, want empty after the second save", got.Rules)
	}
}

// TestSettingsAreThisLibrarys: two libraries keep their own rules.
func TestSettingsAreThisLibrarys(t *testing.T) {
	ctx := context.Background()
	a, b := dbtest.New(t), dbtest.New(t)
	if err := SaveSettings(ctx, a, Settings{Rules: []string{"device"}}); err != nil {
		t.Fatal(err)
	}
	if err := SaveSettings(ctx, b, Settings{Rules: []string{"location"}}); err != nil {
		t.Fatal(err)
	}
	got, err := LoadSettings(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Rules, []string{"device"}) {
		t.Errorf("library A's rules = %v, want its own [device]", got.Rules)
	}
}

func TestSettingsEqual(t *testing.T) {
	base := Settings{Rules: []string{"date"}, CollapseLevels: true, HomeTown: "Indore"}
	same := Settings{Rules: []string{"date"}, CollapseLevels: true, HomeTown: "Indore"}
	if !base.Equal(same) {
		t.Error("identical settings must compare equal — a save that changes nothing throws no plan away")
	}
	for name, other := range map[string]Settings{
		"rules":    {Rules: []string{"location"}, CollapseLevels: true, HomeTown: "Indore"},
		"toggle":   {Rules: []string{"date"}, CollapseLevels: false, HomeTown: "Indore"},
		"homeTown": {Rules: []string{"date"}, CollapseLevels: true, HomeTown: "Bhopal"},
		"workTown": {Rules: []string{"date"}, CollapseLevels: true, HomeTown: "Indore", WorkTown: "Bhopal"},
	} {
		if base.Equal(other) {
			t.Errorf("a changed %s must not compare equal", name)
		}
	}
}

func TestHistory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if got := cfg.History(); got != nil {
		t.Fatalf("history with no file = %v, want nil", got)
	}

	first := filepath.Join(home, "first")
	second := filepath.Join(home, "second")
	for _, dir := range []string{first, second} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := cfg.Remember(dir); err != nil {
			t.Fatalf("Remember: %v", err)
		}
	}
	if got := cfg.History(); !slices.Equal(got, []string{second, first}) {
		t.Errorf("history = %v, want the newest first", got)
	}

	// Opening the older one again moves it to the front, it doesn't duplicate.
	if err := cfg.Remember(first); err != nil {
		t.Fatal(err)
	}
	if got := cfg.History(); !slices.Equal(got, []string{first, second}) {
		t.Errorf("history after re-opening = %v, want [first second]", got)
	}

	// A library that isn't there any more (unplugged drive, deleted folder)
	// is left out as the list is read, but kept for when it comes back.
	if err := os.Remove(second); err != nil {
		t.Fatal(err)
	}
	if got := cfg.History(); !slices.Equal(got, []string{first}) {
		t.Errorf("history = %v, want the missing folder left out", got)
	}
	if err := cfg.Remember(first); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(second, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := cfg.History(); !slices.Equal(got, []string{first, second}) {
		t.Errorf("history = %v, want the folder back once it exists again", got)
	}
}

// A crash while the history is written must not empty it: the missing-library
// refusal reads it. The old file stays whole until the new one replaces it.
func TestRememberNeverRewritesTheHistoryInPlace(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg, err := New()
	if err != nil {
		t.Fatal(err)
	}
	first, second := filepath.Join(home, "first"), filepath.Join(home, "second")
	if err := cfg.Remember(first); err != nil {
		t.Fatal(err)
	}
	// a second name for the old file: a rewrite in place shows through it, a
	// replacement does not (an open handle would do, but Windows refuses to
	// rename over an open file)
	old := filepath.Join(home, "old-history")
	if err := os.Link(filepath.Join(cfg.appDir, historyFileName), old); err != nil {
		t.Fatal(err)
	}

	if err := cfg.Remember(second); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(old)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != first+"\n" {
		t.Errorf("the old history file now reads %q, want it untouched: %q", got, first+"\n")
	}
	if h, err := cfg.readHistory(historyFileName); err != nil || !slices.Equal(h, []string{second, first}) {
		t.Errorf("history = %v, want [second first]", h)
	}
}

func TestHistoryCap(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg, err := New()
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxHistory + 10 {
		dir := filepath.Join(home, fmt.Sprintf("lib%03d", i))
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := cfg.Remember(dir); err != nil {
			t.Fatal(err)
		}
	}
	got := cfg.History()
	if len(got) != maxHistory {
		t.Fatalf("history holds %d entries, want the cap of %d", len(got), maxHistory)
	}
	if got[0] != filepath.Join(home, fmt.Sprintf("lib%03d", maxHistory+9)) {
		t.Errorf("history[0] = %q, want the most recent", got[0])
	}
}

// TestNewOpensTheLastLibrary is why the history exists at all: `wandersort
// review` with no --output-path opens the library the last scan filled.
func TestNewOpensTheLastLibrary(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg, err := New()
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.OutputDir(); got != filepath.Join(home, DefaultLibrary) {
		t.Errorf("first launch = %q, want the default library folder", got)
	}

	lib := filepath.Join(home, "Photos")
	if err := os.Mkdir(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Remember(lib); err != nil {
		t.Fatal(err)
	}
	next, err := New()
	if err != nil {
		t.Fatal(err)
	}
	if got := next.OutputDir(); got != lib {
		t.Errorf("next launch = %q, want the most recently used library %q", got, lib)
	}
}

func TestCheckLibrary(t *testing.T) {
	tests := []struct {
		name    string
		files   []string // nil = folder does not exist
		wantErr bool
	}{
		{"missing folder", nil, false},
		{"empty folder", []string{}, false},
		{"existing library", []string{defaultDBFileName, "2024"}, false},
		{"only OS clutter and a leftover lock", []string{".DS_Store", "Thumbs.db", "desktop.ini", ".wandersort.lock"}, false},
		{"only a front end's own files", []string{".wandersort-ai.db", ".wandersort-ai.db-wal"}, false},
		{"leftover files of an older library", []string{".wandersort.log"}, true},
		{"foreign content", []string{".DS_Store", "Goa Trip"}, true},
		{"backup without its database", []string{".wandersort.db.zst", "2024"}, true},
		{"backup beside an empty database file", []string{defaultDBFileName, ".wandersort.db.zst"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "lib")
			if tt.files != nil {
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				for _, f := range tt.files {
					if err := os.WriteFile(filepath.Join(dir, f), nil, 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			err := CheckLibrary(dir)
			if (err != nil) != tt.wantErr {
				t.Fatalf("CheckLibrary() = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil && !strings.Contains(err.Error(), dir) {
				t.Errorf("error %q does not name the folder", err)
			}
			if slices.Contains(tt.files, ".wandersort.db.zst") && !errors.Is(err, ErrBackupOnly) {
				t.Errorf("error %v is not ErrBackupOnly", err)
			}
		})
	}
}

// SavedPlaces lists each everyday place once: a work town left as the home
// town is one place, not two anchors that would qualify each other's names.
func TestSavedPlaces(t *testing.T) {
	for _, tt := range []struct {
		home, work string
		want       []string
	}{
		{"", "", nil},
		{"A", "", []string{"A"}},
		{"A", "A", []string{"A"}},
		{"A", "B", []string{"A", "B"}},
		{"", "B", []string{"B"}},
	} {
		got := Settings{HomeTown: tt.home, WorkTown: tt.work}.SavedPlaces()
		if !slices.Equal(got, tt.want) {
			t.Errorf("SavedPlaces(%q, %q) = %v, want %v", tt.home, tt.work, got, tt.want)
		}
	}
}

// A library never holds another one, whether the folder inside it exists yet or not.
func TestCheckLibraryRefusesAFolderInsideALibrary(t *testing.T) {
	lib := filepath.Join(t.TempDir(), "lib")
	inner := filepath.Join(lib, "2025", "12_December")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lib, defaultDBFileName), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{inner, filepath.Join(inner, "27")} {
		err := CheckLibrary(dir)
		if err == nil || !strings.Contains(err.Error(), "inside the library") {
			t.Errorf("CheckLibrary(%s) = %v, want a refusal naming the library", dir, err)
		}
	}
	if err := CheckLibrary(lib); err != nil {
		t.Errorf("the library itself must stay usable: %v", err)
	}
}

// Errors name a folder the way the screens do, not by its absolute path.
func TestCheckLibraryNamesFoldersFriendly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	lib := filepath.Join(home, "Library")
	if err := os.MkdirAll(filepath.Join(lib, "2025"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lib, defaultDBFileName), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	err := CheckLibrary(filepath.Join(lib, "2025"))
	if err == nil || strings.Contains(err.Error(), home) || !strings.Contains(err.Error(), filepath.Join("Library", "2025")+", in your home folder") {
		t.Errorf("error = %v, want the folders named relative to home with no absolute path", err)
	}
}

// An app folder given to NewAt holds the app's own files, library history
// included; nothing lands in the default one.
func TestNewAtKeepsAppFilesThere(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	appDir := filepath.Join(t.TempDir(), "app")
	cfg, err := NewAt(appDir)
	if err != nil {
		t.Fatal(err)
	}
	lib := filepath.Join(t.TempDir(), "lib")
	if err := cfg.Remember(lib); err != nil {
		t.Fatal(err)
	}
	again, err := NewAt(appDir)
	if err != nil {
		t.Fatal(err)
	}
	if again.OutputDir() != lib || !strings.HasPrefix(again.LogDir, appDir) {
		t.Errorf("NewAt(%q): library %q, logs %q; want the remembered library and logs under the app folder", appDir, again.OutputDir(), again.LogDir)
	}
	if _, err := os.Stat(filepath.Join(home, ".wandersort")); !os.IsNotExist(err) {
		t.Errorf("default app folder created: %v", err)
	}
}

// Libraries remembered at once (two processes opening two libraries) are all
// kept: the history is read and replaced under one lock.
func TestRememberAtOnceLosesNoLibrary(t *testing.T) {
	cfg, err := NewAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const libraries = 20
	var wg sync.WaitGroup
	for i := range libraries {
		wg.Go(func() {
			if err := cfg.Remember(fmt.Sprintf("/libraries/%02d", i)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got, err := cfg.readHistory(historyFileName); err != nil || len(got) != libraries {
		t.Errorf("history holds %d libraries, want %d: %v, %v", len(got), libraries, got, err)
	}
}

// On macOS and Windows a missing library is refused however its letters are
// cased: the disk would take that spelling for the same folder.
func TestCheckRememberedIgnoresLetterCase(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("folder names are case-sensitive here")
	}
	cfg, err := NewAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(t.TempDir(), "Photos")
	if err := cfg.Remember(gone); err != nil {
		t.Fatal(err)
	}
	if err := cfg.CheckRemembered(filepath.Join(filepath.Dir(gone), "photos")); !errors.Is(err, ErrLibraryMissing) {
		t.Errorf("CheckRemembered(other case) = %v, want ErrLibraryMissing", err)
	}
}

// A missing library is refused through a symlinked parent too.
func TestCheckRememberedThroughASymlink(t *testing.T) {
	cfg, err := NewAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	if err := cfg.Remember(filepath.Join(real, "photos")); err != nil {
		t.Fatal(err)
	}
	if err := cfg.CheckRemembered(filepath.Join(link, "photos")); !errors.Is(err, ErrLibraryMissing) {
		t.Errorf("CheckRemembered(through a link) = %v, want ErrLibraryMissing", err)
	}
}

// Forgetting a scanned folder takes only that one off the list; the rest keep their order.
func TestForgetSource(t *testing.T) {
	cfg, err := NewAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, name := range []string{"a", "b", "c"} {
		dir := filepath.Join(t.TempDir(), name)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := cfg.RememberSource(dir); err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, dir)
	}
	if err := cfg.ForgetSource(dirs[1]); err != nil {
		t.Fatalf("ForgetSource: %v", err)
	}
	if got, want := cfg.SourceHistory(), []string{dirs[2], dirs[0]}; !slices.Equal(got, want) {
		t.Errorf("source history = %v, want %v", got, want)
	}
}

// A history that can't be read is no empty one: nothing is written over it, and
// a folder without a library is refused, since it may be a missing one.
func TestUnreadableHistoryIsKept(t *testing.T) {
	cfg, err := NewAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(t.TempDir(), "photos")
	for _, step := range []struct {
		name    string
		file    string
		history func() error
	}{
		{"forget a source", sourceHistoryFileName, func() error { return cfg.ForgetSource(gone) }},
		{"remember a source", sourceHistoryFileName, func() error { return cfg.RememberSource("/other") }},
		{"remember a library", historyFileName, func() error { return cfg.Remember("/other") }},
		{"check a library", historyFileName, func() error { return cfg.CheckRemembered(gone) }},
	} {
		t.Run(step.name, func(t *testing.T) {
			file := filepath.Join(cfg.appDir, step.file)
			if err := os.WriteFile(file, []byte(gone+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(file, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(file, 0o644) }) // on Windows it is only read-only, which stops the next step's write
			if _, err := os.ReadFile(file); err == nil {
				t.Skip("this user can read any file")
			}
			err := step.history()
			if !errors.Is(err, ErrHistoryUnreadable) {
				t.Errorf("error = %v, want ErrHistoryUnreadable", err)
			}
			if err := os.Chmod(file, 0o644); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(file); err != nil || string(data) != gone+"\n" {
				t.Errorf("history = %q, %v; want it as it was", data, err)
			}
		})
	}
}
