package cli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/location"
	"github.com/jammutkarsh/wandersort/pkg/path"
	"github.com/jammutkarsh/wandersort/pkg/tui"
)

// rulesShell is a shell over an open library, wide enough for a temporary
// folder's whole path on its Add tab.
func rulesShell(t *testing.T) shellModel {
	t.Helper()
	m := testShell(t)
	if err := m.a.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.w = 240
	m.place(tabScan, m.a.newHomeScreen(m.ctx, nil))
	return m
}

// folder makes a folder and returns it, with its source as a rule stores it.
func folder(t *testing.T, name string) (dir, source string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	real, err := path.New().RealPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, path.ToSourcePath(real)
}

// landSave saves what was handed over, as the shell's save would, and tells
// the shell, then lists the rules as the command it returns would.
func landSave(t *testing.T, m shellModel) shellModel {
	t.Helper()
	noPlaces := func(context.Context) (*location.Resolver, error) { return nil, nil }
	if err := m.a.Session.SaveSettings(context.Background(), *m.a.settingsToSave, noPlaces); err != nil {
		t.Fatal(err)
	}
	next, _ := m.Update(replanDoneMsg{})
	return listed(next.(shellModel))
}

// listed is m once the folders of the rules it shows were looked for, as the
// listing command the shell returns does.
func listed(m shellModel) shellModel {
	next, _ := m.Update(m.listRules()())
	return next.(shellModel)
}

func addTab(m shellModel) string {
	return strings.ReplaceAll(ansi.Strip(m.screens[tabScan].View()), " ", " ")
}

// The shell's Add tab offers the folder modes: ctrl+t names the next one.
func TestAddTabOffersFolderModes(t *testing.T) {
	if v := addTab(testShell(t)); !strings.Contains(v, "ctrl+t copy as is") {
		t.Errorf("the Add tab should offer copy as is:\n%s", v)
	}
}

// A folder made copy as is on the Add tab is saved as a rule named after it
// and listed with the folder it goes to; ignoring it then replaces that rule,
// and adding it plainly drops the rule.
func TestAddTabSavesFolderRules(t *testing.T) {
	m := rulesShell(t)
	dir, source := folder(t, "My walls")

	next, _ := m.Update(tui.FolderRuleMsg{Dirs: []string{dir}, Mode: tui.ModeCopyAsIs})
	m = listed(next.(shellModel))
	want := []config.FolderRule{{Source: source, SendTo: "My-walls"}}
	if m.a.settingsToSave == nil || !slices.Equal(m.a.settingsToSave.FolderRules, want) {
		t.Fatalf("handed over %+v, want rules %+v", m.a.settingsToSave, want)
	}
	if v := addTab(m); !strings.Contains(v, "→ My-walls/") || !strings.Contains(v, "Copying") {
		t.Errorf("the Add tab should list the folder and say it is copied as is:\n%s", v)
	}
	m = landSave(t, m)

	next, _ = m.Update(tui.FolderRuleMsg{Dirs: []string{dir}, Mode: tui.ModeIgnore})
	m = next.(shellModel)
	if want := []config.FolderRule{{Source: source}}; m.a.settingsToSave == nil || !slices.Equal(m.a.settingsToSave.FolderRules, want) {
		t.Fatalf("ignoring it after: handed over %+v, want rules %+v", m.a.settingsToSave, want)
	}
	m = landSave(t, m)

	next, _ = m.Update(tui.FolderRuleMsg{Dirs: []string{dir}, Mode: tui.ModeAdd})
	m = next.(shellModel)
	if m.a.settingsToSave == nil || len(m.a.settingsToSave.FolderRules) != 0 {
		t.Fatalf("removing it: handed over %+v, want no rules", m.a.settingsToSave)
	}
	m = landSave(t, m)
	if v := addTab(m); strings.Contains(v, " ignored") || strings.Contains(v, "→ My-walls/") {
		t.Errorf("a removed rule is still listed:\n%s", v)
	}
}

// A rule that re-plans over Organise edits asks first and hands nothing over
// until confirmed; ignoring a folder re-plans nothing, so it doesn't ask.
func TestAddTabAsksBeforeEditsStartOver(t *testing.T) {
	m := rulesShell(t)
	draft := filepath.Join(m.a.OutputDir(), vfs.DraftFileName)
	if err := os.WriteFile(draft, []byte(`{"seq":1,"op":"drop"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	walls, _ := folder(t, "walls")

	next, _ := m.Update(tui.FolderRuleMsg{Dirs: []string{walls}, Mode: tui.ModeCopyAsIs})
	m = next.(shellModel)
	if m.a.settingsToSave != nil || !strings.Contains(addTab(m), "Organise edits") {
		t.Fatalf("handed over %+v; want nothing yet and a question:\n%s", m.a.settingsToSave, addTab(m))
	}
	next, _ = m.Update(tui.KeyMsgFor("left")) // yes
	m = next.(shellModel)
	next, cmd := m.Update(tui.KeyMsgFor("enter"))
	m = next.(shellModel)
	if cmd == nil {
		t.Fatal("yes sent nothing")
	}
	next, _ = m.Update(cmd())
	m = next.(shellModel)
	if m.a.settingsToSave == nil || !strings.Contains(addTab(m), "start over") {
		t.Fatalf("confirmed: handed over %+v; want it saved and the receipt saying the edits start over:\n%s", m.a.settingsToSave, addTab(m))
	}
	m.a.settingsToSave = nil

	skip, _ := folder(t, "skip")
	next, _ = m.Update(tui.FolderRuleMsg{Dirs: []string{skip}, Mode: tui.ModeIgnore})
	m = next.(shellModel)
	if m.a.settingsToSave == nil || strings.Contains(addTab(m), "start over") {
		t.Errorf("ignoring: handed over %+v; want it saved without a question:\n%s", m.a.settingsToSave, addTab(m))
	}
}

// Folders dropped together are one change, saved in one go with both rules
// and one receipt naming each.
func TestAddTabSavesFoldersDroppedTogether(t *testing.T) {
	m := rulesShell(t)
	first, firstSource := folder(t, "first")
	second, secondSource := folder(t, "second")
	next, _ := m.Update(tui.FolderRuleMsg{Dirs: []string{first, second}, Mode: tui.ModeIgnore})
	m = next.(shellModel)
	want := []config.FolderRule{{Source: firstSource}, {Source: secondSource}}
	if m.a.settingsToSave == nil || !slices.Equal(m.a.settingsToSave.FolderRules, want) {
		t.Fatalf("handed over %+v, want rules %+v", m.a.settingsToSave, want)
	}
	if v := addTab(m); strings.Count(v, "Ignoring") != 2 {
		t.Errorf("the receipt should name both folders:\n%s", v)
	}
	// a second change while the first saves is refused, and says why
	next, _ = m.Update(tui.FolderRuleMsg{Dirs: []string{first}, Mode: tui.ModeAdd})
	if v := addTab(next.(shellModel)); !strings.Contains(v, "still saving the new settings") {
		t.Errorf("a change while one saves should say the settings are still saving:\n%s", v)
	}
}

// The Add tab is built before the library opens; once it is open, the tab
// lists the rules the library holds.
func TestAddTabListsTheLibrarysRulesOnceOpen(t *testing.T) {
	m := testShell(t)
	m.w = 240
	m.place(tabScan, m.a.newHomeScreen(m.ctx, nil))
	dir, source := folder(t, "walls")
	saved := config.DefaultSettings()
	saved.FolderRules = []config.FolderRule{{Source: source, SendTo: "walls"}}
	noPlaces := func(context.Context) (*location.Resolver, error) { return nil, nil }
	if err := m.a.Session.SaveSettings(context.Background(), saved, noPlaces); err != nil {
		t.Fatal(err)
	}
	next, _ := m.Update(m.refresh()())
	if v := addTab(next.(shellModel)); !strings.Contains(v, filepath.Base(dir)+" → walls/") {
		t.Errorf("the library's copy-as-is folder is not listed:\n%s", v)
	}
}

// The Add tab's rules are looked for on disk off the UI goroutine, so a rule
// on a hung network drive never freezes the terminal: the list lands as a
// message, and one read for rules since changed is dropped.
func TestAddTabListsRulesOffTheUIGoroutine(t *testing.T) {
	m := rulesShell(t)
	ctx := context.Background()
	noPlaces := func(context.Context) (*location.Resolver, error) { return nil, nil }
	before := m.refresh() // no rules yet
	_, source := folder(t, "walls")
	saved := m.a.Settings()
	saved.FolderRules = []config.FolderRule{{Source: source, SendTo: "walls"}}
	if err := m.a.Session.SaveSettings(ctx, saved, noPlaces); err != nil {
		t.Fatal(err)
	}

	listed := m.refresh()
	if v := addTab(m); strings.Contains(v, "→ walls/") {
		t.Fatalf("the rules were looked for on the UI goroutine:\n%s", v)
	}
	next, _ := m.Update(listed())
	m = next.(shellModel)
	if v := addTab(m); !strings.Contains(v, "→ walls/") {
		t.Fatalf("the rules found here are not listed:\n%s", v)
	}
	next, _ = m.Update(before())
	if v := addTab(next.(shellModel)); !strings.Contains(v, "→ walls/") {
		t.Errorf("a list read before the rule was saved replaced it:\n%s", v)
	}
}

// A folder added plainly inside a copy-as-is folder is copied as is too (the
// deepest rule covering a file wins), so the Add tab lists it that way, with
// the library folder its files go to.
func TestAddTabShowsAFolderInsideACopyAsIsOne(t *testing.T) {
	m := rulesShell(t)
	walls, _ := folder(t, "walls")
	phone := filepath.Join(walls, "My phone")
	if err := os.Mkdir(phone, 0o755); err != nil {
		t.Fatal(err)
	}
	next, _ := m.Update(tui.FolderRuleMsg{Dirs: []string{walls}, Mode: tui.ModeCopyAsIs})
	m = landSave(t, next.(shellModel))
	for _, k := range []tea.KeyMsg{{Type: tea.KeyRunes, Runes: []rune(phone)}, {Type: tea.KeyEnter}} {
		next, _ = m.Update(k)
		m = next.(shellModel)
	}
	if v := addTab(m); !strings.Contains(v, "My phone → walls/My-phone/") {
		t.Errorf("a folder inside a copy-as-is one should say where it is copied as is:\n%s", v)
	}
}

// A selected folder is a sub-menu: the first esc leaves it and counts nothing
// toward quitting; the next esc, on the input, does.
func TestAddTabEscLeavesASelectionFirst(t *testing.T) {
	m := rulesShell(t)
	dir, _ := folder(t, "trip")
	for _, k := range append([]tea.KeyMsg{{Type: tea.KeyRunes, Runes: []rune(dir)}}, tea.KeyMsg{Type: tea.KeyEnter}, tea.KeyMsg{Type: tea.KeyUp}, tea.KeyMsg{Type: tea.KeyEsc}) {
		next, _ := m.Update(k)
		m = next.(shellModel)
	}
	if m.escArmed {
		t.Fatal("esc on a selected folder armed quitting")
	}
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if !next.(shellModel).escArmed {
		t.Error("esc on the input should arm quitting")
	}
}

// Removing a ruled folder from the Add tab says what stopped.
func TestAddTabSaysWhatStopped(t *testing.T) {
	m := rulesShell(t)
	dir, _ := folder(t, "skip")
	next, _ := m.Update(tui.FolderRuleMsg{Dirs: []string{dir}, Mode: tui.ModeIgnore})
	m = landSave(t, next.(shellModel))
	next, _ = m.Update(tui.FolderRuleMsg{Dirs: []string{dir}, Mode: tui.ModeAdd, Removed: true})
	m = next.(shellModel)
	if v := addTab(m); !strings.Contains(v, "Stopped ignoring") {
		t.Errorf("the receipt should say ignoring stopped:\n%s", v)
	}
}

// A rule follows its folder through a rename in letter case (on a drive that
// folds case): the folder is listed once, and stopping, re-making or changing
// its rule acts on the rule it has, whatever spelling that was saved under.
func TestAddTabRuleFollowsAFolderRenamedInCase(t *testing.T) {
	m := rulesShell(t)
	old, oldSource := folder(t, "Junk")
	now := filepath.Join(filepath.Dir(old), "junk")
	next, _ := m.Update(tui.FolderRuleMsg{Dirs: []string{old}, Mode: tui.ModeIgnore})
	m = landSave(t, next.(shellModel))
	if err := os.Rename(old, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); err != nil {
		t.Skip("this drive tells letter case apart: the renamed folder is another folder")
	}
	m = listed(m)
	for _, k := range []tea.KeyMsg{{Type: tea.KeyRunes, Runes: []rune(now)}, {Type: tea.KeyEnter}} {
		next, _ = m.Update(k)
		m = next.(shellModel)
	}
	listedJunk := 0
	for line := range strings.SplitSeq(addTab(m), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "✓ ") && strings.HasSuffix(strings.TrimSuffix(strings.ToLower(line), " ignored"), "junk") {
			listedJunk++
		}
	}
	if listedJunk != 1 {
		t.Errorf("the renamed folder is listed %d times, want once:\n%s", listedJunk, addTab(m))
	}

	next, _ = m.Update(tui.FolderRuleMsg{Dirs: []string{now}, Mode: tui.ModeCopyAsIs})
	m = next.(shellModel)
	if want := []config.FolderRule{{Source: oldSource, SendTo: "junk"}}; m.a.settingsToSave == nil || !slices.Equal(m.a.settingsToSave.FolderRules, want) {
		t.Fatalf("copying it as is: handed over %+v, want its one rule changed: %+v", m.a.settingsToSave, want)
	}
	m = landSave(t, m)
	next, _ = m.Update(tui.FolderRuleMsg{Dirs: []string{now}, Mode: tui.ModeAdd, Removed: true})
	m = next.(shellModel)
	if m.a.settingsToSave == nil || len(m.a.settingsToSave.FolderRules) != 0 {
		t.Fatalf("stopping it: handed over %+v, want no rule", m.a.settingsToSave)
	}
	if v := addTab(m); !strings.Contains(v, "Stopped copying") {
		t.Errorf("the receipt should say copying as is stopped:\n%s", v)
	}
}
