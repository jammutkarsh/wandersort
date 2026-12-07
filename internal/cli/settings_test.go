package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/core/library"
	"github.com/jammutkarsh/wandersort/pkg/install"
	"github.com/jammutkarsh/wandersort/pkg/install/installtest"
	"github.com/jammutkarsh/wandersort/pkg/location"
	"github.com/jammutkarsh/wandersort/pkg/logger"
	"github.com/jammutkarsh/wandersort/pkg/path"
	"github.com/jammutkarsh/wandersort/pkg/tui"
)

// fieldByTitle finds a form field by its title so the tests don't pin the
// wizard's field order.
func fieldByTitle(t *testing.T, fields []*tui.Field, title string) *tui.Field {
	t.Helper()
	f := findField(fields, title)
	if f == nil {
		t.Fatalf("no %q field in the wizard", title)
	}
	return f
}

// setupFields is the layout and home questions of one settings form, and its save.
func setupFields(a *app, geonames func() (*location.Resolver, error)) ([]*tui.Field, func() error) {
	f := a.newSettingsForm(context.Background(), geonames)
	return append(f.layoutFields(), f.homeField()), f.save
}

// findField is fieldByTitle for the cases where the field's absence is the
// thing being asserted.
func findField(fields []*tui.Field, title string) *tui.Field {
	for _, f := range fields {
		if f.Title == title {
			return f
		}
	}
	return nil
}

func TestConfig(t *testing.T) {
	tests := []struct {
		name string
		fn   func(t *testing.T)
	}{
		// The layout (a custom rule list opens the rule step) and home answers
		// are handed over together, for the shell to save.
		{"SaveWritesEverySetting", func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)

			cfg := testConfig(t)
			cfg.Rules = []string{"date", "device"}
			cfg.CollapseLevels = false
			a := &app{Session: library.New(cfg, logger.NewNoopLogger(), testLogFile(t, t.TempDir()))}
			defer a.closeDBs()

			// a place-name database that never opened must not trap the user
			// on the town, nor drop it
			broken := errors.New("location db: database is locked")
			fields, save := setupFields(a, func() (*location.Resolver, error) { return nil, broken })
			var titles []string
			for _, f := range fields {
				titles = append(titles, f.Title)
			}
			want := []string{"How should folders be laid out?", "Which folders inside each month?", "Where's home?"}
			if !reflect.DeepEqual(titles, want) {
				t.Errorf("setup steps = %v, want %v", titles, want)
			}
			layout := fieldByTitle(t, fields, "How should folders be laid out?")
			if *layout.Value != customLayout {
				t.Errorf("rules %v should open as Custom, got %q", cfg.Rules, *layout.Value)
			}
			if fieldByTitle(t, fields, "Which folders inside each month?").Skip() {
				t.Error("a custom layout must ask which folders")
			}

			homeField := fieldByTitle(t, fields, "Where's home?")
			if err := homeField.Validator("  "); err != nil {
				t.Errorf("blank town must stay skippable, got %v", err)
			}
			*homeField.Value = "Indore"
			if err := homeField.Validator("Indore"); err != nil {
				t.Errorf("an unusable locationDB must let a town through, got %v", err)
			}
			if err := save(); err != nil {
				t.Fatalf("save: %v", err)
			}
			if a.settingsToSave == nil {
				t.Fatal("the save handed nothing over")
			}
			got := *a.settingsToSave
			wantSettings := config.Settings{
				Rules:                 []string{"date", "device"},
				CollapseLevels:        false,
				SavedPlacesDateOnly:   cfg.SavedPlacesDateOnly,
				MergeSameLocationDays: cfg.MergeSameLocationDays,
				HomeTown:              "Indore",
				WorkTown:              "Indore", // work is off: same as home
			}
			if !got.Equal(wantSettings) {
				t.Fatalf("handed-over settings = %+v, want %+v", got, wantSettings)
			}
		}},
		{"LayoutPresetsMapToRules", func(t *testing.T) {
			for _, tt := range []struct {
				rules  []string
				choice string
				label  string
			}{
				{nil, "Year › Month › Day › Place", "Year › Month › Day › Place"},
				{[]string{"date", "location"}, "Year › Month › Day › Place", "Year › Month › Day › Place"},
				{[]string{"location"}, "Year › Month › Place", "Year › Month › Place"},
				{[]string{"none"}, customLayout, "Year › Month"},
				{[]string{"date", "device"}, customLayout, "Year › Month › Day › Camera"},
			} {
				if got := layoutChoice(tt.rules); got != tt.choice {
					t.Errorf("layoutChoice(%v) = %q, want %q", tt.rules, got, tt.choice)
				}
				if got := layoutLabel(tt.rules); got != tt.label {
					t.Errorf("layoutLabel(%v) = %q, want %q", tt.rules, got, tt.label)
				}
			}

			a := &app{Session: library.New(testConfig(t), logger.NewNoopLogger(), nil)}
			f := a.newSettingsForm(context.Background(), func() (*location.Resolver, error) { return nil, install.ErrPending })
			f.layout = "Year › Month › Place"
			if got := f.rules(); !reflect.DeepEqual(got, []string{"location"}) {
				t.Errorf("preset rules = %v, want [location]", got)
			}
			f.layout = customLayout
			f.rulesField.Selected = map[string]bool{}
			if got := f.rules(); !reflect.DeepEqual(got, []string{"none"}) {
				t.Errorf("a custom layout with nothing ticked = %v, want [none]", got)
			}
		}},
		// An open library's settings are a list; each row edits a fresh copy, so
		// leaving an edit unsaved changes nothing.
		{"SettingsListEditsOneRow", func(t *testing.T) {
			a := &app{Session: library.New(testConfig(t), logger.NewNoopLogger(), testLogFile(t, t.TempDir()))}
			if err := a.Open(context.Background()); err != nil {
				t.Fatal(err)
			}
			defer a.closeDBs()
			rows := a.settingsRows(context.Background(), func() (*location.Resolver, error) { return nil, install.ErrPending })()
			var labels []string
			for _, r := range rows {
				labels = append(labels, r.Label)
			}
			if want := []string{"Library folder", "Folder layout", "Home", "Extra options", "Ignored folders"}; !reflect.DeepEqual(labels, want) {
				t.Fatalf("rows = %v, want %v", labels, want)
			}
			if rows[0].Edit == nil {
				t.Error("the library folder must be changeable")
			}

			fields, _ := rows[3].Edit()
			group := fields[0]
			// the collapse example shows all three collapsible levels when off
			*group.Subs[0].BoolValue = false
			if ex := group.Subs[0].Example(); !strings.Contains(ex, "iPhone-13") || !strings.Contains(ex, "Portrait") {
				t.Errorf("collapse-off example must show the collapsible levels, got %q", ex)
			}
			// edited but never saved: the next edit starts from the saved settings
			again, save := rows[3].Edit()
			if !*again[0].Subs[0].BoolValue {
				t.Error("an unsaved edit leaked into the next one")
			}
			*again[0].Subs[2].BoolValue = false
			if err := save(); err != nil {
				t.Fatal(err)
			}
			if a.settingsToSave == nil || a.settingsToSave.MergeSameLocationDays {
				t.Error("saving the fine-tuning row must hand the new answer over")
			}
		}},
		// The ignored folders row lists them ticked: unticking one stops
		// ignoring it, and a typed or dropped folder joins them, canonical.
		// Folders sent elsewhere stay, whichever row is saved.
		{"IgnoredFoldersRowAddsAndRemoves", func(t *testing.T) {
			geonames := func() (*location.Resolver, error) { return nil, install.ErrPending }
			none := &app{Session: library.New(testConfig(t), logger.NewNoopLogger(), nil)}
			if fields := none.newSettingsForm(context.Background(), geonames).ignoredFields(); len(fields) != 1 || fields[0].Title != "Which folder to ignore?" {
				t.Errorf("with nothing ignored the edit has %d steps, want only the folder to ignore", len(fields))
			}

			cfg := testConfig(t)
			home, err := path.New().RealPath(os.Getenv("HOME"))
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home) // spelled as the stored folders are, so they show home-relative
			for _, d := range []string{"Wallpapers", "Downloads"} {
				if err := os.Mkdir(filepath.Join(home, d), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			sent := config.FolderRule{Source: "/<trip>", SendTo: "<library folder>"}
			cfg.FolderRules = []config.FolderRule{{Source: path.ToSourcePath(filepath.Join(home, "Wallpapers"))}, sent}
			a := &app{Session: library.New(cfg, logger.NewNoopLogger(), nil)}
			rows := a.settingsRows(context.Background(), geonames)()
			var row tui.SettingRow
			for _, r := range rows {
				if r.Label == "Ignored folders" {
					row = r
				}
			}
			if row.Value != "1 folder" || row.Edit == nil {
				t.Fatalf("ignored folders row = %q (editable %v), want %q", row.Value, row.Edit != nil, "1 folder")
			}

			fields, save := row.Edit()
			kept := fieldByTitle(t, fields, "Which folders stay ignored?")
			wallpapers := "Wallpapers, in your home folder"
			if !reflect.DeepEqual(kept.Options, []string{wallpapers}) || !kept.Selected[wallpapers] {
				t.Errorf("stay ignored: options %v ticked %v, want %q ticked", kept.Options, kept.Selected, wallpapers)
			}
			kept.Selected[wallpapers] = false
			add := fieldByTitle(t, fields, "Which folder to ignore?")
			if err := add.Validator(" "); err != nil {
				t.Errorf("an empty folder must stay skippable, got %v", err)
			}
			if err := add.Validator("~/Missing"); err == nil {
				t.Error("a folder that isn't there must be refused")
			}
			*add.Value = "'~/Downloads' "
			if err := save(); err != nil {
				t.Fatal(err)
			}
			want := []config.FolderRule{sent, {Source: path.ToSourcePath(filepath.Join(home, "Downloads"))}}
			if a.settingsToSave == nil || !reflect.DeepEqual(a.settingsToSave.FolderRules, want) {
				t.Errorf("handed over %+v, want folder rules %+v", a.settingsToSave, want)
			}
			if !a.settingsToSave.SamePlan(cfg.Settings) {
				t.Errorf("the ignored folders row changed more than them: %+v, was %+v", a.settingsToSave, cfg.Settings)
			}

			a.settingsToSave = nil
			fields, save = setupFields(a, geonames)
			*fieldByTitle(t, fields, "Where's home?").Value = "Indore"
			if err := save(); err != nil {
				t.Fatal(err)
			}
			if a.settingsToSave == nil || !reflect.DeepEqual(a.settingsToSave.FolderRules, cfg.FolderRules) {
				t.Errorf("saving home handed over %+v, want folder rules %+v kept", a.settingsToSave, cfg.FolderRules)
			}
		}},
		// A folder dropped on the terminal arrives quoted or backslash-escaped;
		// the library field takes it as the folder it names.
		{"LibraryFieldTakesADroppedFolder", func(t *testing.T) {
			a := &app{Session: library.New(testConfig(t), logger.NewNoopLogger(), nil)}
			f := a.newSettingsForm(context.Background(), func() (*location.Resolver, error) { return nil, install.ErrPending })
			dir := filepath.Join(t.TempDir(), "My Library")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if got := f.typedDir("'" + dir + "' "); got != dir {
				t.Errorf("typedDir(quoted) = %q, want %q", got, dir)
			}
			if err := f.libraryField().Validator("'" + dir + "' "); err != nil {
				t.Errorf("a dropped empty folder should be a valid library, got %v", err)
			}
		}},
		// TestTownFieldsRoundTripARealTown exercises the real geonames path that
		// every other case in this file leaves untouched by passing a nil
		// resolver: with a ready resolver and geonames() reporting no error,
		// suggestTown/townValidator/Canonical must round-trip a real
		// town through SearchByName/exactMatch to its canonical geonames spelling.
		{"TownFieldsRoundTripARealTown", func(t *testing.T) {
			// Resolve against the real machine's ~/.wandersort/location.db
			// *before* HOME gets redirected below — installtest.Resolver reads
			// $HOME itself, and pointing it at a fresh temp dir would make it
			// re-download the ~80MB database instead of reusing the copy
			// already cached on this machine.
			resolver := installtest.Resolver(t)

			cfg := testConfig(t)
			a := &app{Session: library.New(cfg, logger.NewNoopLogger(), testLogFile(t, t.TempDir()))}
			defer a.closeDBs()

			fields, save := setupFields(a, func() (*location.Resolver, error) { return resolver, nil })
			homeField := fieldByTitle(t, fields, "Where's home?")

			// A partial real city name must surface a real geonames entry — the
			// full "city, state, country" form the picker always lists.
			suggestions := homeField.Suggest("Indo")
			found := false
			for _, s := range suggestions {
				if s == "Indore, Madhya Pradesh, India" {
					found = true
				}
			}
			if !found {
				t.Errorf("suggestions for %q = %v, want to include %q", "Indo", suggestions, "Indore, Madhya Pradesh, India")
			}

			// A typed name the geonames database knows validates clean...
			if err := homeField.Validator("indore"); err != nil {
				t.Errorf("known town must validate, got %v", err)
			}
			// ...and a name it has never heard of is accepted as typed — the
			// geonames database missing a village must not trap the user on this field.
			if err := homeField.Validator("Nowhereville Not A Real Town"); err != nil {
				t.Errorf("unknown town must validate as typed, got %v", err)
			}
			if got, err := resolver.Canonical(context.Background(), "Nowhereville Not A Real Town"); err != nil || got != "Nowhereville Not A Real Town" {
				t.Errorf("Canonical(unknown) = %q, %v, want the typed name back", got, err)
			}

			// Canonical resolves the typed spelling to the geonames own — the
			// full "city, state, country" form.
			got, err := resolver.Canonical(context.Background(), "indore")
			if err != nil {
				t.Fatalf("Canonical(%q): %v", "indore", err)
			}
			if want := "Indore, Madhya Pradesh, India"; got != want {
				t.Errorf("Canonical(%q) = %q, want %q", "indore", got, want)
			}

			*homeField.Value = "indore"
			if err := save(); err != nil {
				t.Fatalf("save: %v", err)
			}
			if g := a.settingsToSave; g == nil || g.HomeTown != "Indore, Madhya Pradesh, India" {
				t.Errorf("handed-over settings = %+v, want the canonical geonames spelling of home", g)
			}
		}},
		// TestTreeExample covers the wizard's example renderer: sibling paths must
		// fold their shared prefix into one branch point (the merge-days "no"
		// example), and the note lands on the last line only.
		{"TreeExample", func(t *testing.T) {
			got := treeExample("(note)",
				"2024/08_August/02/IMG_1.jpg",
				"2024/08_August/03/IMG_2.jpg")
			want := "2024\n" +
				"└─ 08_August\n" +
				"   ├─ 02\n" +
				"   │  └─ IMG_1.jpg\n" +
				"   └─ 03\n" +
				"      └─ IMG_2.jpg\n" +
				"\n" +
				"(note)"
			if got != want {
				t.Errorf("treeExample:\n%s\nwant:\n%s", got, want)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, tt.fn)
	}
}
