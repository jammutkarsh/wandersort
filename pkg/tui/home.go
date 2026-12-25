package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/human"
	"github.com/jammutkarsh/wandersort/pkg/path"
)

// StartScanMsg asks the shell to scan Paths. Force re-reads every file
// already added; OverEdits is the answer that Organise's edits may go.
type StartScanMsg struct {
	Paths     []string
	Force     bool
	OverEdits bool
}

// DiscardPlanMsg asks the shell to take every file not yet copied off the list, so the
// folders can be added again from scratch.
type DiscardPlanMsg struct{}

// DiscardPlanAsk is the question before a DiscardPlanMsg.
func DiscardPlanAsk(planned int) Ask {
	return Ask{
		Title: fmt.Sprintf("Start over with %s?", human.Plural(planned, "file", "files")),
		Detail: "Takes the files not copied yet off the list, along with your edits from Organise. Copied files stay. " +
			"Add the folders again to sort them again.",
		Action: "start over",
		Msg:    DiscardPlanMsg{},
	}
}

// ResetAsk is the question before `admin db --reset`. Placed files stay on
// disk but untracked, so re-importing a card copies them again: the question
// says so.
func ResetAsk(placed int) Ask {
	a := Ask{
		Title:  "Reset the library?",
		Detail: "Forgets everything scanned, planned and edited. Settings stay. Undo with admin db --restore until the next copy or reset.",
	}
	if placed > 0 {
		a.Title = fmt.Sprintf("Forget the %s already in the library?", human.Plural(placed, "file", "files"))
		a.Detail = "They stay on disk, but adding them again copies them twice, and check skips them. " + a.Detail
	}
	return a
}

// OpenReviewMsg asks the shell to review the proposal already in the database.
type OpenReviewMsg struct{}

// HomeErrMsg is a shell-side failure for the home screen to show above its
// footer. Never fatal.
type HomeErrMsg struct{ Err error }

// HomeNoteMsg is a shell-side success for the home screen to confirm above its
// footer, such as a settings save.
type HomeNoteMsg struct{ Text string }

// FolderMode is what adding a folder on the Add tab does with it.
type FolderMode int

const (
	// ModeAdd lists it to scan, its files sorted by date and place.
	ModeAdd FolderMode = iota
	// ModeCopyAsIs saves it as a folder copied into the library as it is.
	ModeCopyAsIs
	// ModeIgnore saves it as a folder no scan reads.
	ModeIgnore
)

// modeNames are the modes as the Add tab words them, in ctrl+t order.
var modeNames = [...]string{ModeAdd: "add", ModeCopyAsIs: "copy as is", ModeIgnore: "ignore"}

// modeColours colour each mode's entries and the input while adding in it, so
// the mode reads without the footer; a text cue beside an entry says it too.
// Ignore takes the brand violet: distinct, and not a warning.
var modeColours = [...]lipgloss.AdaptiveColor{ModeAdd: Success, ModeCopyAsIs: Folder, ModeIgnore: Primary}

// modeStyle is mode's colour, bold for marks and the prompt.
func modeStyle(mode FolderMode) lipgloss.Style {
	return lipgloss.NewStyle().Foreground(modeColours[mode])
}

// FolderRuleMsg asks the shell to make Mode the rule for each folder in Dirs
// (as added), in one save: no rule at all for ModeAdd. Removed says the
// folders left the list.
type FolderRuleMsg struct {
	Dirs    []string
	Mode    FolderMode
	Removed bool
}

// HomeRulesMsg is the saved folder rules whose folders are here now, listed
// on the Add tab.
type HomeRulesMsg struct{ Rules []config.FolderRule }

// AskMsg puts a question up on the Add or Settings tab before something hard to undo.
type AskMsg struct{ Ask Ask }

// HomeConfig wires the home screen to the shell.
type HomeConfig struct {
	// Suggest completes a typed path; nil disables the dropdown.
	Suggest func(typed string) []string
	// Check refuses a folder as it is added (one inside the library, say);
	// nil accepts every folder.
	Check func(dir string) error
	// LastScan is the finished scan's summary, rendered dim above the input —
	// empty on the first run, filled once a scan in this session has completed.
	LastScan []string
	// History is the folders scanned before, newest first; ↑ on an empty line
	// walks it, after the folders added here.
	History []string
	// PickFolder opens the system's folder dialog and returns the folder
	// chosen ("" when closed without one); nil leaves the dialog out.
	PickFolder func() (string, error)
	// Rules is the saved folder rules whose folders are here now.
	Rules []config.FolderRule
	// CopiedTo is the library folder a copy-as-is rule sends the files of a
	// folder (its key) to, "" for none; nil for none at all.
	CopiedTo func(key string) string
	// Ignored reports whether a folder (its key) sits inside a folder the
	// library ignores, so nothing in it is scanned; nil for none.
	Ignored func(key string) bool
}

// folderPickedMsg is the folder dialog's answer.
type folderPickedMsg struct {
	dir string
	err error
}

// pickFolder opens the dialog off the UI goroutine.
func (m HomeModel) pickFolder() tea.Cmd {
	pick := m.cfg.PickFolder
	return func() tea.Msg {
		dir, err := pick()
		return folderPickedMsg{dir: dir, err: err}
	}
}

// HomeLibraryMsg is where the open library's files stand, for the status above
// the input: Planned wait to be copied (ctrl+r discards them), Placed are in
// the library, Edits wait in Organise's draft.
type HomeLibraryMsg struct {
	Planned, Sidecars, Placed, Edits int // Planned counts Sidecars (edit files that travel with a photo)
	// RulesWait is true while a plan that doesn't follow the folder rules yet keeps a copy off: a scan needs no folder then.
	RulesWait bool
}

// messageFor is how long a warning or note stays above the footer.
const messageFor = 5 * time.Second

// messageExpiredMsg ends the message numbered shown, if it is still up.
type messageExpiredMsg struct{ shown int }

// maxHomeSuggestions caps the completion list under the input; it renders above
// the footer, so an unbounded list would push the folder list off screen.
const maxHomeSuggestions = 5

// HomeModel is the landing screen: a folder list built by dropping folders on
// the terminal or typing one path per enter (so spaces need no quoting), with
// directory completion. Each folder is listed once, in the mode it is added
// in: Add, Copy as is or Ignore.
type HomeModel struct {
	cfg   HomeConfig
	err   error
	paths *path.Resolver

	ask  *Ask   // a full-screen question before something hard to undo
	note string // a success line; cleared by an error
	// entries is every folder listed: the saved rules here first, then the
	// folders added in this session; an entry never moves
	entries []homeEntry
	// copied is the folders made copy as is here (keys), scanned with the Add
	// folders
	copied []string
	sugg   []string
	// ↑/↓ walk: the entries (newest first), selected in the list itself,
	// then History, shown in the input.
	walk       []walkStep
	ti         textinput.Model
	lib        HomeLibraryMsg
	suggCursor int // ↑/↓-picked completion; -1 = none picked
	histIdx    int // walk entry in the input; -1 = not walking
	// sel is the key of the entry selected, "" for none (the input has the
	// cursor): a folder, so entries leaving the list never move it to another
	sel      string
	preview  FolderMode // the mode the selected entry shows; enter saves it
	shown    int        // which err/note is up, so only its own timer clears it
	w, h     int
	mode     FolderMode // what enter, a drop and ctrl+o add as
	walkFrom FolderMode // the mode the walk began in

	showKeys bool // the ? overlay is up
	picking  bool // the folder window is open; one at a time
}

// homeEntry is one folder listed on the Add tab.
type homeEntry struct {
	dir    string // as added, or a rule's folder: shown and scanned
	key    string // canonical, in source-path form: one entry per folder
	sendTo string // the library folder a copy-as-is entry goes to, once saved
	mode   FolderMode
	added  bool // added in this session, so it stays listed without a rule
}

// walkStep is one stop of the ↑/↓ walk: an entry (its key), or a folder
// scanned before (key "").
type walkStep struct {
	dir string
	key string
}

// homeKeys is the Add tab's full key list, behind ?. In two columns the first
// three groups go left: the short ones last, so both fit 120 columns.
var homeKeys = []KeyGroup{
	{"Folders", []KeyLine{
		{"drop", "drag a folder onto the terminal to add it"},
		{"ctrl+o", "choose a folder in a window"},
		{"enter", "add the folder typed, in the colour shown"},
		{"tab", "complete the folder name"},
		{"ctrl+t", "switch what adding does: add, copy as is, ignore"},
		{"ctrl+x", "remove the last folder added (rules stay)"},
	}},
	{"A folder in the list", []KeyLine{
		{"↑ ↓", "on an empty line: select a folder, then recent ones"},
		{"ctrl+t", "show it as the next mode; enter saves it"},
		{"ctrl+x", "remove it, stop copying it as is, or stop ignoring it"},
		{"esc", "back to the input"},
	}},
	{"Adding", []KeyLine{
		{"enter", "on an empty line: scan the folders listed"},
		{"ctrl+g", "add again, reading every file again (slower)"},
		{"ctrl+r", "start over: take the files not copied yet off the list"},
	}},
	{"Colours", []KeyLine{
		{modeStyle(ModeAdd).Render("green"), "add: sorted by date and place"},
		{modeStyle(ModeCopyAsIs).Render("blue"), "copy as is: into a top folder of the"},
		{"", "same name, subfolders kept"},
		{modeStyle(ModeIgnore).Render("violet"), "ignore: never scanned"},
	}},
	{"App", []KeyLine{
		{"shift+tab", "next tab"},
		{"esc esc", "quit"},
		{"ctrl+c", "quit"},
	}},
}

func NewHomeModel(cfg HomeConfig) HomeModel {
	paths := path.New()
	ti := textinput.New()
	ti.Focus()
	m := HomeModel{cfg: cfg, ti: ti, paths: paths, suggCursor: -1, histIdx: -1}
	m.setRules(cfg.Rules)
	m.setMode(ModeAdd)
	m.refresh()
	return m
}

// placeholders say what to do in each mode.
var placeholders = [...]string{
	ModeAdd:      "Drop a folder here, or type its path",
	ModeCopyAsIs: "Drop a folder to copy as is, or type its path",
	ModeIgnore:   "Drop a folder to ignore, or type its path",
}

// setMode makes enter add as mode; the prompt takes its colour.
func (m *HomeModel) setMode(mode FolderMode) {
	m.mode = mode
	m.ti.Prompt = modeStyle(mode).Bold(true).Render("❯ ")
	m.ti.Placeholder = placeholders[mode]
	m.ti.PlaceholderStyle = modeStyle(mode).Faint(true)
}

// Busy is never true for the folder input: it is where a session waits.
func (m HomeModel) Busy() bool { return false }

// Nested reports a question, the key list or a selected folder up: esc closes
// it.
func (m HomeModel) Nested() bool { return m.ask != nil || m.showKeys || m.sel != "" }

func (m HomeModel) Init() tea.Cmd { return textinput.Blink }

func (m HomeModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		// a long path scrolls to keep the cursor in sight: prompt and cursor cell
		m.ti.Width = max(m.w-ansi.StringWidth(Prompt())-1, 0)
		m.ti.SetCursor(m.ti.Position())
		return m, nil
	case HomeErrMsg:
		return m, m.show(msg.Err, "")
	case HomeNoteMsg:
		return m, m.show(nil, msg.Text)
	case messageExpiredMsg:
		if msg.shown == m.shown {
			m.err, m.note = nil, ""
		}
		return m, nil
	case HomeLibraryMsg:
		m.lib = msg
		return m, nil
	case HomeRulesMsg:
		m.setRules(msg.Rules)
		return m, nil
	case AskMsg:
		m.ask = &msg.Ask
		return m, nil
	case folderPickedMsg:
		m.picking = false
		if m.sel != "" {
			m.unselect() // the folder picked goes to the input's list
		}
		switch {
		case msg.err != nil:
			return m, m.show(msg.err, "")
		case msg.dir == "":
			return m, nil
		}
		cmd, _ := m.addDropped(msg.dir)
		return m, cmd
	case tea.KeyMsg:
		if m.ask != nil {
			done, cmd := m.ask.Key(msg)
			if done {
				m.ask = nil
			}
			return m, cmd
		}
		if m.showKeys {
			m.showKeys = false
			return m, nil
		}
		if m.sel != "" {
			if next, cmd, done := m.selectedKey(msg); done {
				return next, cmd
			}
			m.unselect() // any other key is for the input
		}
		// Every letter is ordinary input here — the input is always focused —
		// so the screen's own commands are ctrl-chorded, and ? is only help
		// on an empty line.
		switch msg.String() {
		case "?":
			if m.ti.Value() == "" {
				m.showKeys = true
				return m, nil
			}
		case "ctrl+c":
			return m, Left(Leave{Quit: true})
		case "ctrl+o":
			if m.cfg.PickFolder == nil || m.picking {
				return m, nil
			}
			m.picking = true
			return m, m.pickFolder()
		case "ctrl+g":
			if paths := m.scanPaths(); len(paths) > 0 {
				// a decision this consequential (re-reading every file) gets
				// exactly two keys: enter or esc
				m.ask = &Ask{
					Title:  "Read every file again?",
					Detail: "Slower. Use it if dates or places look wrong.",
					Action: "read again",
					Msg:    StartScanMsg{Paths: paths, Force: true},
				}
			}
			return m, nil
		case "ctrl+t":
			m.setMode((m.mode + 1) % FolderMode(len(modeNames)))
			return m, nil
		case "ctrl+r":
			if m.lib.Planned > 0 {
				a := DiscardPlanAsk(m.lib.Planned)
				m.ask = &a
			}
			return m, nil
		case "ctrl+x":
			if m.ti.Value() != "" {
				return m, nil // a path being typed: nothing listed is meant
			}
			return m, m.remove()
		case "up":
			switch {
			case m.suggCursor > -1: // walking the completion list
				m.suggCursor--
			case m.histIdx >= 0 || m.ti.Value() == "":
				m.walkHistory(1)
			}
			return m, nil
		case "down":
			switch {
			case m.histIdx >= 0:
				m.walkHistory(-1)
			case m.suggCursor < len(m.sugg)-1:
				m.suggCursor++
			}
			return m, nil
		case "tab":
			if len(m.sugg) > 0 {
				m.fill(max(m.suggCursor, 0))
			}
			return m, nil
		case "enter":
			// an arrowed-onto completion: pick it instead of adding the folder
			if m.suggCursor >= 0 && m.suggCursor < len(m.sugg) {
				m.fill(m.suggCursor)
				return m, nil
			}
			return m.enter()
		}
		// a drop arrives as a paste: onto an empty line it adds the folders at
		// once, anywhere else it is text for the line
		if msg.Paste && m.ti.Value() == "" {
			if cmd, added := m.addDropped(string(msg.Runes)); added {
				return m, cmd
			}
		}
	}

	var cmd tea.Cmd
	m.ti, cmd = m.ti.Update(msg)
	if _, isKey := msg.(tea.KeyMsg); isKey {
		m.refresh()
	}
	return m, cmd
}

// walkHistory steps like a shell history, 1 older and -1 newer: first the
// folders listed, newest first, selected in the list itself with the input
// left empty, then the ones scanned before, shown in the input. Past the
// newest the selection ends.
func (m *HomeModel) walkHistory(step int) {
	if m.histIdx < 0 {
		m.walk, m.walkFrom = m.walkSteps(), m.mode
	}
	m.sel = ""
	i := min(m.histIdx+step, len(m.walk)-1)
	if i < 0 {
		m.ti.SetValue("")
		m.setMode(m.walkFrom)
		m.refresh()
		return
	}
	if st := m.walk[i]; st.key != "" {
		m.sel, m.preview = st.key, m.entries[m.index(st.key)].mode
		m.ti.SetValue("")
	} else {
		m.setMode(m.walkFrom)
		m.ti.SetValue(m.paths.RelativeToHome(st.dir))
		m.ti.CursorEnd()
	}
	// no completions while walking: ↑/↓ stay the walk's
	m.sugg, m.suggCursor, m.histIdx = nil, -1, i
}

// selectedKey answers a key on a selected folder; done is false for a key
// meant for the input, which ends the selection.
func (m HomeModel) selectedKey(k tea.KeyMsg) (next HomeModel, cmd tea.Cmd, done bool) {
	switch k.String() {
	case "up":
		m.walkHistory(1)
	case "down":
		m.walkHistory(-1)
	case "ctrl+t":
		m.preview = (m.preview + 1) % FolderMode(len(modeNames))
	case "enter":
		cmd = m.saveSelected()
	case "ctrl+x":
		cmd = m.remove()
	case "esc":
		m.unselect()
	case "?":
		m.showKeys = true
	case "ctrl+c":
		cmd = Left(Leave{Quit: true})
	default:
		return m, nil, false
	}
	return m, cmd, true
}

// index is the place in the list of the entry keyed key, -1 for none.
func (m HomeModel) index(key string) int {
	return slices.IndexFunc(m.entries, func(e homeEntry) bool { return e.key == key })
}

// unselect puts the cursor back on the input, dropping any preview.
func (m *HomeModel) unselect() {
	m.sel = ""
	m.setMode(m.walkFrom)
	m.refresh()
}

// saveSelected saves the mode the selected folder shows, if it changed: an
// Add folder is listed here at once, a rule goes to the shell.
func (m *HomeModel) saveSelected() tea.Cmd {
	i, mode := m.index(m.sel), m.preview
	m.unselect()
	e := m.entries[i]
	if mode == e.mode {
		return nil
	}
	m.setEntryMode(i, mode)
	if mode == ModeCopyAsIs && !slices.Contains(m.copied, e.key) {
		m.copied = append(slices.Clone(m.copied), e.key)
	}
	return func() tea.Msg { return FolderRuleMsg{Dirs: []string{e.dir}, Mode: mode} }
}

// setEntryMode shows entry i in mode from the moment it is asked for, so
// nothing (ctrl+x on the input) takes a folder made a rule for one added here;
// the rules the shell sends back then settle it (a copy-as-is entry names its
// folder once saved). Add keeps it listed without a rule.
func (m *HomeModel) setEntryMode(i int, mode FolderMode) {
	m.entries = slices.Clone(m.entries)
	m.entries[i].mode, m.entries[i].sendTo = mode, ""
	if mode == ModeAdd {
		m.entries[i].added = true
	}
}

// walkSteps is the walk's stops: the entries, newest first, then the folders
// scanned before that aren't listed.
func (m HomeModel) walkSteps() []walkStep {
	steps := make([]walkStep, 0, len(m.entries)+len(m.cfg.History))
	for i := len(m.entries) - 1; i >= 0; i-- {
		steps = append(steps, walkStep{dir: m.entries[i].dir, key: m.entries[i].key})
	}
	for _, d := range m.cfg.History {
		if !slices.ContainsFunc(m.entries, func(e homeEntry) bool { return e.dir == d || e.key == path.ToSourcePath(d) }) {
			steps = append(steps, walkStep{dir: d})
		}
	}
	return steps
}

// setRules lists the saved rules: an entry takes its folder's rule where it
// stands, one whose rule is gone goes back to Add if it was added here (or
// off the list), and a rule not listed yet goes in before the folders added here.
func (m *HomeModel) setRules(rules []config.FolderRule) {
	byKey := make(map[string]config.FolderRule, len(rules))
	for _, r := range rules {
		byKey[r.Source] = r
	}
	entries := make([]homeEntry, 0, len(m.entries)+len(rules))
	for _, e := range m.entries {
		r, ruled := byKey[e.key]
		delete(byKey, e.key)
		switch {
		case ruled:
			e.mode, e.sendTo = ruleMode(r), r.SendTo
		case e.mode == ModeAdd:
		case !e.added:
			continue
		default:
			e.mode, e.sendTo = ModeAdd, ""
		}
		entries = append(entries, e)
	}
	// a rule not listed yet goes in before the first folder added here:
	// saved rules come first
	at := slices.IndexFunc(entries, func(e homeEntry) bool { return e.added })
	if at < 0 {
		at = len(entries)
	}
	var fresh []homeEntry
	for _, r := range rules {
		if _, unlisted := byKey[r.Source]; unlisted {
			fresh = append(fresh, homeEntry{dir: path.FromSourcePath(r.Source), key: r.Source, sendTo: r.SendTo, mode: ruleMode(r)})
		}
	}
	m.entries = slices.Insert(entries, at, fresh...)
	// a selection whose entry left the list ends, its preview with it
	if m.sel != "" && m.index(m.sel) < 0 {
		m.unselect()
	}
	// a walk keeps its place by folder; one whose stop left the list ends
	if m.histIdx >= 0 {
		at := m.walk[m.histIdx]
		m.walk = m.walkSteps()
		if m.histIdx = slices.Index(m.walk, at); m.histIdx < 0 {
			m.unselect()
		}
	}
}

// ruleMode is the mode a saved rule lists its folder in.
func ruleMode(r config.FolderRule) FolderMode {
	if r.SendTo == "" {
		return ModeIgnore
	}
	return ModeCopyAsIs
}

// keyOf is dir as rules store folders, so a folder is one entry however it was typed.
func (m HomeModel) keyOf(dir string) string {
	if real, err := m.paths.RealPath(dir); err == nil {
		dir = real
	}
	return path.ToSourcePath(dir)
}

// remove takes the selected entry off the list, a saved rule's dropped
// through the shell; with none selected, the last folder added here in Add
// mode, never a rule.
func (m *HomeModel) remove() tea.Cmd {
	i := m.index(m.sel)
	for j := len(m.entries) - 1; i < 0 && j >= 0; j-- {
		if e := m.entries[j]; e.added && e.mode == ModeAdd {
			i = j
		}
	}
	if i < 0 {
		return nil
	}
	e := m.entries[i]
	if m.sel != "" {
		m.unselect()
	}
	m.entries = slices.Delete(slices.Clone(m.entries), i, i+1)
	if e.mode == ModeAdd {
		return nil
	}
	return func() tea.Msg { return FolderRuleMsg{Dirs: []string{e.dir}, Mode: ModeAdd, Removed: true} }
}

// scanPaths is what enter on an empty line scans, in list order: the Add
// folders, and the folders made copy as is here.
func (m HomeModel) scanPaths() []string {
	var paths []string
	for _, e := range m.entries {
		if e.mode == ModeAdd || (e.mode == ModeCopyAsIs && slices.Contains(m.copied, e.key)) {
			paths = append(paths, e.dir)
		}
	}
	return paths
}

// Add lists folders as if typed in Add mode, for a run to fix and plan again.
func (m *HomeModel) Add(dirs ...string) {
	for _, d := range dirs {
		d = filepath.Clean(d)
		if key := m.keyOf(d); !slices.ContainsFunc(m.entries, func(e homeEntry) bool { return e.key == key }) {
			m.entries = append(slices.Clone(m.entries), homeEntry{dir: d, key: key, mode: ModeAdd, added: true})
		}
	}
}

// Folders is the folders listed to add.
func (m HomeModel) Folders() []string {
	var dirs []string
	for _, e := range m.entries {
		if e.mode == ModeAdd {
			dirs = append(dirs, e.dir)
		}
	}
	return dirs
}

// enter adds the typed folder to the list, or starts the scan when the input
// is empty and a folder is listed, or folder rules wait for one.
func (m HomeModel) enter() (tea.Model, tea.Cmd) {
	if strings.TrimSpace(m.ti.Value()) == "" {
		paths := m.scanPaths()
		if len(paths) == 0 && !m.lib.RulesWait {
			return m, m.show(fmt.Errorf("Add a folder"), "")
		}
		return m, func() tea.Msg { return StartScanMsg{Paths: paths} }
	}
	cmd, _ := m.addDropped(m.ti.Value())
	return m, cmd
}

// addDropped lists every folder in text (typed, pasted or dropped) in the
// current mode and clears the input; a folder already listed changes mode
// where it stands. One that can't be added stops it, stays in the input and
// is shown as the warning; added reports that text held a folder. The rules
// to make, change or drop go to the shell in one message, whose rules then
// list them (HomeRulesMsg); only an Add folder is listed here at once.
func (m *HomeModel) addDropped(text string) (cmd tea.Cmd, added bool) {
	dirs := m.paths.Dropped(text)
	var changed []string // the folders whose rule changes, saved together
	save := func() tea.Cmd {
		if len(changed) == 0 {
			return nil
		}
		msg := FolderRuleMsg{Dirs: changed, Mode: m.mode}
		return func() tea.Msg { return msg }
	}
	for _, dir := range dirs {
		shown := m.paths.RelativeToHome(dir)
		st, err := os.Stat(dir)
		switch {
		case err != nil:
			return tea.Batch(save(), m.show(fmt.Errorf("%s: no such folder", shown), "")), false
		case !st.IsDir():
			return tea.Batch(save(), m.show(fmt.Errorf("%s is not a folder", shown), "")), false
		}
		key := m.keyOf(dir)
		i := slices.IndexFunc(m.entries, func(e homeEntry) bool { return e.key == key })
		// refused here, while it is still in the input to change; a folder
		// listed already passed, and one ignored is never scanned
		if m.cfg.Check != nil && i < 0 && m.mode != ModeIgnore {
			if err := m.cfg.Check(dir); err != nil {
				return tea.Batch(save(), m.show(err, "")), false
			}
		}
		m.err = nil
		was := ModeAdd
		switch {
		case i >= 0:
			was = m.entries[i].mode
			m.setEntryMode(i, m.mode)
		case m.mode == ModeAdd:
			m.entries = append(slices.Clone(m.entries), homeEntry{dir: dir, key: key, added: true})
		}
		// scanned with the Add folders while it is copied as is
		if m.mode == ModeCopyAsIs && !slices.Contains(m.copied, key) {
			m.copied = append(slices.Clone(m.copied), key)
		}
		if m.mode != was {
			changed = append(changed, dir)
		}
		m.ti.SetValue("")
		m.refresh()
	}
	return save(), len(dirs) > 0
}

// show puts up a warning or a note (one replaces the other) for messageFor; one
// with a command to run stays until it is replaced.
func (m *HomeModel) show(err error, note string) tea.Cmd {
	m.err, m.note = err, note
	m.shown++
	if Hint(err) != "" {
		return nil
	}
	shown := m.shown
	return tea.Tick(messageFor, func(time.Time) tea.Msg { return messageExpiredMsg{shown} })
}

// fill writes the picked completion into the input with a trailing "/" (every
// suggestion is a directory) and refreshes the list below it.
func (m *HomeModel) fill(i int) {
	m.ti.SetValue(m.sugg[i] + "/")
	m.ti.CursorEnd()
	m.refresh()
}

func (m *HomeModel) refresh() {
	// typing ends a walk
	m.histIdx, m.walk = -1, nil
	m.suggCursor = -1
	m.sugg = nil
	if m.cfg.Suggest != nil {
		m.sugg = m.cfg.Suggest(m.ti.Value())
	}
}

func (m HomeModel) View() string {
	if m.ask != nil {
		return m.ask.View(m.w, m.h)
	}

	var b strings.Builder
	b.WriteString("\n")
	for _, l := range m.cfg.LastScan {
		b.WriteString(row(OK.Render("✓ ")+DimText.Render(l), "", m.w))
		b.WriteString("\n")
	}
	if len(m.cfg.LastScan) > 0 {
		b.WriteString("\n")
	}
	if lines := m.libraryLines(); len(lines) > 0 {
		for _, l := range lines {
			b.WriteString(row(l, "", m.w) + "\n")
		}
		b.WriteString("\n")
	}

	title := "Add photos from"
	if len(m.cfg.LastScan) > 0 {
		title = "Add more photos from"
	}
	b.WriteString(row(Text.Bold(true).Render(title), "", m.w))
	b.WriteString("\n\n")
	for _, e := range m.entries {
		b.WriteString(row(m.clickToLift(m.entryLine(e), e.key), "", m.w))
		b.WriteString("\n")
	}
	b.WriteString(m.inputView())

	view := Screen(b.String(), m.footer(), m.h)
	if m.showKeys {
		return KeyHelp(view, homeKeys, m.w, m.h)
	}
	return view
}

// entryLine is one listed folder in its mode's colour, with a word for the
// mode too, so it doesn't rest on colour alone. The selected one is marked
// and highlighted in the mode it shows, a preview included.
func (m HomeModel) entryLine(e homeEntry) string {
	mode := e.mode
	if e.key == m.sel {
		mode = m.preview
	}
	folder, cue := m.paths.RelativeToHome(e.dir), ""
	switch {
	case mode == e.mode && mode != ModeIgnore && m.cfg.Ignored != nil && m.cfg.Ignored(e.key):
		// inside an ignored folder: whatever its own mode, never scanned
		mode, cue = ModeIgnore, " ignored"
	case mode == ModeCopyAsIs && e.mode == ModeCopyAsIs && e.sendTo != "":
		cue = " → " + e.sendTo + "/"
	case mode == ModeIgnore:
		cue = " ignored"
	case mode == ModeAdd && e.mode == ModeAdd && m.cfg.CopiedTo != nil:
		// inside a copy-as-is folder, whose rule takes its files too
		if to := m.cfg.CopiedTo(e.key); to != "" {
			mode, cue = ModeCopyAsIs, " → "+to+"/"
		}
	}
	style := modeStyle(mode)
	if e.key == m.sel {
		return style.Bold(true).Render("❯ ") + style.Bold(true).Reverse(true).Render("✓ "+folder+cue)
	}
	line := style.Bold(true).Render("✓ ") + style.Render(folder)
	if cue != "" {
		line += FaintTxt.Render(cue)
	}
	return "  " + line
}

// clickToLift makes an entry's line select it on a click, as ↑/↓ would; not
// while a path is being typed.
func (m HomeModel) clickToLift(line, key string) string {
	walk, at := m.walk, m.histIdx
	if at < 0 && m.ti.Value() != "" {
		return line
	}
	if at < 0 {
		walk = m.walkSteps()
	}
	i := slices.IndexFunc(walk, func(s walkStep) bool { return s.key == key })
	if i < 0 || m.sel == key {
		return line
	}
	key, n := "up", i-at
	if n < 0 {
		key, n = "down", -n
	}
	return Clickable(line, slices.Repeat([]string{key}, n)...)
}

// inputView is the folder input and the completions under it; with a folder
// selected it is an empty row, so one cursor shows.
func (m HomeModel) inputView() string {
	if m.sel != "" {
		return "\n"
	}
	var b strings.Builder
	b.WriteString(m.ti.View())
	b.WriteString("\n")

	start, end := suggWindow(len(m.sugg), m.suggCursor, maxHomeSuggestions)
	if start > 0 {
		b.WriteString(row("    "+FaintTxt.Render(fmt.Sprintf("↑ %d more", start)), "", m.w) + "\n")
	}
	for i := start; i < end; i++ {
		var line string
		switch {
		case i == m.suggCursor:
			line = "   " + Pill(m.sugg[i]) + FaintTxt.Render("  ⏎ pick")
		case i == 0 && m.suggCursor < 0:
			line = "    " + FaintTxt.Render("· ") + DimText.Render(m.sugg[i]) + FaintTxt.Render("  ⇥ tab")
		default:
			line = "    " + FaintTxt.Render("· ") + DimText.Render(m.sugg[i])
		}
		b.WriteString(row(Clickable(line, append(MoveKeys(m.suggCursor, i), "enter")...), "", m.w) + "\n")
	}
	if rest := len(m.sugg) - end; rest > 0 {
		b.WriteString(row("    "+FaintTxt.Render(fmt.Sprintf("↓ %d more", rest)), "", m.w) + "\n")
	}
	return b.String()
}

// libraryLines is where the library's files stand: planned (and edited in
// Organise) but not copied, and copied in. Empty for an empty library.
func (m HomeModel) libraryLines() []string {
	if m.lib.Planned == 0 && m.lib.Placed == 0 && !m.lib.RulesWait {
		return nil
	}
	planned := "nothing"
	if m.lib.Planned > 0 {
		planned = human.Plural(m.lib.Planned-m.lib.Sidecars, "file", "files")
		if m.lib.Sidecars > 0 {
			planned += ", +" + human.Plural(m.lib.Sidecars, "edit file", "edit files")
		}
		if m.lib.Edits > 0 {
			planned += ", " + human.Plural(m.lib.Edits, "edit", "edits") + " from Organise"
		}
	}
	if m.lib.RulesWait {
		planned += " (scan first: not sorted by the folder rules yet)"
	}
	return []string{
		DimText.Render("To copy          ") + Text.Render(planned),
		DimText.Render("In the library   ") + Text.Render(human.Plural(m.lib.Placed, "file", "files")),
	}
}

func (m HomeModel) footer() string {
	var b strings.Builder
	if m.note != "" {
		b.WriteString(errorLines(OK.Render("✓ ")+DimText.Render(m.note), m.w)) // wrapped: a library's name ends it
		b.WriteString("\n")
	}
	if m.err != nil {
		b.WriteString(errorLines(Attn.Render("⚠ "+ErrorText(m.err)), m.w))
		b.WriteString("\n")
	}
	var hints []string
	if m.sel != "" {
		b.WriteString(Footer(strings.Join(m.selectedHints(), "   "), m.w))
		return b.String()
	}
	if len(m.sugg) > 0 {
		hints = append(hints, KeyHint("tab", "complete"))
	}
	// enter scans once folders are listed and the line is empty, else adds in
	// the mode shown
	if (len(m.scanPaths()) > 0 || m.lib.RulesWait) && m.ti.Value() == "" {
		hints = append(hints, KeyHint("enter", "scan"))
	} else {
		hints = append(hints, KeyHint("enter", modeNames[m.mode]))
	}
	hints = append(hints, KeyHint("ctrl+t", modeNames[(m.mode+1)%FolderMode(len(modeNames))]))
	if m.cfg.PickFolder != nil && !m.picking {
		hints = append(hints, KeyHint("ctrl+o", "choose a folder"))
	}
	if len(m.entries)+len(m.cfg.History) > 0 && (m.histIdx >= 0 || m.ti.Value() == "") {
		walk := "recent folders"
		if len(m.entries) > 0 {
			walk = "select a folder"
		}
		hints = append(hints, KeyHint("↑↓", walk))
	}
	hints = append(hints, MoreKeys())
	b.WriteString(Footer(strings.Join(hints, "   "), m.w))
	return b.String()
}

// selectedHints is the footer on a selected folder: enter saves a preview,
// ctrl+t names the mode it previews next, ctrl+x what removing it undoes.
func (m HomeModel) selectedHints() []string {
	var hints []string
	e := m.entries[m.index(m.sel)]
	if m.preview != e.mode {
		hints = append(hints, KeyHint("enter", "save"))
	}
	hints = append(hints,
		KeyHint("ctrl+t", modeNames[(m.preview+1)%FolderMode(len(modeNames))]),
		KeyHint("ctrl+x", removeWords[e.mode]),
	)
	if m.preview == e.mode {
		hints = append(hints, KeyHint("↑↓", "select a folder"))
	}
	return append(hints, KeyHint("esc", "cancel"), MoreKeys())
}

// removeWords is what ctrl+x does to a selected folder, by its mode.
var removeWords = [...]string{ModeAdd: "remove", ModeCopyAsIs: "stop copying as is", ModeIgnore: "stop ignoring"}
