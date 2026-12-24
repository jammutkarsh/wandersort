package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/core/vfs"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/spf13/cobra"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/core/library"
	"github.com/jammutkarsh/wandersort/pkg/core/workflow"
	"github.com/jammutkarsh/wandersort/pkg/explain"
	"github.com/jammutkarsh/wandersort/pkg/human"
	"github.com/jammutkarsh/wandersort/pkg/install"
	"github.com/jammutkarsh/wandersort/pkg/location"
	"github.com/jammutkarsh/wandersort/pkg/logger"
	"github.com/jammutkarsh/wandersort/pkg/path"
	"github.com/jammutkarsh/wandersort/pkg/tui"
)

// The shell's tabs, one per verb. Add holds the folder input before and after
// a run.
const (
	tabScan = iota
	tabReview
	tabCopy
	tabSettings
	numTabs
)

var tabNames = [numTabs]string{"Add", "Organise", "Copy", "Settings"}

// shellStart is which tab a session opens on, and with what. Every
// full-screen command is the same shell opened on its own tab.
type shellStart struct {
	paths []string // tabScan: scan these immediately instead of asking
	tab   int
	force bool // tabScan: re-read every file from disk (--force)
}

// escWindow is how long after an esc a second one still means quit.
const escWindow = 2 * time.Second

// noticeExpiredMsg ends the tab-bar notice numbered seq, if it is still up.
type noticeExpiredMsg struct{ seq int }

// openSettingsMsg opens the settings tab. A message because Init runs on a
// copy of the model; container changes must go through Update.
type openSettingsMsg struct{}

// msgCmd delivers an already-built message on the next Update tick.
func msgCmd(msg tea.Msg) tea.Cmd { return func() tea.Msg { return msg } }

// shellModel is the routing container behind every full-screen command: a tab
// bar plus one live screen per tab, all kept alive so a scan keeps receiving
// events while another tab is open.
type shellModel struct {
	screens [numTabs]tui.Tab
	ctx     context.Context

	// gate is the getting-ready screen, shown alone until both dependencies
	// are installed; nil after
	gate    tui.Tab
	depsErr error // why the dependencies gave up; the session's exit error

	a        *app
	stopCopy context.CancelFunc // ends the Copy tab's context once a fresh one replaces it

	// pendingScan is a scan refused for overlapping the library; a switch to
	// another library runs it
	pendingScan *tui.StartScanMsg

	libraryBefore string // the library folder the settings tab opened on

	start shellStart

	// lib is the library's state, refreshed where it can change, never per frame
	lib library.State

	tab  int
	w, h int

	opening bool // a review is being built off the UI goroutine
	// scanPlan is Work.Plan when the scan screen started; its prefetched
	// review is stale once a re-plan moves Plan on
	scanPlan uint64

	// notice replaces the library name in the tab bar for escWindow; escArmed
	// is the same window, in which a second esc quits
	notice    string
	noticeSeq int
	escArmed  bool
}

// scanReadyMsg reports whether the library opened for a scan.
type scanReadyMsg struct {
	err   error
	paths []string
	force bool
}

// reviewOpenMsg carries the review screen built for [ctrl+r] on the home
// screen (an existing proposal, no scan this session).
type reviewOpenMsg struct {
	model tui.Tab
	err   error
	plan  uint64 // Work.Plan when the build was asked for
}

// depLabels names each dependency on screen.
var depLabels = map[string]string{
	install.PhaseExiftool: "exiftool",
	install.PhaseLocation: "locationDB",
}

// failedDeps is why each dependency in err failed, by phase.
func failedDeps(err error) map[string]string {
	out := map[string]string{}
	for _, de := range install.Failed(err) {
		out[de.Phase] = de.Reason()
	}
	return out
}

// depsDoneMsg reports the dependency install ending, either way.
type depsDoneMsg struct{ err error }

// runShell is the one full-screen program hosting scan, settings and review.
// start says which tab it opens on.
func (a *app) runShell(start shellStart) error {
	ctx, cancel := context.WithCancel(context.Background())
	events := make(chan logger.Event, 4096)
	// the shell runs on its own session, whose log also reaches the screen;
	// the run's session has opened nothing, so nothing is left behind in it
	shell := *a
	shell.Session = library.New(a.Configuration(), logger.NewTUI(a.LogFile(), func(e logger.Event) { events <- e }), a.LogFile())
	a = &shell
	// on the way out: stop the screens, then the library's work, then close
	defer func() {
		cancel()
		a.closeDBs()
	}()

	gate := tui.NewReadyModel(
		tui.ReadyItem{Phase: install.PhaseExiftool, Label: depLabels[install.PhaseExiftool]},
		tui.ReadyItem{Phase: install.PhaseLocation, Label: depLabels[install.PhaseLocation]},
	)
	m := shellModel{a: a, ctx: ctx, start: start, gate: gate}
	m.screens[tabScan] = a.newHomeScreen(ctx, nil)
	m.lib = a.State(ctx)

	// mouse clicks pick a tab; the wheel scrolls like the arrows
	prog := tea.NewProgram(m, tea.WithAltScreen(), tea.WithOutput(os.Stderr), tea.WithReportFocus(), tea.WithMouseCellMotion())
	// started once for the whole session; nothing else shows until it is done
	a.Deps = a.newDeps(
		func(p install.Progress) {
			prog.Send(tui.InstallProgressMsg{Phase: p.Phase, Done: p.Done, Total: p.Total, Ready: p.Ready})
		},
		func(ctx context.Context, next int, err error) error {
			a.Log().Warn("Download failed, asking for a better network", "try", next-1, "error", err)
			retry := make(chan struct{})
			prog.Send(tui.RetryMsg{Failed: failedDeps(err), Next: next, Tries: install.MaxTries, Wait: install.RetryDelay, Go: retry})
			select {
			case <-retry:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	)
	a.Deps.Start(ctx)
	// both goroutines end with the session context; shutdown waits for them
	if done, ok := a.Work.Start(); ok {
		go func() {
			defer done()
			err := waitForDeps(ctx, a.Deps)
			if !errors.Is(err, context.Canceled) {
				prog.Send(depsDoneMsg{err: err})
			}
		}()
	}
	if done, ok := a.Work.Start(); ok {
		go func() {
			defer done()
			for {
				select {
				case e := <-events:
					prog.Send(tui.LogEventMsg{Event: e})
				case <-ctx.Done():
					return
				}
			}
		}()
	}

	final, err := prog.Run()
	if err != nil {
		return err
	}
	if sm, ok := final.(shellModel); ok {
		return sm.exitStatus()
	}
	return nil
}

// exitStatus is how the session ended: only a setup that gave up is a failure;
// a quit the user asked for, mid scan or not, is not.
func (m shellModel) exitStatus() error { return m.depsErr }

// Init shows the getting-ready screen; the tabs start once it lifts.
func (m shellModel) Init() tea.Cmd { return m.gate.Init() }

// updateGate routes everything to the getting-ready screen until the dependencies are in.
func (m shellModel) updateGate(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		next, cmd := m.gate.Update(tea.WindowSizeMsg{Width: tui.Inner(msg.Width), Height: msg.Height})
		m.gate = next.(tui.Tab)
		return m, cmd
	case depsDoneMsg:
		if msg.err == nil {
			m.gate = nil
			cmds := []tea.Cmd{m.place(tabScan, m.screens[tabScan]), m.startCmd()}
			// the last run's library opens straight away, so nothing asks for it
			if m.a.DB() == nil && m.a.LibraryExists() {
				if err := m.a.Open(m.ctx); err != nil {
					cmds = append(cmds, m.forward(tabScan, tui.HomeErrMsg{Err: err}))
				}
				cmds = append(cmds, m.refresh())
			}
			return m, tea.Batch(cmds...)
		}
		m.depsErr = msg.err
		next, cmd := m.gate.Update(tui.DepsFailedMsg{Failed: failedDeps(msg.err), Tries: install.MaxTries})
		m.gate = next.(tui.Tab)
		return m, cmd
	case tea.MouseMsg:
		var cmds []tea.Cmd
		for _, key := range clickedKeys(m.View(), msg, m.h) {
			var cmd tea.Cmd
			m, cmd = m.pressGateKey(key)
			cmds = append(cmds, cmd)
		}
		return m, tea.Batch(cmds...)
	case tui.Leave:
		if m.depsErr == nil {
			m.depsErr = errors.New("quit before setup finished")
		}
		return m, tea.Quit
	}
	next, cmd := m.gate.Update(msg)
	m.gate = next.(tui.Tab)
	return m, cmd
}

// pressGateKey sends one clicked key to the getting-ready screen.
func (m shellModel) pressGateKey(key string) (shellModel, tea.Cmd) {
	next, cmd := m.updateGate(tui.KeyMsgFor(key))
	return next.(shellModel), cmd
}

// startCmd asks for the starting tab by message.
func (m shellModel) startCmd() tea.Cmd {
	// Init runs on a copy of the model, so a screen placed there would be lost
	switch {
	case len(m.start.paths) > 0:
		// `wandersort add -p …`: paths already given, start the run
		return msgCmd(tui.StartScanMsg{Paths: m.start.paths, Force: m.start.force})
	case m.start.tab == tabSettings:
		return msgCmd(openSettingsMsg{})
	case m.start.tab == tabReview:
		return msgCmd(tui.OpenReviewMsg{})
	case m.start.tab == tabCopy:
		return msgCmd(tui.OpenCopyMsg{})
	}
	return nil
}

func (m shellModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	// The renderer rewrites only the lines it thinks changed, so a row the
	// terminal dropped while hidden (another tab in front) stays blank. Coming
	// back repaints everything at the size the window has now.
	if _, ok := msg.(tea.FocusMsg); ok {
		return m, tea.Batch(tea.ClearScreen, tea.WindowSize())
	}
	if m.gate != nil {
		return m.updateGate(msg)
	}
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		// The container owns the tab-bar line and the gutters; every screen
		// lays out below and between them.
		return m, m.broadcast(tea.WindowSizeMsg{Width: tui.Inner(msg.Width), Height: msg.Height - 1})

	case tea.KeyMsg:
		return m.handleKey(msg)

	case tea.MouseMsg:
		return m.handleMouse(msg)

	case tui.SwitchMsg:
		return m.handleSwitch(msg)

	case tui.Leave:
		return m.handleLeave(msg)

	case tui.StartScanMsg:
		if m.replanning() {
			return m, msgCmd(scanReadyMsg{err: library.ErrReplanning})
		}
		// a folder overlapping the library is refused before the scan screen
		// replaces the folder list, so the list stays to fix; switching to
		// another library in Settings runs the scan there
		m.pendingScan = nil
		if _, err := workflow.CheckRoots(path.New(), m.a.OutputDir(), m.a.Settings(), msg.Paths); err != nil {
			if errors.Is(err, workflow.ErrOverlapsLibrary) {
				m.pendingScan = &msg
				err = fmt.Errorf("%w, or another library in Settings", err)
			}
			return m, msgCmd(scanReadyMsg{err: err})
		}
		if m.lib.RulesWait && m.lib.Edits > 0 && !msg.OverEdits {
			// the rule was saved unasked, its edits kept: this is what drops them
			msg.OverEdits = true
			m.tab = tabScan // asked where its folders are
			return m, m.forward(tabScan, startOver(msg))
		}
		// opened here, before the scan screen: opening is quick (the lock never
		// waits), and after the check, so a refused scan makes no library
		if err := m.a.Open(m.ctx); err != nil {
			return m, msgCmd(scanReadyMsg{err: err})
		}
		return m, msgCmd(scanReadyMsg{paths: msg.Paths, force: msg.Force})

	case noticeExpiredMsg:
		if msg.seq == m.noticeSeq {
			m.notice, m.escArmed = "", false
		}
		return m, nil

	case tui.NothingNewMsg:
		rules := m.refresh()
		return m, tea.Batch(rules, m.homeAgain(msg.Text))

	case tui.OpenReviewMsg:
		if m.copyRunning() {
			return m, m.setNotice("a copy is running — Organise opens when it's done")
		}
		if m.reviewReady() {
			m.tab = tabReview
			return m, nil
		}
		return m, m.openReview()

	case openSettingsMsg:
		return m, m.openSettings()

	case tui.OpenCopyMsg:
		return m, m.openCopy()

	case tui.FolderRuleMsg:
		return m, m.saveFolderRule(msg)

	case ruleCheckedMsg:
		return m, m.ruleChecked(msg)

	case rulesHereMsg:
		if !slices.Equal(msg.all, m.a.shownSettings().FolderRules) || msg.seq < m.a.rulesShown {
			return m, nil // read for rules since changed, or before a look already shown
		}
		m.a.rulesHere, m.a.rulesShown = msg.here, msg.seq
		return m, m.forward(tabScan, tui.HomeRulesMsg{Rules: msg.here})

	case tui.SettingsSavedMsg:
		if dir := m.a.OutputDir(); dir != m.libraryBefore {
			// another library: screens built over the old one are stale, and
			// its plan is already its own
			m.libraryBefore = dir
			m.screens[tabReview] = nil
			m.screens[tabCopy] = nil
			// the Add tab's last results were the old library's; the folders listed stay
			var listed []string
			if h, ok := m.screens[tabScan].(tui.HomeModel); ok {
				listed = h.Folders()
			}
			m.a.rulesHere = nil // the old library's
			home := m.a.newHomeScreen(m.ctx, nil)
			home.Add(listed...)
			placed := m.place(tabScan, home)
			rules := m.refresh()
			note := m.forward(tabScan, tui.HomeNoteMsg{Text: "Now using the library " + path.New().Friendly(dir)})
			if retry := m.pendingScan; retry != nil {
				m.pendingScan = nil
				return m, tea.Batch(placed, rules, note, msgCmd(*retry))
			}
			return m, tea.Batch(placed, rules, note)
		}
		// a row of the settings list saved: re-plan if it changed anything
		return m, m.settingsSaved("Settings saved.")

	case tui.CopyFinishedMsg:
		// files moved into the library: the counts changed and a kept review
		// would show folders that are now placed
		rules := m.refresh()
		if m.tab != tabReview {
			m.screens[tabReview] = nil
		}
		return m, rules

	case scanReadyMsg:
		if msg.err != nil {
			m.tab = tabScan // a retry from Settings fails where its folders are
			return m, m.forward(tabScan, tui.HomeErrMsg{Err: msg.err})
		}
		// the new scan re-proposes everything, so a prefetched review is stale
		m.screens[tabReview] = nil
		// the scan this starts moves Plan on once (StartJob); its own review
		// is built over that plan
		m.scanPlan = m.a.Work.Plan() + 1
		rules := m.refresh() // the library is open now, so the counts are real
		m.tab = tabScan
		screen := m.a.newScanScreen(m.ctx, msg.paths, msg.force)
		return m, tea.Batch(rules, m.place(tabScan, screen))

	case tui.DiscardPlanMsg:
		a, ctx := m.a, m.ctx
		return m, func() tea.Msg {
			n, err := a.Discard(ctx)
			if err != nil {
				return libraryEmptiedMsg{err: fmt.Errorf("discard the current plan: %w", err)}
			}
			return libraryEmptiedMsg{note: "Started over: " + human.Plural(n, "file", "files") + " taken off the list."}
		}

	case libraryEmptiedMsg:
		if msg.err != nil {
			m.tab = tabScan
			return m, m.forward(tabScan, tui.HomeErrMsg{Err: msg.err})
		}
		// the plan is gone: a kept review shows it, and the finished scan's
		// summary counts it
		m.screens[tabReview] = nil
		rules := m.refresh()
		m.tab = tabScan
		cmd := m.place(tabScan, m.a.newHomeScreen(m.ctx, nil))
		m.forward(tabScan, homeMsg(m.lib))
		return m, tea.Batch(cmd, rules, m.forward(tabScan, tui.HomeNoteMsg{Text: msg.note}))

	case settingsSave: // yes to the question askOverEdits put up
		if m.replanning() { // another save started since: its state stays its own
			if msg.tab == tabSettings {
				return m, m.forward(tabSettings, tui.SettingsFailedMsg{Err: library.ErrReplanning})
			}
			return m, m.forward(tabScan, tui.HomeErrMsg{Err: library.ErrReplanning})
		}
		cmd := m.startSave(msg)
		if msg.tab == tabSettings {
			cmd = tea.Batch(cmd, m.forward(tabSettings, tui.SettingsSavedMsg{}))
		}
		return m, cmd

	case replanDoneMsg:
		m.a.settingsToSave, m.a.saveEdit = nil, nil // landed or not, the library's own settings are the ones to show
		rules := m.refresh()                        // the plan was just rewritten
		if msg.err == nil {
			if m.lib.RulesWait && !m.copyRunning() {
				m.screens[tabCopy] = nil // its numbers are of a copy refused now
			}
			return m, rules
		}
		if errors.Is(msg.err, library.ErrDiscardsEdits) {
			return m, tea.Batch(rules, m.askOverEdits(msg.save))
		}
		unsaved := errors.New("settings not saved, the old ones still apply: " + explain.Error(msg.err))
		cmd := tea.Batch(rules, m.forward(tabScan, tui.HomeErrMsg{Err: unsaved}))
		if m.screens[tabSettings] != nil {
			// its list still shows what failed to save
			if screen, err := m.a.newSettingsScreen(m.ctx); err == nil {
				cmd = tea.Batch(cmd, m.place(tabSettings, screen), m.forward(tabSettings, tui.SettingsFailedMsg{Err: unsaved}))
			}
		}
		return m, cmd

	case reviewOpenMsg:
		m.opening = false
		if msg.plan != m.a.Work.Plan() || m.replanning() {
			return m, nil // built over the plan a re-plan replaced
		}
		if errors.Is(msg.err, vfs.ErrNothingNew) {
			return m, m.forward(tabScan, tui.HomeNoteMsg{Text: explain.Error(msg.err)})
		}
		if msg.err != nil {
			rules := m.refresh() // a library that refused to open shuts Organise
			return m, tea.Batch(rules, m.forward(tabScan, tui.HomeErrMsg{Err: msg.err}))
		}
		m.tab = tabReview
		return m, m.place(tabReview, msg.model)
	}

	// Everything else (log events, install progress, ticks) goes to every live
	// screen. Bubbles ticks carry their own model ID, so foreign ones are
	// dropped.
	return m, m.broadcast(msg)
}

func (m shellModel) handleKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	if k.String() == "shift+tab" {
		// shift+tab is where "where can I go?" is asked, so refresh here
		rules := m.refresh()
		next := m.nextTab()
		if next == tabReview && m.screens[tabReview] == nil {
			// nothing prefetched: build it from disk; the tab switches when
			// the screen lands, so there is no blank frame
			return m, tea.Batch(rules, m.openReview())
		}
		m.tab = next
		switch {
		case m.tab == tabSettings && m.screens[tabSettings] == nil:
			return m, tea.Batch(rules, m.openSettings())
		case m.tab == tabCopy && !m.copyRunning():
			return m, tea.Batch(rules, m.openCopy()) // fresh numbers every visit
		case m.tab == tabScan:
			return m, tea.Batch(rules, m.scanTabHome())
		}
		return m, rules
	}

	if k.String() != "esc" {
		m.notice, m.escArmed = "", false
	}
	// esc esc quits when nothing is running; the first esc still reaches the
	// screen, so it keeps its own meaning (on a running scan or copy: stop)
	if k.String() == "esc" {
		if n, ok := m.screens[m.tab].(tui.Nester); ok && n.Nested() {
			m.escArmed = false // esc closes the sub-menu; it is not a step towards quitting
			return m, m.forward(m.tab, k)
		}
		if m.scanRunning() || m.copyRunning() {
			m.escArmed = false
			return m, tea.Batch(m.forward(m.tab, k), m.setNotice("busy — esc stops it on its own tab"))
		}
		if !m.escArmed {
			m.escArmed = true
			notice := "esc again to quit"
			if m.replanning() {
				notice = "esc again to quit — stops the re-plan, the settings stay as they were"
			}
			return m, tea.Batch(m.forward(m.tab, k), m.setNotice(notice))
		}
		return m, tea.Quit
	}

	// ctrl+c goes to a running scan first (warn once, then cancel). Other
	// screens answer it with a tui.Leave, handled below.
	if k.String() == "ctrl+c" {
		switch {
		case m.scanRunning():
			m.tab = tabScan
		case m.copyRunning():
			m.tab = tabCopy
		}
	}
	return m, m.forward(m.tab, k)
}

// handleMouse opens a clicked tab, presses the keys of a clicked hint or
// choice, and turns the wheel into ↑/↓ for the screen.
func (m shellModel) handleMouse(e tea.MouseMsg) (tea.Model, tea.Cmd) {
	switch {
	case e.Button == tea.MouseButtonWheelUp:
		return m.handleKey(tea.KeyMsg{Type: tea.KeyUp})
	case e.Button == tea.MouseButtonWheelDown:
		return m.handleKey(tea.KeyMsg{Type: tea.KeyDown})
	case e.Action != tea.MouseActionRelease || e.Button != tea.MouseButtonLeft:
		return m, nil
	case e.Y != 0:
		var cmds []tea.Cmd
		var model tea.Model = m
		for _, key := range clickedKeys(m.View(), e, m.h) {
			var cmd tea.Cmd
			model, cmd = model.(shellModel).handleKey(tui.KeyMsgFor(key))
			cmds = append(cmds, cmd)
		}
		return model, tea.Batch(cmds...)
	}
	t, ok := m.tabAt(e.X - tui.Gutter)
	if !ok || t == m.tab {
		return m, nil
	}
	// shift+tab from the tab before it lands on it, if it can be used now
	before := m
	before.tab = (t + numTabs - 1) % numTabs
	if before.nextTab() != t {
		return m, nil
	}
	return before.handleKey(tea.KeyMsg{Type: tea.KeyShiftTab})
}

// clickedKeys is the keys of the hint or choice drawn under a left click on
// view. A view taller than the terminal shows its bottom rows.
func clickedKeys(view string, e tea.MouseMsg, height int) []string {
	if e.Action != tea.MouseActionRelease || e.Button != tea.MouseButtonLeft {
		return nil
	}
	shown := max(strings.Count(view, "\n")+1-height, 0)
	if height <= 0 {
		shown = 0
	}
	target, ok := tui.ClickAt(tui.ClickTargets(view), e.Y+shown, e.X)
	if !ok {
		return nil
	}
	return target.Keys
}

// tabAt is the tab drawn at column x of the top line.
func (m shellModel) tabAt(x int) (int, bool) {
	at := lipgloss.Width(tui.Brand())
	for i, part := range m.tabParts() {
		at += 2 // the join
		w := lipgloss.Width(part)
		if x >= at && x < at+w {
			return i, true
		}
		at += w
	}
	return 0, false
}

// setNotice shows text in the tab bar and starts the window a second esc counts in.
func (m *shellModel) setNotice(text string) tea.Cmd {
	m.notice = text
	m.noticeSeq++
	seq := m.noticeSeq
	return tea.Tick(escWindow, func(time.Time) tea.Msg { return noticeExpiredMsg{seq} })
}

// handleLeave acts on a screen handing back. Screens never call tea.Quit: the
// container owns the program, and quitting would kill the other tabs.
func (m shellModel) handleLeave(l tui.Leave) (tea.Model, tea.Cmd) {
	// Quit first: a scan can hand back asynchronously from a tab the user
	// isn't on, so this must not be read as the current tab finishing.
	if l.Quit {
		return m, tea.Quit // a re-plan cut short leaves the old settings and plan
	}

	var cmd tea.Cmd
	note := ""
	switch m.tab {
	case tabSettings:
		// The wizard is the only hand-back carrying an answer.
		m.screens[tabSettings] = nil
		switch {
		case l.Err != nil:
			cmd = m.forward(tabScan, tui.HomeErrMsg{Err: l.Err})
		case !l.Aborted:
			cmd = m.settingsSaved("Settings saved.")
		}
	case tabReview:
		// review edits live in the draft; the home screen says where they go
		// next, but only if there are any
		cmd = m.refresh()
		if m.lib.HasEdits() {
			note = "Your edits are saved. Copy uses them; adding more folders starts them over."
			m.a.Log().Info(note, logger.UserKey, true)
		}
		m.screens[tabReview] = nil
	case tabCopy:
		m.screens[tabCopy] = nil
		cmd = m.refresh()
	}

	// Not a quit: the session goes on. A settled plan or a saved setting
	// means "what next?", which is the scan tab's question.
	if m.tab == tabSettings && m.reviewReady() {
		m.tab = tabReview
		return m, cmd
	}
	m.tab = tabScan
	return m, tea.Batch(cmd, m.homeAgain(note))
}

// settingsSaved saves what a settings form or the Add tab handed over, with
// receipt for the Add tab: a changed setting re-plans the library at once
// (ignored folders alone are only written) and drops any stashed review
// screen, built over the plan before the save. Neither is reachable during a
// scan, so no workflow is retargeted.
func (m *shellModel) settingsSaved(receipt string) tea.Cmd {
	s := m.a.settingsToSave
	if s == nil || (m.a.DB() != nil && s.Equal(m.a.Settings())) {
		m.a.settingsToSave = nil
		return m.forward(tabScan, tui.HomeNoteMsg{Text: receipt}) // a visit that changed nothing throws no plan away
	}
	return m.startSave(settingsSave{shown: *s, edit: m.a.saveEdit, dir: m.a.saveDir, receipt: receipt, tab: tabSettings})
}

// settingsSave is a settings change handed over: edit, made on the settings of
// the library in dir as they are when it lands (Session.UpdateSettings).
type settingsSave struct {
	shown   config.Settings // what the screens show meanwhile
	edit    func(*config.Settings) error
	dir     string
	receipt string // what the Add tab says as it saves
	tab     int    // where the question about Organise edits goes
	// overEdits is the user's yes to losing the Organise edits
	overEdits bool
}

// startSave saves s off the UI goroutine: shown and counted as saved from now,
// so nothing else saves meanwhile. Only the folder input shows the receipt, so
// it is lost if a finished scan screen still holds the tab.
func (m *shellModel) startSave(s settingsSave) tea.Cmd {
	m.a.settingsToSave, m.a.saveEdit, m.a.saveDir = &s.shown, s.edit, s.dir
	m.screens[tabReview] = nil
	rules := m.refresh()
	receipt := s.receipt
	if s.overEdits && m.lib.HasEdits() {
		receipt += " Your Organise edits were for the old folders, so they start over."
	}
	a, ctx := m.a, m.ctx
	return tea.Batch(rules, m.forward(tabScan, tui.HomeNoteMsg{Text: receipt}), func() tea.Msg {
		err := a.UpdateSettings(ctx, s.dir, s.edit, s.overEdits)
		if err != nil && !errors.Is(err, library.ErrDiscardsEdits) {
			// logged as well as shown: the library keeps the settings its plan was built from
			a.Log().Warn("Settings not saved; the library keeps its old settings and plan. Save them again.",
				logger.UserKey, true, "error", err)
		}
		return replanDoneMsg{save: s, err: err}
	})
}

// askOverEdits asks, on the tab s came from, before saving s over the Organise
// edits it was refused for; yes sends it back to save.
func (m *shellModel) askOverEdits(s settingsSave) tea.Cmd {
	s.overEdits = true
	var open tea.Cmd
	if s.tab == tabSettings && m.screens[s.tab] == nil {
		open = m.openSettings() // left while the save ran
	}
	m.tab = s.tab
	return tea.Batch(open,
		m.forward(tabScan, tui.HomeNoteMsg{}), // its receipt: nothing was saved
		m.forward(s.tab, startOver(s)))
}

// startOver asks before yes drops the Organise edits.
func startOver(yes tea.Msg) tui.AskMsg {
	return tui.AskMsg{Ask: tui.Ask{
		Title:  "Start your Organise edits over?",
		Detail: "This sorts the files not copied yet again, so the edits made in Organise are lost.",
		Action: "go ahead",
		Msg:    yes,
	}}
}

// saveFolderRule works out the folder rules the Add tab asked for off the UI
// goroutine (the rule funcs look at folders on disk, and a network share can
// hang), counting as a save from now so nothing else saves meanwhile, then
// hands it to ruleChecked.
func (m *shellModel) saveFolderRule(msg tui.FolderRuleMsg) tea.Cmd {
	if m.replanning() {
		m.nothingSaved()
		return m.forward(tabScan, tui.HomeErrMsg{Err: library.ErrReplanning})
	}
	before := m.a.Settings()
	m.a.settingsToSave = &before // in flight: shown as it was until the rules are known
	paths, ctx := path.New(), m.ctx
	ruleEdit := m.a.ruleEdit
	if ruleEdit == nil {
		ruleEdit = folderRuleEdit
	}
	return func() tea.Msg {
		// each folder once ('a' and 'a/' alike); one core refuses, or whose
		// drive doesn't answer, is named, the rest saved. Every look at disk
		// is bounded: a hung share never leaves the change in flight.
		var refused []string
		seen := map[string]bool{}
		dirs := msg.Dirs
		msg.Dirs = nil
		for _, dir := range dirs {
			var key string
			err := config.WithinBudget(ctx, func() error {
				key = path.ToSourcePath(filepath.Clean(dir))
				if source, err := config.FolderSource(paths, dir); err == nil {
					key = source
				}
				probe := before
				return ruleEdit(paths, tui.FolderRuleMsg{Dirs: []string{dir}, Mode: msg.Mode})(&probe)
			})
			switch {
			case errors.Is(err, config.ErrNoAnswer):
				refused = append(refused, paths.RelativeToHome(filepath.Clean(dir))+" didn't answer; its drive may be hung or unplugged.")
				continue
			case seen[key]:
				continue
			}
			seen[key] = true
			if err != nil {
				refused = append(refused, explain.Error(err)+".")
				continue
			}
			msg.Dirs = append(msg.Dirs, dir)
		}
		if len(msg.Dirs) == 0 {
			return ruleCheckedMsg{err: errors.New(strings.Join(refused, " "))}
		}
		edit := ruleEdit(paths, msg)
		var after config.Settings
		var receipt string
		if err := config.WithinBudget(ctx, func() error {
			after = before
			if err := edit(&after); err != nil {
				return err
			}
			receipt = strings.Join(append([]string{ruleReceipt(paths, before, after, msg)}, refused...), " ")
			return nil
		}); err != nil {
			return ruleCheckedMsg{err: err}
		}
		return ruleCheckedMsg{edit: edit, after: after, receipt: receipt}
	}
}

// nothingSaved hands the Add tab the rules it has again after a rule change
// that saved nothing, so an entry shown in the mode asked for goes back. The
// rules last found: no look at disk on the UI goroutine.
func (m *shellModel) nothingSaved() {
	m.forward(tabScan, tui.HomeRulesMsg{Rules: m.a.rulesHere})
}

// ruleCheckedMsg is a folder rule change worked out: the settings it makes and
// what to say.
type ruleCheckedMsg struct {
	edit    func(*config.Settings) error
	after   config.Settings
	receipt string
	err     error
}

// ruleChecked saves the change worked out, and lists the rules again at once.
func (m *shellModel) ruleChecked(c ruleCheckedMsg) tea.Cmd {
	switch {
	case c.err != nil:
		m.a.settingsToSave = nil
		m.nothingSaved()
		return m.forward(tabScan, tui.HomeErrMsg{Err: c.err})
	case c.after.Equal(m.a.Settings()):
		m.a.settingsToSave = nil
		m.nothingSaved()
		return m.forward(tabScan, tui.HomeNoteMsg{Text: c.receipt})
	}
	return m.startSave(settingsSave{shown: c.after, edit: c.edit, dir: m.a.OutputDir(), receipt: c.receipt, tab: tabScan})
}

// folderRuleEdit is the settings change msg asks for: every folder in it made
// Mode, by the rules core makes (no rule at all for Add).
func folderRuleEdit(paths *path.Resolver, msg tui.FolderRuleMsg) func(*config.Settings) error {
	return func(s *config.Settings) error {
		for _, dir := range msg.Dirs {
			var err error
			switch msg.Mode {
			case tui.ModeAdd:
				s.DropFolderRule(paths, dir)
			case tui.ModeIgnore:
				_, err = s.IgnoreFolder(paths, dir)
			default:
				_, err = vfs.CopyAsIs(s, paths, dir)
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
}

// ruleReceipt says what a change from before to after did to each folder msg names.
func ruleReceipt(paths *path.Resolver, before, after config.Settings, msg tui.FolderRuleMsg) string {
	var said []string
	for _, dir := range msg.Dirs {
		shown := paths.RelativeToHome(filepath.Clean(dir))
		was, wasRuled := before.FolderRuleOf(paths, dir)
		now, ruled := after.FolderRuleOf(paths, dir)
		switch {
		case ruled && now.SendTo == "":
			said = append(said, "Ignoring "+shown+": its files won't be scanned or copied.")
		case ruled:
			said = append(said, "Copying "+shown+" as is, into "+now.SendTo+"/.")
		case !msg.Removed:
			said = append(said, shown+" is sorted by date and place again.")
		case wasRuled && was.SendTo == "":
			said = append(said, "Stopped ignoring "+shown+".")
		case wasRuled:
			said = append(said, "Stopped copying "+shown+" as is.")
		default:
			said = append(said, "Removed "+shown+".")
		}
	}
	return strings.Join(said, " ")
}

// libraryEmptiedMsg reports a discarded plan: what to tell the user, or why
// it failed.
type libraryEmptiedMsg struct {
	err  error
	note string
}

// replanDoneMsg reports a settings save ending; only a failure says anything.
type replanDoneMsg struct {
	save settingsSave
	err  error
}

// handleSwitch takes the review screen the scan hands over once its plan is
// ready. Screens that are done say so with tui.Leave instead.
func (m shellModel) handleSwitch(msg tui.SwitchMsg) (tea.Model, tea.Cmd) {
	if msg.Next == nil {
		return m, nil // a screen leaving says so with tui.Leave, not with this
	}
	// kept, and the tab bar marks it; opened only when the user picked it
	rules := m.refresh() // the scan that produced it is done
	if m.a.Work.Plan() != m.scanPlan || m.replanning() {
		return m, rules // built over the plan a re-plan replaced
	}
	cmd := m.place(tabReview, msg.Next)
	if msg.Open {
		m.tab = tabReview
	}
	return m, tea.Batch(rules, cmd)
}

// scanTabHome turns a finished scan's screen back into a folder input when the
// user returns to the tab. A failed run keeps its screen: it shows the reason.
func (m *shellModel) scanTabHome() tea.Cmd {
	s, ok := m.screens[tabScan].(tui.ScanModel)
	if !ok || s.Running() || s.Failed() {
		return nil
	}
	return m.homeAgain("")
}

// homeAgain puts the scan tab back to a folder input, with the finished scan's
// stage summaries above it.
func (m *shellModel) homeAgain(note string) tea.Cmd {
	m.notice, m.escArmed = "", false // of the screen being left: nothing is busy now
	var history, added []string
	if s, ok := m.screens[tabScan].(tui.ScanModel); ok {
		history = s.Summary()
		if s.Failed() || s.Stopped() {
			added = s.Paths() // to fix, or carry on, and plan again
		}
	}
	if note != "" {
		history = append(history, note)
	}
	home := m.a.newHomeScreen(m.ctx, history)
	home.Add(added...)
	cmd := m.place(tabScan, home)
	m.forward(tabScan, homeMsg(m.lib))
	return tea.Batch(cmd, m.listRules())
}

// nextTab cycles the tabs, skipping any that can't be used now.
func (m shellModel) nextTab() int {
	st := m.now()
	for i := 1; i <= numTabs; i++ {
		t := (m.tab + i) % numTabs
		switch {
		case t == tabReview && !m.canReview():
		// a running or finished copy's tab stays reachable to watch it
		case t == tabCopy && (st.Running == library.JobScan || st.Replanning || (m.screens[tabCopy] == nil && !st.CanCopy())):
		case t == tabSettings && !st.CanChangeSettings():
		case t == tabScan && st.Running == library.JobCopy:
		default:
			return t
		}
	}
	return m.tab
}

// reviewReady reports whether a built review screen is stashed in its tab.
func (m shellModel) reviewReady() bool { return m.screens[tabReview] != nil }

// canReview reports whether the review tab can be entered: a stashed screen or
// a plan on disk, and never while a scan or re-plan is about to replace that
// plan or a copy is applying the draft (an edit then would be lost).
func (m shellModel) canReview() bool {
	st := m.now()
	return st.CanOrganise() || (st.Idle() && m.reviewReady())
}

// now is the library state with the work running right now. A screen knows
// its job from the keypress that starts it, before the session registers it,
// and a settings save from its hand-over, before it starts.
func (m shellModel) now() library.State {
	st := m.a.Live(m.lib)
	switch {
	case m.scanRunning():
		st.Running = library.JobScan
	case m.copyRunning():
		st.Running = library.JobCopy
	}
	st.Replanning = st.Replanning || m.a.settingsToSave != nil
	return st
}

// refresh re-reads the library state after something that can change it (a
// scan opening it, a review closing, a re-plan); its command lists the folder
// rules on the Add tab again (listRules): the tab is built before the library
// opens, and a drive may have come or gone.
func (m *shellModel) refresh() tea.Cmd {
	m.lib = m.a.State(m.ctx)
	m.forward(tabScan, homeMsg(m.lib))
	return m.listRules()
}

// rulesHereMsg is the folder rules all, and those of them whose folders were
// found here, by the look numbered seq.
type rulesHereMsg struct {
	all, here []config.FolderRule
	seq       int
}

// listRules looks for the folders of the rules shown on disk off the UI
// goroutine, so a rule on a hung network drive never freezes the terminal;
// the Add tab lists what it finds (rulesHereMsg).
func (m *shellModel) listRules() tea.Cmd {
	s := m.a.shownSettings()
	m.a.rulesLooks++
	seq := m.a.rulesLooks
	ctx := m.ctx
	return func() tea.Msg {
		return rulesHereMsg{all: s.FolderRules, here: s.FolderRulesHere(ctx, config.DiskSpelling), seq: seq}
	}
}

// homeMsg is the library state as the Add tab shows it.
func homeMsg(s library.State) tui.HomeLibraryMsg {
	return tui.HomeLibraryMsg{Planned: s.Planned, Sidecars: s.Sidecars, Placed: s.Placed, Edits: s.Edits, RulesWait: s.RulesWait}
}

// openSettings places the settings wizard, seeded from the library's own
// settings (opening an existing library first). Rebuilt on every entry.
func (m *shellModel) openSettings() tea.Cmd {
	if m.replanning() {
		return m.forward(tabScan, tui.HomeErrMsg{Err: library.ErrReplanning})
	}
	screen, err := m.a.newSettingsScreen(m.ctx)
	if err != nil {
		return m.forward(tabScan, tui.HomeErrMsg{Err: err})
	}
	m.libraryBefore = m.a.OutputDir()
	m.tab = tabSettings
	return m.place(tabSettings, screen)
}

// openReview builds the review over the database off the UI goroutine (lock,
// DB open and BuildTree are slow).
func (m *shellModel) openReview() tea.Cmd {
	if m.replanning() {
		return m.forward(tabScan, tui.HomeErrMsg{Err: library.ErrReplanning})
	}
	if m.opening {
		return nil // a second shift+tab while the first is still building
	}
	m.opening = true
	a, ctx, plan := m.a, m.ctx, m.a.Work.Plan()
	// looking never makes a library
	if a.DB() == nil && !a.LibraryExists() {
		err := a.noLibrary()
		if !tui.NeedsRestore(err) && !errors.Is(err, config.ErrLibraryMissing) {
			err = vfs.ErrNothingNew
		}
		return msgCmd(reviewOpenMsg{err: err, plan: plan})
	}
	// open on the UI goroutine (see StartScanMsg); building the tree is the
	// slow part and runs off it
	if err := a.Open(ctx); err != nil {
		return msgCmd(reviewOpenMsg{err: err, plan: plan})
	}
	return func() tea.Msg {
		model, err := a.newReviewScreen(ctx)
		if errors.Is(err, library.ErrClosing) {
			return nil
		}
		return reviewOpenMsg{model: model, err: err, plan: plan}
	}
}

// copyRunning asks the copy tab whether it is busy.
func (m shellModel) copyRunning() bool {
	s := m.screens[tabCopy]
	return s != nil && s.Busy()
}

// openCopy places a fresh Copy tab, unless a copy is already running there.
func (m *shellModel) openCopy() tea.Cmd {
	if m.copyRunning() {
		m.tab = tabCopy
		return nil
	}
	if m.replanning() {
		return m.forward(tabScan, tui.HomeErrMsg{Err: library.ErrReplanning})
	}
	screen, stop, err := m.a.newCopyScreen(m.ctx)
	if err != nil {
		return m.forward(tabScan, tui.HomeErrMsg{Err: err})
	}
	if m.stopCopy != nil {
		m.stopCopy() // the screen it belonged to is not running and never runs again
	}
	m.stopCopy = stop
	m.tab = tabCopy
	return m.place(tabCopy, screen)
}

// scanRunning asks the scan tab whether it is busy.
func (m shellModel) scanRunning() bool {
	s := m.screens[tabScan]
	return s != nil && s.Busy()
}

func (m shellModel) replanning() bool { return m.a.replanning() }

// place installs a new screen, sized to the current window, and inits it.
func (m *shellModel) place(tab int, s tui.Tab) tea.Cmd {
	sized, cmd := s.Update(tea.WindowSizeMsg{Width: tui.Inner(m.w), Height: m.h - 1})
	m.screens[tab] = sized.(tui.Tab)
	return tea.Batch(sized.Init(), cmd)
}

func (m *shellModel) forward(tab int, msg tea.Msg) tea.Cmd {
	s := m.screens[tab]
	if s == nil {
		return nil
	}
	next, cmd := s.Update(msg)
	m.screens[tab] = next.(tui.Tab)
	return cmd
}

func (m *shellModel) broadcast(msg tea.Msg) tea.Cmd {
	cmds := make([]tea.Cmd, 0, numTabs)
	for i := range m.screens {
		cmds = append(cmds, m.forward(i, msg))
	}
	return tea.Batch(cmds...)
}

func (m shellModel) View() string {
	if m.gate != nil {
		return tui.Frame(m.gate.View())
	}
	s := m.screens[m.tab]
	if s == nil {
		return tui.Frame(m.tabBar())
	}
	return tui.Frame(m.tabBar() + "\n" + s.View())
}

// tabBar is the shell's one line: the app's name, the tabs (● where something waits) and the library.
func (m shellModel) tabBar() string {
	parts := append([]string{tui.Brand()}, m.tabParts()...)
	parts = append(parts, tui.FaintTxt.Render("shift+tab"))
	right := ""
	switch {
	case m.notice != "":
		right = tui.Attn.Render(m.notice)
	case m.a.DB() != nil || m.lib.Exists:
		right = tui.FaintTxt.Render(filepath.Base(m.a.OutputDir()))
	}
	return tui.Row(strings.Join(parts, "  "), right, tui.Inner(m.w))
}

// tabParts is each tab as the top line draws it.
func (m shellModel) tabParts() []string {
	var parts []string
	for i, name := range tabNames {
		switch {
		case i == m.tab:
			parts = append(parts, tui.Pill(name))
		case i == tabReview && m.opening:
			parts = append(parts, tui.DimText.Render(" "+name+"… "))
		case i == tabReview && m.canReview():
			parts = append(parts, tui.Text.Render(" "+name+" ")+tui.Title.Render("●"))
		case i == tabReview:
			parts = append(parts, tui.FaintTxt.Render(" "+name+" "))
		case i == tabCopy && (m.copyRunning() || m.now().CanCopy()):
			parts = append(parts, tui.Text.Render(" "+name+" ")+tui.Title.Render("●"))
		case i == tabCopy:
			parts = append(parts, tui.FaintTxt.Render(" "+name+" "))
		default:
			parts = append(parts, tui.DimText.Render(" "+name+" "))
		}
	}
	return parts
}

/* --- screen constructors --- */

// newHomeScreen builds the folder-input screen.
func (a *app) newHomeScreen(ctx context.Context, lastScan []string) tui.HomeModel {
	return tui.NewHomeModel(a.homeConfig(ctx, lastScan))
}

// homeConfig wires the folder-input screen to this library.
func (a *app) homeConfig(ctx context.Context, lastScan []string) tui.HomeConfig {
	paths := path.New()
	var pickFolder func() (string, error)
	if tui.CanPickFolder() {
		pickFolder = func() (string, error) { return tui.PickFolder(ctx) }
	}
	return tui.HomeConfig{
		Suggest:    func(typed string) []string { return config.SuggestDirs(paths, typed) },
		LastScan:   lastScan,
		History:    a.Configuration().SourceHistory(),
		PickFolder: pickFolder,
		// only the library overlap and ignored folders: anything else is the scan's to report
		Check: func(dir string) error {
			// the rules as saved, and as their folders are spelled now
			rules := a.shownSettings()
			rules.FolderRules = append(slices.Clone(rules.FolderRules), a.rulesHere...)
			_, err := workflow.CheckRoots(paths, a.OutputDir(), rules, []string{dir})
			if errors.Is(err, workflow.ErrOverlapsLibrary) || errors.Is(err, workflow.ErrIgnoredFolder) {
				return err
			}
			return nil
		},
		Rules: a.rulesHere, // as last found; listRules brings them up to date
		Ignored: func(key string) bool {
			rules := a.shownSettings()
			rules.FolderRules = append(slices.Clone(rules.FolderRules), a.rulesHere...)
			_, ignored := rules.IgnoredFolder(path.FromSourcePath(key))
			return ignored
		},
		CopiedTo: func(key string) string {
			return vfs.CopiedAsIsTo(append(slices.Clone(a.shownSettings().FolderRules), a.rulesHere...), key)
		},
	}
}

// newScanScreen wires a scan of paths into the shell.
func (a *app) newScanScreen(session context.Context, paths []string, force bool) tui.ScanModel {
	// the scan's own context: its ctrl+c must not cancel the session's
	ctx, cancel := context.WithCancel(session)
	return tui.NewScanModel(tui.ScanConfig{
		Paths:   paths,
		LogPath: path.New().Friendly(a.LogFile().Path()),
		Pipeline: func(onStep func(workflow.Step), onProgress func(workflow.Progress)) error {
			deps := a.workflowDeps()
			deps.OnStep, deps.OnProgress = onStep, onProgress
			_, err := a.Scan(ctx, paths, force, deps)
			if errors.Is(err, library.ErrClosing) {
				return context.Canceled // quitting: the screen is going too
			}
			return err
		},
		Cancel: cancel,
		ReviewNext: func() (tui.Tab, error) {
			screen, err := a.newReviewScreen(ctx)
			if errors.Is(err, library.ErrClosing) {
				return nil, context.Canceled
			}
			return screen, err
		},
	})
}

// newSettingsScreen is the settings list as a shell tab. An existing library
// is opened first so the list shows (and saves back to) its own settings; with
// none, it shows the defaults and the first save creates the library.
func (a *app) newSettingsScreen(ctx context.Context) (tui.Tab, error) {
	note := "Changes apply to files not copied yet. Copied files stay where they are."
	if a.DB() == nil && a.LibraryExists() {
		if err := a.Open(ctx); errors.Is(err, library.ErrClosing) {
			return nil, err
		} else if err != nil {
			// still shown: the library folder row is the way to another library
			note = "This library can't be opened, so these are the defaults. Pick another library folder, or fix this one first."
		}
	}
	geonames := func() (*location.Resolver, error) { return a.Deps.LocationNow() }
	return tui.NewSettingsModel(a.settingsRows(ctx, geonames), note), nil
}

// runRoot is bare `wandersort`: the shell, or help with --plain or a piped
// stderr.
func (a *app) runRoot(cmd *cobra.Command) error {
	if !a.isTuiEnabled(cmd) {
		return cmd.Help()
	}
	return a.runShell(shellStart{tab: tabScan})
}
