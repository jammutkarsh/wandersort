package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/core/library"
	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/db/dbtest"
	"github.com/jammutkarsh/wandersort/pkg/install/installtest"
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

// landSave saves what was handed over, as the shell's save does, and tells
// the shell, then lists the rules as the command it returns would.
func landSave(t *testing.T, m shellModel) shellModel {
	t.Helper()
	noPlaces := func(context.Context) (*location.Resolver, error) { return nil, nil }
	if err := m.a.Session.UpdateSettings(context.Background(), m.a.saveDir, m.a.saveEdit, noPlaces, false); err != nil {
		t.Fatal(err)
	}
	next, _ := m.Update(replanDoneMsg{})
	return listed(next.(shellModel))
}

// ruleAsked is m once it worked out the Add tab's rule change msg off the UI
// goroutine, as the command it returns does; a change refused runs nothing.
func ruleAsked(m shellModel, msg tui.FolderRuleMsg) shellModel {
	idle := m.a.settingsToSave == nil
	next, cmd := m.Update(msg)
	m = next.(shellModel)
	if !idle || cmd == nil {
		return m
	}
	next, _ = m.Update(cmd())
	return next.(shellModel)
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

	m = listed(ruleAsked(m, tui.FolderRuleMsg{Dirs: []string{dir}, Mode: tui.ModeCopyAsIs}))
	want := []config.FolderRule{{Source: source, SendTo: "My-walls"}}
	if m.a.settingsToSave == nil || !slices.Equal(m.a.settingsToSave.FolderRules, want) {
		t.Fatalf("handed over %+v, want rules %+v", m.a.settingsToSave, want)
	}
	if v := addTab(m); !strings.Contains(v, "→ My-walls/") || !strings.Contains(v, "Copying") {
		t.Errorf("the Add tab should list the folder and say it is copied as is:\n%s", v)
	}
	m = landSave(t, m)

	m = ruleAsked(m, tui.FolderRuleMsg{Dirs: []string{dir}, Mode: tui.ModeIgnore})
	if want := []config.FolderRule{{Source: source}}; m.a.settingsToSave == nil || !slices.Equal(m.a.settingsToSave.FolderRules, want) {
		t.Fatalf("ignoring it after: handed over %+v, want rules %+v", m.a.settingsToSave, want)
	}
	m = landSave(t, m)

	m = ruleAsked(m, tui.FolderRuleMsg{Dirs: []string{dir}, Mode: tui.ModeAdd})
	if m.a.settingsToSave == nil || len(m.a.settingsToSave.FolderRules) != 0 {
		t.Fatalf("removing it: handed over %+v, want no rules", m.a.settingsToSave)
	}
	m = landSave(t, m)
	if v := addTab(m); strings.Contains(v, " ignored") || strings.Contains(v, "→ My-walls/") {
		t.Errorf("a removed rule is still listed:\n%s", v)
	}
}

// savingShell is rulesShell with one Organise edit waiting, able to save
// settings as the program does.
func savingShell(t *testing.T) shellModel {
	t.Helper()
	deps := installtest.Location(t)
	m := rulesShell(t)
	m.a.Deps = deps
	seedDraft(t, m.a.OutputDir(), vfs.Edit{Seq: 1, Op: vfs.OpDelete})
	return m
}

// settle is m once cmd ran as the program runs it, up to a settings save ending.
func settle(t *testing.T, m shellModel, cmd tea.Cmd) shellModel {
	t.Helper()
	msgs := make(chan tea.Msg, 64) // room for the notes' timers, which outlive the test
	run := func(c tea.Cmd) {
		if c != nil {
			go func() { msgs <- c() }()
		}
	}
	run(cmd)
	for {
		select {
		case msg := <-msgs:
			if batch, ok := msg.(tea.BatchMsg); ok {
				for _, c := range batch {
					run(c)
				}
				continue
			}
			next, cmd := m.Update(msg)
			m = next.(shellModel)
			if _, ended := msg.(replanDoneMsg); ended {
				return listed(m)
			}
			run(cmd)
		case <-time.After(20 * time.Second):
			t.Fatal("no settings save ended")
		}
	}
}

// answerYes presses yes on the question up on the tab shown.
func answerYes(m shellModel) (shellModel, tea.Cmd) {
	next, _ := m.Update(tui.KeyMsgFor("left"))
	next, cmd := next.(shellModel).Update(tui.KeyMsgFor("enter"))
	return next.(shellModel), cmd
}

// A folder rule waits for the next scan, so saving one over Organise edits asks
// nothing and keeps them; the receipt names the folders of a drop it refused too.
func TestAddTabSavesRulesOverEditsUnasked(t *testing.T) {
	m := savingShell(t)
	walls, source := folder(t, "walls")
	year, _ := folder(t, "2023")
	m = settle(t, m, func() tea.Msg { return tui.FolderRuleMsg{Dirs: []string{walls, year}, Mode: tui.ModeCopyAsIs} })
	edits, err := vfs.CountEdits(m.a.OutputDir())
	want := []config.FolderRule{{Source: source, SendTo: "walls"}}
	// a long path wraps the receipt
	v := strings.Join(strings.Fields(addTab(m)), " ")
	if err != nil || !slices.Equal(m.a.Settings().FolderRules, want) || edits != 1 || strings.Contains(v, "start over") || !strings.Contains(v, "2023 would sit among the year folders") {
		t.Fatalf("rules %+v, %d edits (%v); want %+v saved, the edit kept and why 2023 wasn't saved:\n%s", m.a.Settings().FolderRules, edits, err, want, v)
	}
}

// A rule that waits takes Copy off the tabs, a copy screen built before it too,
// and the scan that sorts by it asks before it drops the Organise edits.
func TestScanForWaitingRulesAsksOverEdits(t *testing.T) {
	m := savingShell(t)
	walls, source := folder(t, "walls")
	dbtest.SeedFile(t, m.a.DB(), 1, source, "sea.jpg", 5)
	dbtest.SeedHash(t, m.a.DB(), 1, "sea")
	dbtest.SeedEntry(t, m.a.DB(), 1, source+"/sea.jpg", "2024/sea.jpg")
	m.refresh()
	copyMarked := func() bool { return strings.Contains(ansi.Strip(m.tabParts()[tabCopy]), "●") }
	if !copyMarked() {
		t.Fatal("Copy isn't marked with a file to copy")
	}
	m.screens[tabCopy] = &probe{name: "copy"}
	m = settle(t, m, func() tea.Msg { return tui.FolderRuleMsg{Dirs: []string{walls}, Mode: tui.ModeCopyAsIs} })
	if m.screens[tabCopy] != nil || copyMarked() {
		t.Errorf("Copy screen kept %v, marked %v; want it gone until a scan", m.screens[tabCopy] != nil, copyMarked())
	}

	next, cmd := m.Update(tui.StartScanMsg{})
	m = next.(shellModel)
	if v := addTab(m); cmd != nil || !strings.Contains(v, "Start your Organise edits over?") {
		t.Fatalf("the scan started unasked:\n%s", v)
	}
	no, _ := m.Update(tui.KeyMsgFor("esc"))
	if v := addTab(no.(shellModel)); strings.Contains(v, "Start your Organise edits over?") {
		t.Errorf("answered no, still asked:\n%s", v)
	}
	m, cmd = answerYes(m)
	if cmd == nil {
		t.Fatal("answered yes, nothing happened")
	}
	if _, cmd = m.Update(cmd()); cmd == nil {
		t.Fatal("answered yes, no scan")
	}
	if ready, ok := cmd().(scanReadyMsg); !ok || ready.err != nil {
		t.Errorf("answered yes = %#v, want the scan ready", ready)
	}
}

// A setting that re-plans over Organise edits asks on the Settings tab and
// saves nothing until confirmed, also when the tab was left while it saved.
func TestSettingsAskBeforeEditsStartOver(t *testing.T) {
	for _, left := range []bool{false, true} {
		m := savingShell(t)
		m.openSettings()
		was := ansi.Strip(m.screens[tabSettings].View())
		byDevice := func(s *config.Settings) error { s.Rules = []string{vfs.RuleDevice}; return nil }
		shown := m.a.Settings()
		if err := byDevice(&shown); err != nil {
			t.Fatal(err)
		}
		m.a.settingsToSave, m.a.saveEdit, m.a.saveDir = &shown, byDevice, m.a.OutputDir()
		saving := m.settingsSaved("Settings saved.")
		if left {
			m.screens[tabSettings], m.tab = nil, tabScan
		}
		m = settle(t, m, saving)
		if v := ansi.Strip(m.View()); m.tab != tabSettings || len(m.a.Settings().Rules) != 0 || !strings.Contains(v, "Start your Organise edits over?") {
			t.Fatalf("left %v: tab %d, rules %v; want nothing saved and a question on Settings:\n%s", left, m.tab, m.a.Settings().Rules, v)
		}
		no, _ := m.Update(tui.KeyMsgFor("esc"))
		if v := ansi.Strip(no.(shellModel).screens[tabSettings].View()); v != was {
			t.Errorf("left %v: answered no, Settings shows\n%s\nwant it as it was:\n%s", left, v, was)
		}

		m, yes := answerYes(m)
		m = settle(t, m, yes)
		if v := ansi.Strip(m.View()); !slices.Equal(m.a.Settings().Rules, []string{vfs.RuleDevice}) || !strings.Contains(v, "Camera") || !strings.Contains(v, "Saved.") {
			t.Errorf("left %v: confirmed: rules %v; want them saved and listed:\n%s", left, m.a.Settings().Rules, v)
		}
	}
}

// A row opened while another's save is on its way shows that save, but once it
// is declined the row saves only what was changed in it.
func TestSettingsRowLeavesADeclinedAnswerOut(t *testing.T) {
	noTowns := func() (*location.Resolver, error) { return nil, nil }
	answers := map[string]struct {
		give func(*settingsForm)
		want func(*config.Settings)
	}{
		"layout": {
			func(f *settingsForm) { f.layout = layoutName([]string{vfs.RuleLocation}, " › ") },
			func(s *config.Settings) { s.Rules = []string{vfs.RuleLocation} },
		},
		"home":       {func(f *settingsForm) { f.home = "<town>" }, func(s *config.Settings) { s.SetHome("<town>") }},
		"skip":       {func(f *settingsForm) { f.collapse = false }, func(s *config.Settings) { s.CollapseLevels = false }},
		"date only":  {func(f *settingsForm) { f.dateOnly = false }, func(s *config.Settings) { s.SavedPlacesDateOnly = false }},
		"merge days": {func(f *settingsForm) { f.mergeDays = false }, func(s *config.Settings) { s.MergeSameLocationDays = false }},
	}
	for declined, then := range map[string]string{
		"layout": "home", "home": "layout", "skip": "merge days", "date only": "layout", "merge days": "home",
	} {
		t.Run(declined+" declined, then "+then, func(t *testing.T) {
			m := savingShell(t)
			want := m.a.Settings()
			answers[then].want(&want)
			m.openSettings()
			first := m.a.newSettingsForm(m.ctx, noTowns)
			answers[declined].give(first)
			if err := first.save(); err != nil {
				t.Fatal(err)
			}
			saving := m.settingsSaved("")
			second := m.a.newSettingsForm(m.ctx, noTowns)
			m = settle(t, m, saving)
			no, _ := m.Update(tui.KeyMsgFor("esc"))
			m = no.(shellModel)

			answers[then].give(second)
			if err := second.save(); err != nil {
				t.Fatal(err)
			}
			m = settle(t, m, m.settingsSaved(""))
			m, yes := answerYes(m)
			m = settle(t, m, yes)
			if got := m.a.Settings(); !got.Equal(want) {
				t.Errorf("saved %+v, want only the second answer: %+v", got, want)
			}
		})
	}
}

// A library with no folders inside its months keeps them out when another row
// is saved; the layout row suggests some, and saving those ticks makes them.
func TestSettingsRowKeepsNoLevels(t *testing.T) {
	m := rulesShell(t)
	noPlaces := func(context.Context) (*location.Resolver, error) { return nil, nil }
	flat := func(s *config.Settings) error { s.Rules = []string{vfs.RuleNone}; return nil }
	if err := m.a.Session.UpdateSettings(m.ctx, m.a.OutputDir(), flat, noPlaces, false); err != nil {
		t.Fatal(err)
	}
	for row, want := range map[string][]string{"Home": {vfs.RuleNone}, "Folder layout": vfs.DefaultConfig().Rules} {
		for _, r := range m.a.settingsRows(m.ctx, func() (*location.Resolver, error) { return nil, nil })() {
			if r.Label != row {
				continue
			}
			_, save := r.Edit()
			if err := save(); err != nil {
				t.Fatal(err)
			}
			if got := m.a.settingsToSave.Rules; !slices.Equal(got, want) {
				t.Errorf("%s saved as it opened: rules %v, want %v", row, got, want)
			}
			m.a.settingsToSave = nil
		}
	}
}

// The save that makes a library records its settings even if every answer was
// left as offered, so it opens with them later.
func TestFirstSettingsSaveRecordsTheAnswers(t *testing.T) {
	m := testShell(t)
	m.a.Deps = installtest.Location(t)
	if err := m.a.newSettingsForm(m.ctx, func() (*location.Resolver, error) { return nil, nil }).save(); err != nil {
		t.Fatal(err)
	}
	m = settle(t, m, m.settingsSaved(""))
	if saved, err := config.SettingsSaved(m.ctx, m.a.DB()); err != nil || !saved {
		t.Errorf("settings recorded = %v, %v; want them in the new library", saved, err)
	}
}

// Yes to a question left up while another save runs starts no second save: the
// tab asked on says why, and the save running still shows and lands.
func TestYesBesideARunningSaveIsRefused(t *testing.T) {
	for name, tab := range map[string]int{"Add": tabScan, "Settings": tabSettings} {
		t.Run(name, func(t *testing.T) {
			m := savingShell(t)
			m.openSettings()
			dir := m.a.OutputDir()
			byDevice := func(s *config.Settings) error { s.Rules = []string{vfs.RuleDevice}; return nil }
			m = settle(t, m, m.startSave(settingsSave{shown: m.a.Settings(), edit: byDevice, dir: dir, tab: tab}))

			eachDay := func(s *config.Settings) error { s.MergeSameLocationDays = false; return nil }
			first := m.a.Settings()
			if err := eachDay(&first); err != nil {
				t.Fatal(err)
			}
			saving := m.startSave(settingsSave{shown: first, edit: eachDay, dir: dir, tab: tab, overEdits: true})
			running := m.a.settingsToSave

			m, yes := answerYes(m)
			answer, ok := yes().(settingsSave)
			if !ok {
				t.Fatal("no question was up to answer")
			}
			next, _ := m.Update(answer)
			m = next.(shellModel)
			if m.a.settingsToSave != running {
				t.Errorf("the save running is shown as %+v, want its own %+v", m.a.settingsToSave, first)
			}
			if v := strings.Join(strings.Fields(ansi.Strip(m.screens[tab].View())), " "); !strings.Contains(v, library.ErrReplanning.Error()) {
				t.Errorf("the tab asked on doesn't say why nothing was saved:\n%s", v)
			}
			m = settle(t, m, saving)
			if got := m.a.Settings(); !got.Equal(first) {
				t.Errorf("settings %+v, want the first save's %+v", got, first)
			}
		})
	}
}

// A row finished while another's save runs is refused, and the save running
// still shows and lands.
func TestSettingsRowBesideARunningSaveIsRefused(t *testing.T) {
	m := rulesShell(t)
	m.a.Deps = installtest.Location(t)
	noTowns := func() (*location.Resolver, error) { return nil, nil }
	m.openSettings()
	first := m.a.newSettingsForm(m.ctx, noTowns)
	first.collapse = false
	if err := first.save(); err != nil {
		t.Fatal(err)
	}
	saving := m.settingsSaved("")
	want := *m.a.settingsToSave

	second := m.a.newSettingsForm(m.ctx, noTowns)
	second.mergeDays = false
	if err := second.save(); !errors.Is(err, library.ErrReplanning) {
		t.Errorf("a second row saved beside a running save = %v, want ErrReplanning", err)
	}
	if got := m.a.shownSettings(); !got.Equal(want) {
		t.Errorf("shown %+v, want the save running: %+v", got, want)
	}
	m = settle(t, m, saving)
	if got := m.a.Settings(); !got.Equal(want) {
		t.Errorf("settings %+v, want the first row's %+v", got, want)
	}
}

// Folders dropped together are one change, saved in one go with both rules
// and one receipt naming each.
func TestAddTabSavesFoldersDroppedTogether(t *testing.T) {
	m := rulesShell(t)
	first, firstSource := folder(t, "first")
	second, secondSource := folder(t, "second")
	m = ruleAsked(m, tui.FolderRuleMsg{Dirs: []string{first, second}, Mode: tui.ModeIgnore})
	want := []config.FolderRule{{Source: firstSource}, {Source: secondSource}}
	if m.a.settingsToSave == nil || !slices.Equal(m.a.settingsToSave.FolderRules, want) {
		t.Fatalf("handed over %+v, want rules %+v", m.a.settingsToSave, want)
	}
	if v := addTab(m); strings.Count(v, "Ignoring") != 2 {
		t.Errorf("the receipt should name both folders:\n%s", v)
	}
	// a second change while the first saves is refused, and says why
	if v := addTab(ruleAsked(m, tui.FolderRuleMsg{Dirs: []string{first}, Mode: tui.ModeAdd})); !strings.Contains(v, "still saving the new settings") {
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
	if err := m.a.Session.SaveSettings(context.Background(), m.a.OutputDir(), m.a.Settings(), saved, noPlaces, false); err != nil {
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
	if err := m.a.Session.SaveSettings(ctx, m.a.OutputDir(), m.a.Settings(), saved, noPlaces, false); err != nil {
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
	m = landSave(t, ruleAsked(m, tui.FolderRuleMsg{Dirs: []string{walls}, Mode: tui.ModeCopyAsIs}))
	for _, k := range []tea.KeyMsg{{Type: tea.KeyRunes, Runes: []rune(phone)}, {Type: tea.KeyEnter}} {
		next, _ := m.Update(k)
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
	m = landSave(t, ruleAsked(m, tui.FolderRuleMsg{Dirs: []string{dir}, Mode: tui.ModeIgnore}))
	m = ruleAsked(m, tui.FolderRuleMsg{Dirs: []string{dir}, Mode: tui.ModeAdd, Removed: true})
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
	m = landSave(t, ruleAsked(m, tui.FolderRuleMsg{Dirs: []string{old}, Mode: tui.ModeIgnore}))
	if err := os.Rename(old, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); err != nil {
		t.Skip("this drive tells letter case apart: the renamed folder is another folder")
	}
	m = listed(m)
	for _, k := range []tea.KeyMsg{{Type: tea.KeyRunes, Runes: []rune(now)}, {Type: tea.KeyEnter}} {
		next, _ := m.Update(k)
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

	m = ruleAsked(m, tui.FolderRuleMsg{Dirs: []string{now}, Mode: tui.ModeCopyAsIs})
	if want := []config.FolderRule{{Source: oldSource, SendTo: "junk"}}; m.a.settingsToSave == nil || !slices.Equal(m.a.settingsToSave.FolderRules, want) {
		t.Fatalf("copying it as is: handed over %+v, want its one rule changed: %+v", m.a.settingsToSave, want)
	}
	m = landSave(t, m)
	m = ruleAsked(m, tui.FolderRuleMsg{Dirs: []string{now}, Mode: tui.ModeAdd, Removed: true})
	if m.a.settingsToSave == nil || len(m.a.settingsToSave.FolderRules) != 0 {
		t.Fatalf("stopping it: handed over %+v, want no rule", m.a.settingsToSave)
	}
	if v := addTab(m); !strings.Contains(v, "Stopped copying") {
		t.Errorf("the receipt should say copying as is stopped:\n%s", v)
	}
}

// A rule change is worked out off the UI goroutine (the rule funcs look at
// folders on disk, which a network share can hang): the message itself only
// marks a save in flight, so another change is refused at once, and the rule
// is handed over when the worked-out change comes back.
func TestAddTabWorksRulesOutOffTheUIGoroutine(t *testing.T) {
	m := rulesShell(t)
	walls, source := folder(t, "walls")
	next, check := m.Update(tui.FolderRuleMsg{Dirs: []string{walls}, Mode: tui.ModeIgnore})
	m = next.(shellModel)
	if m.a.settingsToSave == nil || len(m.a.settingsToSave.FolderRules) != 0 {
		t.Fatalf("handed over %+v at once; want a save in flight with the settings as they were", m.a.settingsToSave)
	}
	other, _ := folder(t, "other")
	if v := addTab(ruleAsked(m, tui.FolderRuleMsg{Dirs: []string{other}, Mode: tui.ModeIgnore})); !strings.Contains(v, "still saving") {
		t.Errorf("a second change while the first is worked out should be refused:\n%s", v)
	}
	next, _ = m.Update(check())
	m = next.(shellModel)
	if want := []config.FolderRule{{Source: source}}; m.a.settingsToSave == nil || !slices.Equal(m.a.settingsToSave.FolderRules, want) {
		t.Errorf("worked out: handed over %+v, want %+v", m.a.settingsToSave, want)
	}
}

// A settings row saves only what it asks about, on the library it was opened
// on: a folder rule made while the row was open stays, and a row opened on
// one library never writes into another switched to meanwhile.
func TestSettingsRowSavesOnlyItsOwnFields(t *testing.T) {
	m := rulesShell(t)
	noTowns := func() (*location.Resolver, error) { return nil, nil }
	form := m.a.newSettingsForm(m.ctx, noTowns)
	junk, source := folder(t, "junk")
	m = landSave(t, ruleAsked(m, tui.FolderRuleMsg{Dirs: []string{junk}, Mode: tui.ModeIgnore}))
	form.mergeDays = false
	if err := form.save(); err != nil {
		t.Fatal(err)
	}
	m = landSave(t, m)
	if got := m.a.Settings(); got.MergeSameLocationDays || !slices.Equal(got.FolderRules, []config.FolderRule{{Source: source}}) {
		t.Errorf("after the row saved: settings %+v, want its answer saved and the rule made meanwhile kept", got)
	}

	form = m.a.newSettingsForm(m.ctx, noTowns)
	before := m.a.OutputDir()
	if err := m.a.Switch(m.ctx, filepath.Join(t.TempDir(), "other")); err != nil {
		t.Fatal(err)
	}
	form.collapse = false
	if err := form.save(); err != nil {
		t.Fatal(err)
	}
	noPlaces := func(context.Context) (*location.Resolver, error) { return nil, nil }
	if err := m.a.Session.UpdateSettings(m.ctx, m.a.saveDir, m.a.saveEdit, noPlaces, false); !errors.Is(err, library.ErrLibraryChanged) {
		t.Errorf("a row opened on %s saved into %s: %v, want ErrLibraryChanged", before, m.a.OutputDir(), err)
	}
	if !m.a.Settings().CollapseLevels {
		t.Error("the other library took the row's answer")
	}
}

// In a drop of several folders, one core refuses is named in the receipt and
// the rest are saved; one folder named twice ('a' 'a/') is one change.
func TestAddTabSavesTheFoldersItCan(t *testing.T) {
	m := rulesShell(t)
	walls, source := folder(t, "walls")
	year, _ := folder(t, "2023")
	m = ruleAsked(m, tui.FolderRuleMsg{Dirs: []string{walls, year, walls + string(filepath.Separator)}, Mode: tui.ModeCopyAsIs})
	if want := []config.FolderRule{{Source: source, SendTo: "walls"}}; m.a.settingsToSave == nil || !slices.Equal(m.a.settingsToSave.FolderRules, want) {
		t.Fatalf("handed over %+v, want only %+v", m.a.settingsToSave, want)
	}
	v := strings.Join(strings.Fields(addTab(m)), " ") // a long path wraps the receipt
	if strings.Count(v, "Copying") != 1 || !strings.Contains(v, "2023 would sit among the year folders") {
		t.Errorf("the receipt should name walls once and say why 2023 wasn't saved:\n%s", v)
	}
}

// A copy-as-is folder inside a folder ignored later is never scanned, so the
// Add tab lists it as ignored, not as copied into its library folder.
func TestAddTabShowsACopyAsIsFolderInsideAnIgnoredOne(t *testing.T) {
	m := rulesShell(t)
	parent, _ := folder(t, "photos")
	walls := filepath.Join(parent, "walls")
	if err := os.Mkdir(walls, 0o755); err != nil {
		t.Fatal(err)
	}
	m = landSave(t, ruleAsked(m, tui.FolderRuleMsg{Dirs: []string{walls}, Mode: tui.ModeCopyAsIs}))
	m = landSave(t, ruleAsked(m, tui.FolderRuleMsg{Dirs: []string{parent}, Mode: tui.ModeIgnore}))
	for line := range strings.SplitSeq(addTab(m), "\n") {
		if strings.Contains(line, "✓") && strings.Contains(line, "walls") && (strings.Contains(line, "→") || !strings.Contains(line, "ignored")) {
			t.Errorf("a copy-as-is folder inside an ignored one is listed %q, want it ignored", strings.TrimSpace(line))
		}
	}
}

// Two looks at the same rules answered out of order: the later look wins,
// so a folder unplugged between them stays off the list.
func TestAddTabKeepsTheLatestLookAtTheRules(t *testing.T) {
	m := rulesShell(t)
	walls, _ := folder(t, "walls")
	m = landSave(t, ruleAsked(m, tui.FolderRuleMsg{Dirs: []string{walls}, Mode: tui.ModeCopyAsIs}))
	earlier := m.listRules()()
	if err := os.Remove(walls); err != nil { // its drive unplugged
		t.Fatal(err)
	}
	later := m.listRules()()
	next, _ := m.Update(later)
	next, _ = next.(shellModel).Update(earlier)
	if v := addTab(next.(shellModel)); strings.Contains(v, "→ walls/") {
		t.Errorf("an earlier look, answered last, listed the unplugged folder again:\n%s", v)
	}
}

// A listed folder shown in the mode asked for goes back to how it was when
// nothing is saved: here, copy as is of a folder named like a year.
func TestAddTabRefusedChangeLeavesTheEntryAsItWas(t *testing.T) {
	m := rulesShell(t)
	year, _ := folder(t, "2023")
	press := func(k tea.KeyMsg) tea.Cmd {
		next, cmd := m.Update(k)
		m = next.(shellModel)
		return cmd
	}
	press(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(year)})
	press(tea.KeyMsg{Type: tea.KeyEnter}) // listed in Add mode
	press(tea.KeyMsg{Type: tea.KeyCtrlT}) // copy as is
	press(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(year)})
	ask := press(tea.KeyMsg{Type: tea.KeyEnter})
	m = ruleAsked(m, ask().(tui.FolderRuleMsg))
	if h := m.screens[tabScan].(tui.HomeModel); len(h.Folders()) != 1 {
		t.Errorf("after the refusal, folders to add = %v; want the year folder back in Add", h.Folders())
	}
}

// A rule change whose folder never answers (a hung network share) never stays
// in flight: the look gives up, the tab says the folder didn't answer, and
// nothing is left refusing scans, copies and saves.
func TestAddTabGivesUpOnAHungFolder(t *testing.T) {
	m := rulesShell(t)
	hung := make(chan struct{})
	defer close(hung)
	m.a.ruleEdit = func(*path.Resolver, tui.FolderRuleMsg) func(*config.Settings) error {
		return func(*config.Settings) error { <-hung; return nil }
	}
	share, _ := folder(t, "share")
	next, check := m.Update(tui.FolderRuleMsg{Dirs: []string{share}, Mode: tui.ModeIgnore})
	m = next.(shellModel)
	checked := make(chan tea.Msg, 1)
	go func() { checked <- check() }()
	select {
	case msg := <-checked:
		next, _ = m.Update(msg)
		m = next.(shellModel)
	case <-time.After(6 * time.Second):
		t.Fatal("the rule change's look at a hung folder never gave up")
	}
	if m.replanning() {
		t.Error("the change stayed in flight after its folder didn't answer")
	}
	if v := addTab(m); !strings.Contains(v, "didn't answer") {
		t.Errorf("the tab should say the folder didn't answer:\n%s", v)
	}
}

// Whenever a rule change saves nothing, the tab is handed the rules it has
// again, so an entry shown in the mode asked for goes back: a change refused
// while another save runs, and one that changes nothing.
func TestAddTabNothingSavedListsTheRulesAgain(t *testing.T) {
	m := rulesShell(t)
	skip, _ := folder(t, "skip")
	m = listed(landSave(t, ruleAsked(m, tui.FolderRuleMsg{Dirs: []string{skip}, Mode: tui.ModeIgnore})))
	ignored := func(m shellModel) bool {
		for line := range strings.SplitSeq(addTab(m), "\n") {
			if l := strings.TrimSpace(line); strings.HasPrefix(l, "✓ ") && strings.HasSuffix(l, "skip ignored") {
				return true
			}
		}
		return false
	}

	busy := m.a.Settings()
	m.a.settingsToSave = &busy // another save running
	for _, k := range []tea.KeyMsg{{Type: tea.KeyUp}, {Type: tea.KeyCtrlX}} {
		next, cmd := m.Update(k)
		m = next.(shellModel)
		if cmd != nil {
			if msg, ok := cmd().(tui.FolderRuleMsg); ok {
				next, _ = m.Update(msg)
				m = next.(shellModel)
			}
		}
	}
	if !ignored(m) {
		t.Errorf("a removal refused while another save ran hid the rule:\n%s", addTab(m))
	}
	m.a.settingsToSave = nil

	next, _ := m.Update(tui.HomeRulesMsg{}) // the tab shown otherwise: the entry off it
	m = ruleAsked(next.(shellModel), tui.FolderRuleMsg{Dirs: []string{skip}, Mode: tui.ModeIgnore})
	if !ignored(m) {
		t.Errorf("a change that changed nothing left the entry as shown:\n%s", addTab(m))
	}
}

// A settings row saved unchanged after a rule was saved meanwhile changes
// nothing: no false word that the Organise edits start over, and the Add tab
// keeps listing the rule.
func TestSettingsRowShowsTheLibrarysSettings(t *testing.T) {
	m := rulesShell(t)
	noPlaces := func(context.Context) (*location.Resolver, error) { return nil, nil }
	layout := func(s *config.Settings) error { s.Rules = []string{"date", "location"}; return nil }
	if err := m.a.Session.UpdateSettings(m.ctx, m.a.OutputDir(), layout, noPlaces, false); err != nil {
		t.Fatal(err)
	}
	form := m.a.newSettingsForm(m.ctx, func() (*location.Resolver, error) { return nil, nil })
	walls, _ := folder(t, "walls")
	m = listed(landSave(t, ruleAsked(m, tui.FolderRuleMsg{Dirs: []string{walls}, Mode: tui.ModeCopyAsIs})))
	if err := os.WriteFile(filepath.Join(m.a.OutputDir(), vfs.DraftFileName), []byte(`{"seq":1,"op":"drop"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.refresh()
	if err := form.save(); err != nil {
		t.Fatal(err)
	}
	m.settingsSaved("Settings saved.")
	if v := addTab(m); strings.Contains(v, "start over") || !strings.Contains(v, "→ walls/") {
		t.Errorf("an unchanged row should change nothing and keep walls listed (handed over %+v):\n%s", m.a.settingsToSave, v)
	}
}
