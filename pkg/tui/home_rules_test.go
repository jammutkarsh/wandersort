package tui

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/path"
)

// rulesHome is an Add tab, sized, over a fresh HOME (spelled as on disk, as
// rules store folders) holding the folders named; it returns the model and HOME.
func rulesHome(t *testing.T, cfg HomeConfig, folders ...string) (HomeModel, string) {
	t.Helper()
	home, err := path.New().RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, d := range folders {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	next, _ := NewHomeModel(cfg).Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	return next.(HomeModel), home
}

// press sends one key and returns the model and every message its command
// produced (a batch's included).
func press(t *testing.T, m HomeModel, k tea.KeyMsg) (HomeModel, []tea.Msg) {
	t.Helper()
	next, cmd := m.Update(k)
	return next.(HomeModel), runCmd(cmd)
}

func runCmd(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, c := range batch {
			out = append(out, runCmd(c)...)
		}
		return out
	}
	return []tea.Msg{msg}
}

func typed(text string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(text)} }

var (
	enter = tea.KeyMsg{Type: tea.KeyEnter}
	ctrlT = tea.KeyMsg{Type: tea.KeyCtrlT}
	ctrlX = tea.KeyMsg{Type: tea.KeyCtrlX}
	up    = tea.KeyMsg{Type: tea.KeyUp}
	down  = tea.KeyMsg{Type: tea.KeyDown}
)

// ruleMsgs is the folder rule requests among msgs.
func ruleMsgs(msgs []tea.Msg) []FolderRuleMsg {
	var out []FolderRuleMsg
	for _, msg := range msgs {
		if r, ok := msg.(FolderRuleMsg); ok {
			out = append(out, r)
		}
	}
	return out
}

// source is a folder under home as a rule stores it.
func source(home, name string) string { return path.ToSourcePath(filepath.Join(home, name)) }

// rulesMsg is the shell telling the tab its saved rules.
func withRules(m HomeModel, rules ...config.FolderRule) HomeModel {
	next, _ := m.Update(HomeRulesMsg{Rules: rules})
	return next.(HomeModel)
}

// entryLines is the listed folders' lines of a view, top to bottom.
func entryLines(m HomeModel) []string {
	var out []string
	for line := range strings.SplitSeq(viewText(m.View()), "\n") {
		// the selected entry is marked; its text is the same
		if line = strings.TrimPrefix(strings.TrimSpace(line), "❯ "); strings.HasPrefix(line, "✓") {
			out = append(out, line)
		}
	}
	return out
}

// shown is an entry's line as the tab draws it: rel, a folder under home with
// "/", in this system's spelling, then the mode's cue.
func shown(rel, cue string) string { return "✓ " + filepath.FromSlash(rel) + cue }

// selectedLine is the view's line marked ❯, and how many are.
func selectedLine(m HomeModel) (string, int) {
	line, marks := "", 0
	for l := range strings.SplitSeq(viewText(m.View()), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "❯") {
			line, marks = strings.TrimSpace(l), marks+1
		}
	}
	return line, marks
}

// One folder, one entry: adding a folder copied as is again in Add mode turns
// its entry back to Add where it stands, and asks the shell to drop its rule.
func TestHomeOneEntryPerFolder(t *testing.T) {
	m, home := rulesHome(t, HomeConfig{}, "PhoneBackup", "trip")
	m = withRules(m, config.FolderRule{Source: source(home, "PhoneBackup"), SendTo: "PhoneBackup"})
	m = typeHome(m, "~/trip")

	m, _ = press(t, m, typed("~/PhoneBackup"))
	m, msgs := press(t, m, enter)
	want := []string{shown("~/PhoneBackup", ""), shown("~/trip", "")}
	if got := entryLines(m); !slices.Equal(got, want) {
		t.Errorf("entries = %q, want %q", got, want)
	}
	if got := ruleMsgs(msgs); !reflect.DeepEqual(got, []FolderRuleMsg{{Dirs: []string{filepath.Join(home, "PhoneBackup")}, Mode: ModeAdd}}) {
		t.Errorf("rule requests = %+v, want its rule dropped", got)
	}
	if got := m.Folders(); !slices.Equal(got, []string{filepath.Join(home, "PhoneBackup"), filepath.Join(home, "trip")}) {
		t.Errorf("folders to add = %v, want both, in list order", got)
	}
}

// ↑ selects the newest entry in the list itself, one ❯ on screen and the
// input left empty; ↑/↓ move the selection, past the oldest to the recent
// folders (in the input) and past the newest back to the input. ctrl+x names
// what it undoes; ctrl+t previews another mode in place, saved only by enter;
// moving away, esc or typing drops the preview.
func TestHomeSelectsEntriesInPlace(t *testing.T) {
	// as the shell does, Check refuses a folder that is ignored
	m, home := rulesHome(t, HomeConfig{Check: func(dir string) error {
		if filepath.Base(dir) == "skip" {
			return errBadValue
		}
		return nil
	}}, "walls", "skip", "trip", "older")
	m.cfg.History = []string{filepath.Join(home, "older")}
	m = withRules(m,
		config.FolderRule{Source: source(home, "walls"), SendTo: "walls"},
		config.FolderRule{Source: source(home, "skip")},
	)
	m = typeHome(m, "~/trip")
	listed := []string{shown("~/walls", " → walls/"), shown("~/skip", " ignored"), shown("~/trip", "")}

	for _, step := range []struct {
		key             tea.KeyMsg
		selected, input string // ~/<folder> marked ❯, and the input's text
		ctrlX           string // the footer's ctrl+x
	}{
		{up, "~/trip", "", "ctrl+x remove"},
		{up, "~/skip", "", "ctrl+x stop ignoring"},
		{up, "~/walls", "", "ctrl+x stop copying as is"},
		{up, "", "~/older", ""},
		{down, "~/walls", "", "ctrl+x stop copying as is"},
		{down, "~/skip", "", "ctrl+x stop ignoring"},
	} {
		m, _ = press(t, m, step.key)
		line, marks := selectedLine(m)
		if marks != 1 {
			t.Fatalf("%d lines marked ❯, want one:\n%s", marks, viewText(m.View()))
		}
		if m.ti.Value() != filepath.FromSlash(step.input) {
			t.Fatalf("input %q, want %q", m.ti.Value(), step.input)
		}
		if step.selected != "" && !strings.Contains(line, "✓ "+filepath.FromSlash(step.selected)) {
			t.Fatalf("selected %q, want %s", line, step.selected)
		}
		if v := viewText(m.View()); step.ctrlX != "" && !strings.Contains(v, step.ctrlX) {
			t.Fatalf("footer lacks %q:\n%s", step.ctrlX, v)
		}
		if got := entryLines(m); !slices.Equal(got, listed) {
			t.Fatalf("walking moved the entries: %q, want %q", got, listed)
		}
	}

	m, msgs := press(t, m, ctrlT) // ~/skip: ignore → add, a preview
	if got := entryLines(m); len(msgs) != 0 || got[1] != shown("~/skip", "") || !strings.Contains(viewText(m.View()), "enter save") {
		t.Fatalf("ctrl+t: requests %+v, entries %q; want none, ~/skip shown as Add, and enter save:\n%s", msgs, got, viewText(m.View()))
	}
	m, _ = press(t, m, ctrlT) // add → copy as is: not copied yet, so no folder named
	if got := entryLines(m); got[1] != shown("~/skip", "") {
		t.Fatalf("previewing copy as is: entries %q, want ~/skip with no suffix", got)
	}
	m, msgs = press(t, m, down) // moving away drops it
	if got := entryLines(m); len(msgs) != 0 || !slices.Equal(got, listed) {
		t.Fatalf("after moving away: requests %+v, entries %q; want none, %q", msgs, got, listed)
	}
	m, _ = press(t, m, up)
	m, _ = press(t, m, ctrlT)
	m, msgs = press(t, m, enter)
	if got, want := entryLines(m), []string{listed[0], shown("~/skip", ""), listed[2]}; !slices.Equal(got, want) {
		t.Errorf("after saving ~/skip as Add: entries %q, want %q", got, want)
	}
	if got := ruleMsgs(msgs); !reflect.DeepEqual(got, []FolderRuleMsg{{Dirs: []string{filepath.Join(home, "skip")}, Mode: ModeAdd}}) {
		t.Errorf("rule requests = %+v, want its rule dropped", got)
	}
	if _, marks := selectedLine(m); m.sel != "" || m.mode != ModeAdd || marks != 1 {
		t.Errorf("after enter: selection %q mode %v, %d ❯; want back on the input, in Add", m.sel, m.mode, marks)
	}

	m, _ = press(t, m, up)
	if !m.Nested() {
		t.Error("a selection is a sub-menu: esc closes it, never counts toward quitting")
	}
	m, _ = press(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.sel != "" || m.Nested() {
		t.Errorf("esc: selection %q; want back on the input", m.sel)
	}
	m, _ = press(t, m, up)
	m, _ = press(t, m, typed("x"))
	if m.sel != "" || m.ti.Value() != "x" {
		t.Errorf("typing: selection %q input %q; want it typed into the input", m.sel, m.ti.Value())
	}
	m.ti.SetValue("")
	m, _ = press(t, m, up)
	m, _ = press(t, m, down)
	if m.sel != "" || m.ti.Value() != "" || m.mode != ModeAdd {
		t.Errorf("↓ past the newest: selection %q input %q mode %v, want an empty line in Add", m.sel, m.ti.Value(), m.mode)
	}
}

// ctrl+t cycles what enter adds as, the footer naming the next mode and enter
// the current one; Copy as is and Ignore ask the shell for a rule (listed once
// it answers), and only folders to scan are checked; ? explains the colours.
func TestHomeModesAskForRules(t *testing.T) {
	const refused = "refused"
	m, home := rulesHome(t, HomeConfig{Check: func(dir string) error {
		if filepath.Base(dir) == refused {
			return errBadValue
		}
		return nil
	}}, "walls", refused)

	for _, step := range []struct {
		mode FolderMode
		hint string
	}{{ModeCopyAsIs, "ctrl+t ignore"}, {ModeIgnore, "ctrl+t add"}, {ModeAdd, "ctrl+t copy as is"}, {ModeCopyAsIs, "ctrl+t ignore"}} {
		m, _ = press(t, m, ctrlT)
		if m.mode != step.mode || !strings.Contains(viewText(m.View()), step.hint) {
			t.Fatalf("after ctrl+t: mode %v, want %v with %q in:\n%s", m.mode, step.mode, step.hint, viewText(m.View()))
		}
	}

	m, _ = press(t, m, typed("~/walls"))
	if v := viewText(m.View()); !strings.Contains(v, "enter copy as is") {
		t.Errorf("enter should name the mode it adds in:\n%s", v)
	}
	m, msgs := press(t, m, enter)
	want := []FolderRuleMsg{{Dirs: []string{filepath.Join(home, "walls")}, Mode: ModeCopyAsIs}}
	if got := ruleMsgs(msgs); !reflect.DeepEqual(got, want) || len(m.entries) != 0 || m.ti.Value() != "" {
		t.Errorf("copy as is: requests %+v, entries %+v, input %q; want %+v, listed once saved, input empty", got, m.entries, m.ti.Value(), want)
	}
	m, _ = press(t, m, typed("~/"+refused))
	if m, msgs = press(t, m, enter); len(ruleMsgs(msgs)) != 0 || m.err == nil {
		t.Errorf("copy as is of a refused folder: requests %+v, error %v; want none and the reason", ruleMsgs(msgs), m.err)
	}

	m.ti.SetValue("")
	m, _ = press(t, m, ctrlT)
	m, _ = press(t, m, typed("~/"+refused))
	m, msgs = press(t, m, enter)
	if got, want := ruleMsgs(msgs), []FolderRuleMsg{{Dirs: []string{filepath.Join(home, refused)}, Mode: ModeIgnore}}; !reflect.DeepEqual(got, want) {
		t.Errorf("ignore: requests %+v, want %+v (Check is for folders to scan)", got, want)
	}

	next, _ := m.Update(tea.WindowSizeMsg{Width: 116, Height: 30}) // a 120-column terminal
	m, _ = press(t, next.(HomeModel), typed("?"))
	v := viewText(m.View())
	for _, line := range []string{"Colours", "green", "add: sorted by date and place", "blue", "copy as is: into a top folder of the", "same name, subfolders kept", "violet", "ignore: never scanned", "select a folder", "ctrl+t", "ctrl+x"} {
		if !strings.Contains(v, line) {
			t.Errorf("? lacks %q:\n%s", line, v)
		}
	}
}

// The saved rules come first, in saved order, then the folders added here;
// an entry changes mode where it stands. Enter on an empty line scans the Add
// folders and the folders made copy as is here, in list order; a rule the
// shell didn't keep leaves its folder added here as Add, and a saved one's off
// the list.
func TestHomeEntriesStayInPlace(t *testing.T) {
	m, home := rulesHome(t, HomeConfig{}, "walls", "skip", "trip", "more")
	walls := config.FolderRule{Source: source(home, "walls"), SendTo: "walls"}
	skip := config.FolderRule{Source: source(home, "skip")}
	trip := config.FolderRule{Source: source(home, "trip"), SendTo: "trip"}
	m = withRules(m, walls, skip)
	m = typeHome(typeHome(m, "~/trip"), "~/more")
	m, _ = press(t, m, ctrlT)
	m = typeHome(m, "~/trip") // made copy as is here
	m, _ = press(t, m, ctrlT)
	m, _ = press(t, m, ctrlT) // back to Add

	next, _ := m.Update(HomeRulesMsg{Rules: []config.FolderRule{walls, skip, trip}})
	m = next.(HomeModel)
	if got, want := entryLines(m), []string{shown("~/walls", " → walls/"), shown("~/skip", " ignored"), shown("~/trip", " → trip/"), shown("~/more", "")}; !slices.Equal(got, want) {
		t.Errorf("entries = %q, want %q", got, want)
	}
	_, msgs := press(t, m, enter)
	if len(msgs) != 1 || !slices.Equal(msgs[0].(StartScanMsg).Paths, []string{filepath.Join(home, "trip"), filepath.Join(home, "more")}) {
		t.Errorf("scan = %+v, want the folder made copy as is here, then the Add folder", msgs)
	}

	m = withRules(m, skip) // trip's save failed, walls' rule went elsewhere
	if got, want := entryLines(m), []string{shown("~/skip", " ignored"), shown("~/trip", ""), shown("~/more", "")}; !slices.Equal(got, want) {
		t.Errorf("after the shell's rules: entries %q, want %q", got, want)
	}
}

// ctrl+x removes the selected entry, whatever it is (a rule's through the
// shell); a click on an entry selects it.
func TestHomeRemovesAnyEntry(t *testing.T) {
	m, home := rulesHome(t, HomeConfig{}, "walls", "skip", "trip")
	m = withRules(m,
		config.FolderRule{Source: source(home, "walls"), SendTo: "walls"},
		config.FolderRule{Source: source(home, "skip")},
	)
	m = typeHome(m, "~/trip")

	m, _ = press(t, m, up)
	m, _ = press(t, m, up) // ~/skip
	m, msgs := press(t, m, ctrlX)
	if got, want := entryLines(m), []string{shown("~/walls", " → walls/"), shown("~/trip", "")}; !slices.Equal(got, want) || m.sel != "" {
		t.Errorf("ctrl+x on ~/skip: entries %q, selection %q; want %q, back on the input", got, m.sel, want)
	}
	if got := ruleMsgs(msgs); !reflect.DeepEqual(got, []FolderRuleMsg{{Dirs: []string{filepath.Join(home, "skip")}, Mode: ModeAdd, Removed: true}}) {
		t.Errorf("ctrl+x on a rule: requests %+v, want its rule dropped", got)
	}

	var keys []string
	trip := shown("~/trip", "")
	for _, target := range ClickTargets(m.View()) {
		if strings.Contains(strings.Split(viewText(m.View()), "\n")[target.Row], trip) {
			keys = target.Keys
		}
	}
	for _, k := range keys {
		m, _ = press(t, m, KeyMsgFor(k))
	}
	if line, _ := selectedLine(m); !strings.Contains(line, trip) {
		t.Fatalf("a click on %s: selected %q, want it", trip, line)
	}
	if m, msgs = press(t, m, ctrlX); len(ruleMsgs(msgs)) != 0 || !slices.Equal(entryLines(m), []string{shown("~/walls", " → walls/")}) {
		t.Errorf("ctrl+x on an Add folder: requests %+v, entries %q; want none, only it gone", ruleMsgs(msgs), entryLines(m))
	}
}

// ctrl+x with nothing selected removes the last folder added here in Add
// mode, never a saved rule, and nothing while a path is being typed.
func TestHomeCtrlXOnTheInputKeepsRules(t *testing.T) {
	m, home := rulesHome(t, HomeConfig{}, "skip", "trip", "more")
	m = withRules(m, config.FolderRule{Source: source(home, "skip")})
	m = typeHome(m, "~/trip")
	m, _ = press(t, m, typed("~/mo"))
	if m, msgs := press(t, m, ctrlX); len(m.entries) != 2 || len(msgs) != 0 {
		t.Errorf("ctrl+x while typing: entries %q, messages %v; want both kept", entryLines(m), msgs)
	}
	m.ti.SetValue("")
	m, _ = press(t, m, ctrlX)
	if got, want := entryLines(m), []string{shown("~/skip", " ignored")}; !slices.Equal(got, want) {
		t.Errorf("ctrl+x: entries %q, want %q (the folder added here gone)", got, want)
	}
	if m, msgs := press(t, m, ctrlX); len(m.entries) != 1 || len(ruleMsgs(msgs)) != 0 {
		t.Errorf("ctrl+x with only a saved rule listed: entries %q, requests %+v; want the rule kept", entryLines(m), ruleMsgs(msgs))
	}
}

// A saved copy-as-is folder is scanned once added again in its mode, without
// asking the shell for a rule it already has.
func TestHomeScansACopiedFolderAddedAgain(t *testing.T) {
	m, home := rulesHome(t, HomeConfig{}, "walls")
	m = withRules(m, config.FolderRule{Source: source(home, "walls"), SendTo: "walls"})
	if len(m.scanPaths()) != 0 {
		t.Fatalf("a saved rule alone is scanned: %v", m.scanPaths())
	}
	m, _ = press(t, m, ctrlT)
	m, _ = press(t, m, typed("~/walls"))
	m, msgs := press(t, m, enter)
	if len(ruleMsgs(msgs)) != 0 || !slices.Equal(m.scanPaths(), []string{filepath.Join(home, "walls")}) {
		t.Errorf("requests %+v, scan %v; want none, and the folder scanned", ruleMsgs(msgs), m.scanPaths())
	}
}

// The ? list fits a 120- or 173-column terminal (the screen gets four columns
// less) without cutting a line, in two columns where it is short.
func TestHomeHelpFits(t *testing.T) {
	for _, size := range [][2]int{{116, 23}, {116, 40}, {169, 21}} {
		var m tea.Model = NewHomeModel(HomeConfig{})
		m, _ = m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		m, _ = m.Update(typed("?"))
		for line := range strings.SplitSeq(viewText(m.View()), "\n") {
			if line = strings.TrimRight(line, " "); strings.Contains(line, "│") && !strings.HasSuffix(line, "│") {
				t.Errorf("%dx%d: a line of the ? list is cut: %q", size[0], size[1], line)
			}
		}
	}
}

// Folders dropped together in Copy as is or Ignore go to the shell as one
// request, saved in one go: a request each would race to be saved.
func TestHomeSavesFoldersDroppedTogetherOnce(t *testing.T) {
	m, home := rulesHome(t, HomeConfig{}, "a", "b")
	m, _ = press(t, m, ctrlT)
	m, _ = press(t, m, ctrlT) // ignore
	a, b := filepath.Join(home, "a"), filepath.Join(home, "b")
	_, msgs := press(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("'" + a + "' '" + b + "'"), Paste: true})
	want := []FolderRuleMsg{{Dirs: []string{a, b}, Mode: ModeIgnore}}
	if got := ruleMsgs(msgs); !reflect.DeepEqual(got, want) {
		t.Errorf("dropping two folders to ignore asked for %+v, want %+v", got, want)
	}
}

// The selection is a folder, not a place in the list: rules sent again
// without an unplugged drive's entries leave it on the folder selected, so
// enter saves the preview on it; once its own entry is gone it ends, preview
// and all.
func TestHomeSelectionFollowsItsFolder(t *testing.T) {
	m, home := rulesHome(t, HomeConfig{}, "walls", "skip", "trip")
	walls := config.FolderRule{Source: source(home, "walls"), SendTo: "walls"}
	skip := config.FolderRule{Source: source(home, "skip")}
	m = withRules(m, walls, skip)
	m = typeHome(m, "~/trip")
	m, _ = press(t, m, up)
	m, _ = press(t, m, up)    // ~/skip
	m, _ = press(t, m, ctrlT) // preview Add

	m = withRules(m, skip) // the drive with ~/walls unplugged
	if line, _ := selectedLine(m); !strings.Contains(line, shown("~/skip", "")) {
		t.Errorf("after the list changed, selected %q; want ~/skip still", line)
	}
	_, msgs := press(t, m, enter)
	if got, want := ruleMsgs(msgs), []FolderRuleMsg{{Dirs: []string{filepath.Join(home, "skip")}, Mode: ModeAdd}}; !reflect.DeepEqual(got, want) {
		t.Errorf("enter saved %+v, want the preview on ~/skip: %+v", got, want)
	}

	m = withRules(m) // ~/skip's drive gone too
	if _, marks := selectedLine(m); m.Nested() || marks != 1 {
		t.Errorf("its entry gone: still selected (%d ❯ on screen); want back on the input", marks)
	}
	if _, msgs := press(t, m, enter); len(ruleMsgs(msgs)) != 0 {
		t.Errorf("enter after the selected entry went saved %+v; want nothing", ruleMsgs(msgs))
	}
}

// A folder picked in the system window while an entry is selected goes to
// the list, and the selection ends: rules sent after without that entry
// leave nothing selected to act on, and the tab draws.
func TestHomePickedFolderEndsTheSelection(t *testing.T) {
	m, home := rulesHome(t, HomeConfig{PickFolder: func() (string, error) { return "", nil }}, "skip", "trip")
	m = withRules(m, config.FolderRule{Source: source(home, "skip")})
	m, _ = press(t, m, tea.KeyMsg{Type: tea.KeyCtrlO})
	m, _ = press(t, m, up) // ~/skip, while the window is open
	next, _ := m.Update(folderPickedMsg{dir: filepath.Join(home, "trip")})
	if next.(HomeModel).Nested() {
		t.Error("still selected right after a folder was picked")
	}
	m = withRules(next.(HomeModel)) // ~/skip's rule gone
	if m.Nested() {
		t.Errorf("still selected (%q) after a folder was picked", m.sel)
	}
	_ = m.View()
	if _, msgs := press(t, m, ctrlX); len(ruleMsgs(msgs)) != 0 {
		t.Errorf("ctrl+x after the pick asked for %+v; want nothing", ruleMsgs(msgs))
	}
}

// A folder added here, then made a rule, is a rule from the moment it is
// asked for: ctrl+x on the input leaves it, before its rule comes back from
// the shell and after.
func TestHomeCtrlXKeepsAFolderMadeARule(t *testing.T) {
	m, home := rulesHome(t, HomeConfig{}, "trip")
	m = typeHome(m, "~/trip")
	m, _ = press(t, m, up)
	m, _ = press(t, m, ctrlT) // copy as is
	m, msgs := press(t, m, enter)
	if len(ruleMsgs(msgs)) != 1 {
		t.Fatalf("enter asked for %+v, want the rule", ruleMsgs(msgs))
	}
	if m, _ = press(t, m, ctrlX); len(m.entries) != 1 {
		t.Errorf("ctrl+x before the rule came back removed it: entries %q", entryLines(m))
	}
	m = withRules(m, config.FolderRule{Source: source(home, "trip"), SendTo: "trip"})
	if m, _ = press(t, m, ctrlX); len(m.entries) != 1 {
		t.Errorf("ctrl+x after the rule came back removed it: entries %q", entryLines(m))
	}
}

// Saved rules come first, before the folders added here: rules that arrive
// after folders were listed (another library switched to, a drive plugged
// in) go in before the first folder added here.
func TestHomeRulesArrivingLateComeFirst(t *testing.T) {
	m, home := rulesHome(t, HomeConfig{}, "trip", "walls")
	m.Add(filepath.Join(home, "trip"))
	m = withRules(m, config.FolderRule{Source: source(home, "walls"), SendTo: "walls"})
	if got, want := entryLines(m), []string{shown("~/walls", " → walls/"), shown("~/trip", "")}; !slices.Equal(got, want) {
		t.Errorf("entries %q, want %q", got, want)
	}
}

// A folder picked in the system window is added in the mode shown, as a
// typed one is.
func TestHomePickedFolderTakesTheModeShown(t *testing.T) {
	m, home := rulesHome(t, HomeConfig{PickFolder: func() (string, error) { return "", nil }}, "skip")
	m, _ = press(t, m, ctrlT)
	m, _ = press(t, m, ctrlT) // ignore
	m, _ = press(t, m, tea.KeyMsg{Type: tea.KeyCtrlO})
	next, cmd := m.Update(folderPickedMsg{dir: filepath.Join(home, "skip")})
	_ = next
	if got, want := ruleMsgs(runCmd(cmd)), []FolderRuleMsg{{Dirs: []string{filepath.Join(home, "skip")}, Mode: ModeIgnore}}; !reflect.DeepEqual(got, want) {
		t.Errorf("a folder picked in Ignore mode asked for %+v, want %+v", got, want)
	}
}

// A selection whose entry leaves the list ends, walking or not.
func TestHomeSelectionEndsWithItsEntry(t *testing.T) {
	m, home := rulesHome(t, HomeConfig{}, "skip")
	m = withRules(m, config.FolderRule{Source: source(home, "skip")})
	m.sel, m.histIdx = source(home, "skip"), -1 // selected, no walk going on
	m = withRules(m)
	if m.Nested() {
		t.Errorf("still selected (%q) after its entry left the list", m.sel)
	}
	_ = m.View()
}

// A walk keeps its place by folder when an entry before it leaves the list:
// ↓ from the newest left goes back to the input.
func TestHomeWalkKeepsItsPlaceWhenTheListShrinks(t *testing.T) {
	m, home := rulesHome(t, HomeConfig{}, "walls", "skip", "trip")
	walls := config.FolderRule{Source: source(home, "walls"), SendTo: "walls"}
	skip := config.FolderRule{Source: source(home, "skip")}
	trip := config.FolderRule{Source: source(home, "trip")}
	m = withRules(m, walls, skip, trip)
	m, _ = press(t, m, up)
	m, _ = press(t, m, up)        // ~/skip
	m = withRules(m, walls, skip) // ~/trip's drive unplugged
	if m, _ = press(t, m, down); m.Nested() {
		line, _ := selectedLine(m)
		t.Errorf("↓ from the newest entry selected %q; want back on the input", line)
	}
}

// Folder rules waiting for a scan keep a copy off, so enter scans for them
// with no folder listed, and the tab says why.
func TestHomeScansForWaitingRules(t *testing.T) {
	m := NewHomeModel(HomeConfig{})
	next, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	// the only file planned may be the one an ignore leaves out
	for planned, want := range map[int]string{3: "3 files (scan first", 0: "nothing (scan first"} {
		next, _ = next.Update(HomeLibraryMsg{Planned: planned, RulesWait: true})
		if v := ansi.Strip(next.View()); !strings.Contains(v, want) {
			t.Errorf("%d planned: nothing says a scan is needed:\n%s", planned, v)
		}
	}
	_, cmd := next.Update(KeyMsgFor("enter"))
	if cmd == nil {
		t.Fatal("enter did nothing")
	}
	if msg, ok := cmd().(StartScanMsg); !ok || len(msg.Paths) != 0 {
		t.Errorf("enter = %#v, want a scan of no folder", msg)
	}
}
