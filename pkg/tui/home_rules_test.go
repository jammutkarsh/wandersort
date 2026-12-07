package tui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/path"
)

// homeScenarioViews drives the Add tab through adding, walking, removing and
// help, the folders made under a fresh HOME, and returns every view on the way.
func homeScenarioViews(t *testing.T, cfg func(home string) HomeConfig) []string {
	t.Helper()
	// in colour, so a colour that changed shows
	profile, dark := lipgloss.ColorProfile(), lipgloss.HasDarkBackground()
	lipgloss.SetColorProfile(termenv.TrueColor)
	lipgloss.SetHasDarkBackground(true)
	t.Cleanup(func() {
		lipgloss.SetColorProfile(profile)
		lipgloss.SetHasDarkBackground(dark)
	})
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, d := range []string{"trip", "walls", "older"} {
		if err := os.Mkdir(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var views []string
	var m tea.Model = NewHomeModel(cfg(home))
	m, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 16})
	m, _ = m.Update(HomeLibraryMsg{Planned: 3, Placed: 2})
	views = append(views, m.View())
	for _, k := range []tea.KeyMsg{
		{Type: tea.KeyRunes, Runes: []rune("~/trip")},
		{Type: tea.KeyEnter},
		{Type: tea.KeyRunes, Runes: []rune("~/walls")},
		{Type: tea.KeyEnter},
		{Type: tea.KeyCtrlT},
		{Type: tea.KeyUp},
		{Type: tea.KeyUp},
		{Type: tea.KeyUp},
		{Type: tea.KeyCtrlX},
		{Type: tea.KeyDown},
		{Type: tea.KeyDown},
		{Type: tea.KeyDown},
		{Type: tea.KeyRunes, Runes: []rune("?")},
		{Type: tea.KeyEsc},
		{Type: tea.KeyCtrlT},
		{Type: tea.KeyRunes, Runes: []rune("~/older")},
		{Type: tea.KeyEnter},
		{Type: tea.KeyUp},
		{Type: tea.KeyCtrlX},
		{Type: tea.KeyDown},
		{Type: tea.KeyEnter},
	} {
		var cmd tea.Cmd
		m, cmd = m.Update(k)
		views = append(views, m.View())
		if cmd != nil {
			if msg, ok := cmd().(StartScanMsg); ok {
				views = append(views, strings.Join(msg.Paths, "|"))
			}
		}
	}
	return views
}

// With folder rules off, the Add tab is the one before them, byte for byte
// (clickable spans included), even with rules saved: the views were taken from
// that version (testdata/home_gate_off.golden).
func TestHomeWithFolderRulesOffIsUnchanged(t *testing.T) {
	views := homeScenarioViews(t, func(home string) HomeConfig {
		return HomeConfig{
			History:    []string{filepath.Join(home, "older")},
			PickFolder: func() (string, error) { return "", nil },
			Rules: []config.FolderRule{
				{Source: path.ToSourcePath(filepath.Join(home, "walls")), SendTo: "walls"},
				{Source: path.ToSourcePath(filepath.Join(home, "older"))},
			},
		}
	})
	got := strings.ReplaceAll(strings.Join(views, "\n=====\n"), os.Getenv("HOME"), "<HOME>")
	want, err := os.ReadFile(filepath.Join("testdata", "home_gate_off.golden"))
	if err != nil {
		t.Fatal(err)
	}
	gotViews, wantViews := strings.Split(got, "\n=====\n"), strings.Split(string(want), "\n=====\n")
	if len(gotViews) != len(wantViews) {
		t.Fatalf("%d views, want %d", len(gotViews), len(wantViews))
	}
	for i := range wantViews {
		if gotViews[i] != wantViews[i] {
			t.Errorf("view %d differs:\n%s\nwant:\n%s", i, viewText(gotViews[i]), viewText(wantViews[i]))
		}
	}
}

// rulesHome is an Add tab with folder rules on, sized, over a fresh HOME
// holding the folders named; it returns the model and HOME.
func rulesHome(t *testing.T, cfg HomeConfig, folders ...string) (HomeModel, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, d := range folders {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg.FolderRules = true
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

// ctrl+t cycles what enter does, and the footer names the next mode; in Copy
// as is and Ignore a folder becomes a rule request, never an Add folder, and
// only Add and Copy as is refuse what Check refuses.
func TestHomeModesAddFolderRules(t *testing.T) {
	const refused = "refused"
	m, home := rulesHome(t, HomeConfig{Check: func(dir string) error {
		if filepath.Base(dir) == refused {
			return errBadValue
		}
		return nil
	}}, "walls", "skip", refused)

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
	m, msgs := press(t, m, enter)
	want := []FolderRuleMsg{{Dir: filepath.Join(home, "walls"), Mode: ModeCopyAsIs}}
	if got := ruleMsgs(msgs); !slices.Equal(got, want) || len(m.added) != 0 || m.ti.Value() != "" {
		t.Errorf("copy as is: rule requests %+v, added %v, input %q; want %+v, nothing added, input empty", got, m.added, m.ti.Value(), want)
	}
	m, _ = press(t, m, typed("~/"+refused))
	if m, msgs = press(t, m, enter); len(ruleMsgs(msgs)) != 0 || m.err == nil {
		t.Errorf("copy as is of a refused folder: rule requests %+v, error %v; want none and the reason", ruleMsgs(msgs), m.err)
	}

	m.ti.SetValue("")
	m, _ = press(t, m, ctrlT)
	m, _ = press(t, m, typed("~/"+refused))
	m, msgs = press(t, m, enter)
	want = []FolderRuleMsg{{Dir: filepath.Join(home, refused), Mode: ModeIgnore}}
	if got := ruleMsgs(msgs); !slices.Equal(got, want) {
		t.Errorf("ignore: rule requests %+v, want %+v (Check is for folders to scan)", got, want)
	}
	if v := viewText(m.View()); !strings.Contains(v, "ctrl+t add") {
		t.Errorf("the footer should name the next mode:\n%s", v)
	}
	m, _ = press(t, m, typed("?"))
	if v := viewText(m.View()); !strings.Contains(v, "switch what adding does") {
		t.Errorf("? should list ctrl+t:\n%s", v)
	}
}

// The saved rules show under Copy as is (with the folder they go to) and
// Ignore; enter on an empty line scans the Add folders and the folders made
// copy as is here, while they still are.
func TestHomeListsRulesAndScansCopiedFolders(t *testing.T) {
	m, home := rulesHome(t, HomeConfig{}, "trip", "walls", "phone", "skip")
	src := func(d string) string { return path.ToSourcePath(filepath.Join(home, d)) }
	m = typeHome(m, "~/trip")
	next, _ := m.Update(HomeRulesMsg{Rules: []config.FolderRule{
		{Source: src("walls"), SendTo: "walls"},
		{Source: src("phone"), SendTo: "phone"},
		{Source: src("skip")},
	}, Copied: src("walls")})
	m = next.(HomeModel)

	v := viewText(m.View())
	for _, want := range []string{"Copy as is", "~/walls → walls/", "~/phone → phone/", "Ignore", "~/skip"} {
		if !strings.Contains(v, want) {
			t.Errorf("view lacks %q:\n%s", want, v)
		}
	}
	if strings.Index(v, "Add photos from") > strings.Index(v, "Copy as is") || strings.Index(v, "Copy as is") > strings.Index(v, "Ignore") {
		t.Errorf("sections out of order:\n%s", v)
	}

	_, msgs := press(t, m, enter)
	var scan StartScanMsg
	for _, msg := range msgs {
		if s, ok := msg.(StartScanMsg); ok {
			scan = s
		}
	}
	if want := []string{filepath.Join(home, "trip"), filepath.Join(home, "walls")}; !slices.Equal(scan.Paths, want) {
		t.Errorf("scan = %v, want the Add folder and the one made copy as is here %v", scan.Paths, want)
	}

	// made ignored since: no longer scanned
	next, _ = m.Update(HomeRulesMsg{Rules: []config.FolderRule{{Source: src("walls")}}})
	m = next.(HomeModel)
	if _, msgs = press(t, m, enter); len(msgs) != 1 || !slices.Equal(msgs[0].(StartScanMsg).Paths, []string{filepath.Join(home, "trip")}) {
		t.Errorf("after the folder was ignored the scan = %+v, want only the Add folder", msgs)
	}
}

// ↑ lifts any listed folder into the input in its own mode, rules included;
// ctrl+x then removes that one (a rule by its source), and with nothing
// lifted it removes the last folder of the mode's list. A click on a listed
// folder lifts it the same way.
func TestHomeLiftsAndRemovesAnyListedFolder(t *testing.T) {
	m, home := rulesHome(t, HomeConfig{}, "trip", "more", "walls", "phone", "skip")
	src := func(d string) string { return path.ToSourcePath(filepath.Join(home, d)) }
	m = typeHome(typeHome(m, "~/trip"), "~/more")
	next, _ := m.Update(HomeRulesMsg{Rules: []config.FolderRule{
		{Source: src("walls"), SendTo: "walls"},
		{Source: src("phone"), SendTo: "phone"},
		{Source: src("skip")},
	}})
	m = next.(HomeModel)

	for range 4 { // the Add folders, newest first, then Copy as is: ~/phone, ~/walls
		m, _ = press(t, m, up)
	}
	if m.ti.Value() != filepath.Join("~", "walls") || m.mode != ModeCopyAsIs || strings.Contains(viewText(m.View()), "walls → walls/") {
		t.Fatalf("↑×4: input %q mode %v; want the copy-as-is folder lifted out of its list in its mode:\n%s", m.ti.Value(), m.mode, viewText(m.View()))
	}
	m, msgs := press(t, m, ctrlX)
	if got := ruleMsgs(msgs); !slices.Equal(got, []FolderRuleMsg{{Dir: src("walls"), Drop: true}}) || m.ti.Value() != "" {
		t.Errorf("ctrl+x on a lifted rule: requests %+v, input %q; want its rule dropped, input empty", got, m.ti.Value())
	}

	m, _ = press(t, m, ctrlT)
	m, _ = press(t, m, ctrlT) // back to Add
	m, _ = press(t, m, up)
	m, _ = press(t, m, up) // the older Add folder, lifted
	if m.ti.Value() != filepath.Join("~", "trip") {
		t.Fatalf("↑↑: input %q, want ~/trip", m.ti.Value())
	}
	m, _ = press(t, m, ctrlX)
	if !slices.Equal(m.added, []string{filepath.Join(home, "more")}) || m.ti.Value() != "" {
		t.Errorf("ctrl+x on a lifted Add folder: list %v, input %q; want only it gone", m.added, m.ti.Value())
	}

	m, _ = press(t, m, ctrlT)
	m, _ = press(t, m, ctrlT) // Ignore
	if _, msgs = press(t, m, ctrlX); !slices.Equal(ruleMsgs(msgs), []FolderRuleMsg{{Dir: src("skip"), Drop: true}}) {
		t.Errorf("ctrl+x in Ignore: requests %+v, want the last ignored folder dropped", ruleMsgs(msgs))
	}

	var keys []string
	for _, target := range ClickTargets(m.View()) {
		line := strings.Split(viewText(m.View()), "\n")[target.Row]
		if strings.Contains(line, "~/skip") {
			keys = target.Keys
		}
	}
	if len(keys) == 0 {
		t.Fatalf("the ignored folder is not clickable:\n%s", viewText(m.View()))
	}
	for _, k := range keys {
		m, _ = press(t, m, KeyMsgFor(k))
	}
	if m.ti.Value() != filepath.Join("~", "skip") || m.mode != ModeIgnore {
		t.Errorf("a click on ~/skip: input %q mode %v, want it lifted in Ignore", m.ti.Value(), m.mode)
	}
}
