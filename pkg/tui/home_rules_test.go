package tui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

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
		if strings.HasPrefix(strings.TrimSpace(line), "✓") {
			out = append(out, strings.TrimSpace(line))
		}
	}
	return out
}

// One folder, one entry: adding a folder copied as is again in Add mode turns
// its entry back to Add where it stands, and asks the shell to drop its rule.
func TestHomeOneEntryPerFolder(t *testing.T) {
	m, home := rulesHome(t, HomeConfig{}, "PhoneBackup", "trip")
	m = withRules(m, config.FolderRule{Source: source(home, "PhoneBackup"), SendTo: "PhoneBackup"})
	m = typeHome(m, "~/trip")

	m, _ = press(t, m, typed("~/PhoneBackup"))
	m, msgs := press(t, m, enter)
	want := []string{"✓ ~/PhoneBackup", "✓ ~/trip"}
	if got := entryLines(m); !slices.Equal(got, want) {
		t.Errorf("entries = %q, want %q", got, want)
	}
	if got := ruleMsgs(msgs); !slices.Equal(got, []FolderRuleMsg{{Dir: filepath.Join(home, "PhoneBackup"), Mode: ModeAdd}}) {
		t.Errorf("rule requests = %+v, want its rule dropped", got)
	}
	if got := m.Folders(); !slices.Equal(got, []string{filepath.Join(home, "PhoneBackup"), filepath.Join(home, "trip")}) {
		t.Errorf("folders to add = %v, want both, in list order", got)
	}
}

// ↑/↓ walk every entry, newest first, then the recent folders, and ↓ past the
// newest empties the line; a walked entry comes up in its own mode, and
// ctrl+t then enter changes its mode where it stands.
func TestHomeWalksAndEditsEveryEntry(t *testing.T) {
	m, home := rulesHome(t, HomeConfig{History: nil}, "walls", "skip", "trip", "older")
	m.cfg.History = []string{filepath.Join(home, "older")}
	m = withRules(m,
		config.FolderRule{Source: source(home, "walls"), SendTo: "walls"},
		config.FolderRule{Source: source(home, "skip")},
	)
	m = typeHome(m, "~/trip")
	listed := []string{"✓ ~/walls → walls/", "✓ ~/skip ignored", "✓ ~/trip"}

	for _, step := range []struct {
		key  tea.KeyMsg
		want string
		mode FolderMode
	}{
		{up, "~/trip", ModeAdd},
		{up, "~/skip", ModeIgnore},
		{up, "~/walls", ModeCopyAsIs},
		{up, "~/older", ModeAdd},
		{down, "~/walls", ModeCopyAsIs},
		{down, "~/skip", ModeIgnore},
	} {
		m, _ = press(t, m, step.key)
		if m.ti.Value() != filepath.FromSlash(step.want) || m.mode != step.mode {
			t.Fatalf("input %q mode %v, want %q mode %v", m.ti.Value(), m.mode, step.want, step.mode)
		}
		if got := entryLines(m); !slices.Equal(got, listed) {
			t.Fatalf("walking moved the entries: %q, want %q", got, listed)
		}
	}

	m, _ = press(t, m, ctrlT) // ignore → add
	m, msgs := press(t, m, enter)
	if got, want := entryLines(m), []string{"✓ ~/walls → walls/", "✓ ~/skip", "✓ ~/trip"}; !slices.Equal(got, want) {
		t.Errorf("after making ~/skip Add: entries %q, want %q", got, want)
	}
	if got := ruleMsgs(msgs); !slices.Equal(got, []FolderRuleMsg{{Dir: filepath.Join(home, "skip"), Mode: ModeAdd}}) {
		t.Errorf("rule requests = %+v, want its rule dropped", got)
	}
	m, _ = press(t, m, up)
	m, _ = press(t, m, down)
	if m.ti.Value() != "" || m.mode != ModeAdd {
		t.Errorf("↓ past the newest: input %q mode %v, want an empty line in Add", m.ti.Value(), m.mode)
	}
}
