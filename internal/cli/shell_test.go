package cli

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/core/library"
	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/db"
	"github.com/jammutkarsh/wandersort/pkg/db/dbtest"
	"github.com/jammutkarsh/wandersort/pkg/lock"
	"github.com/jammutkarsh/wandersort/pkg/logger"
	"github.com/jammutkarsh/wandersort/pkg/path"
	"github.com/jammutkarsh/wandersort/pkg/tui"
)

// probe is a screen that records every message it is handed, so a test can
// tell "routed to the active tab" from "broadcast to all live tabs".
type probe struct {
	name string
	msgs []tea.Msg
}

func (p *probe) Init() tea.Cmd { return nil }

func (p *probe) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	p.msgs = append(p.msgs, msg)
	return p, nil
}

func (p *probe) View() string { return p.name }

// Busy is false: a probe stands in for a screen with nothing in flight.
func (p *probe) Busy() bool { return false }

// busyProbe stands in for a screen with work in flight (a running copy).
type busyProbe struct{ probe }

func (p *busyProbe) Busy() bool { return true }

// got reports whether the screen was handed msg. DeepEqual, not ==: both a
// log event (map of attrs) and a key (rune slice) are uncomparable.
func (p *probe) got(msg tea.Msg) bool {
	return slices.ContainsFunc(p.msgs, func(m tea.Msg) bool { return reflect.DeepEqual(m, msg) })
}

// fakeProposal leaves behind what an earlier run would: a database file where
// the output path says. LibraryExists only stats it, so it needn't be a real one.
func fakeProposal(t *testing.T, a *app) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(config.DBPath(a.OutputDir())), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.DBPath(a.OutputDir()), nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

// finishedScan drives a real ScanModel to the end of a run by executing its
// own Init cmds — the message the screen learns that from is unexported, so
// this runs the real path rather than faking one. A non-nil err fails the run.
func finishedScan(t *testing.T, err error) tui.ScanModel {
	t.Helper()
	m := tui.NewScanModel(tui.ScanConfig{Pipeline: func() error { return err }})
	for _, msg := range flattenTeaCmd(m.Init()) {
		next, _ := m.Update(msg)
		m = next.(tui.ScanModel)
	}
	if m.Running() {
		t.Fatal("the scan should have finished")
	}
	return m
}

// seedProposal leaves a real library behind: a database holding one file that
// is planned and not yet placed. fakeProposal is enough while the library is
// shut — the tab is gated on the file being there — but once the shell opens
// it the count is the answer, and an empty database honestly has nothing to
// review.
func seedProposal(t *testing.T, a *app) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(config.DBPath(a.OutputDir())), 0o755); err != nil {
		t.Fatal(err)
	}
	d, err := db.New(context.Background(), config.DBPath(a.OutputDir()), logger.NewNoopLogger())
	if err != nil {
		t.Fatal(err)
	}
	dbtest.SeedFile(t, d, 1, "/src", "A.jpg", 5)
	dbtest.SeedEntry(t, d, 1, "/src/A.jpg", "2024/A.jpg")
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
}

func testShell(t *testing.T) shellModel {
	t.Helper()
	a := &app{Session: library.New(testConfig(t), logger.NewNoopLogger(), nil)}
	t.Cleanup(a.closeDBs) // a refresh may open the library; Windows can't remove it open
	m := shellModel{a: a, ctx: context.Background(), w: 80, h: 24}
	m.screens[tabScan] = a.newHomeScreen(context.Background(), nil)
	return m
}

func TestShellModel(t *testing.T) {
	tests := []struct {
		name string
		fn   func(t *testing.T)
	}{
		// The container exists for exactly this: a scan keeps receiving its log
		// events while the settings wizard is on top of it. Anything that isn't
		// a keystroke goes to every live tab.
		{"BroadcastsNonKeyMessagesToEveryLiveTab", func(t *testing.T) {
			m := testShell(t)
			scan, cfg := &probe{name: "scan"}, &probe{name: "config"}
			m.screens[tabScan], m.screens[tabSettings] = scan, cfg
			m.tab = tabSettings

			event := tui.LogEventMsg{Event: logger.Event{Message: "hashing"}}
			m.Update(event)
			if !scan.got(event) || !cfg.got(event) {
				t.Errorf("log events must reach every live screen: scan=%v config=%v",
					scan.got(event), cfg.got(event))
			}
		}},
		// Keystrokes are the opposite: only the tab the user is looking at gets
		// them, or typing in the wizard would drive the review's keymap too.
		{"RoutesKeysToTheActiveTabOnly", func(t *testing.T) {
			m := testShell(t)
			scan, cfg := &probe{name: "scan"}, &probe{name: "config"}
			m.screens[tabScan], m.screens[tabSettings] = scan, cfg
			m.tab = tabSettings

			key := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")}
			m.Update(key)
			if !cfg.got(key) || scan.got(key) {
				t.Errorf("keys go to the active tab only: config=%v scan=%v", cfg.got(key), scan.got(key))
			}
		}},
		// Review is skipped until a proposal exists — cycling into an empty tab
		// is a dead end the tab bar already explains.
		// A library that refused to open (another window has it) must not
		// trap the keyboard on Organise: Settings is the way to another one.
		{"ShiftTabReachesSettingsPastARefusedLibrary", func(t *testing.T) {
			m := testShell(t)
			seedProposal(t, m.a)
			held, err := lock.AcquireOutput(m.a.OutputDir())
			if err != nil {
				t.Fatal(err)
			}
			defer held.Unlock()
			if err := m.a.Open(m.ctx); err == nil {
				t.Fatal("Open must fail while another process holds the library")
			}

			next, _ := m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
			m = next.(shellModel)
			if m.tab != tabSettings || m.screens[tabSettings] == nil {
				t.Fatalf("shift+tab past a refused library = tab %d, want Settings open", m.tab)
			}
			if strings.Contains(m.tabBar(), "●") {
				t.Errorf("tab bar %q marks a tab on a library that refused to open", ansi.Strip(m.tabBar()))
			}
		}},
		// After a switch the Add tab speaks for the new library: the last
		// scan's results were the old one's, the folders listed still wait.
		{"SwitchDropsTheOldLibrarysResults", func(t *testing.T) {
			m := testShell(t)
			home := m.a.newHomeScreen(m.ctx, []string{"Sorted 147 files into folders"})
			home.Add(t.TempDir())
			m.place(tabScan, home)
			m.libraryBefore = filepath.Join(t.TempDir(), "old")

			next, _ := m.Update(tui.SettingsSavedMsg{})
			m = next.(shellModel)
			h, ok := m.screens[tabScan].(tui.HomeModel)
			if !ok {
				t.Fatalf("Add tab = %T, want the folder input", m.screens[tabScan])
			}
			if view := ansi.Strip(h.View()); strings.Contains(view, "Sorted 147") {
				t.Errorf("Add tab still shows the old library's scan:\n%s", view)
			}
			if len(h.Folders()) != 1 {
				t.Errorf("folders listed = %v, want the one listed before the switch", h.Folders())
			}
		}},
		{"CtrlTSkipsReviewUntilItIsReady", func(t *testing.T) {
			m := testShell(t)
			m.screens[tabSettings] = &probe{name: "config"}

			next, _ := m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
			m = next.(shellModel)
			if m.tab != tabSettings {
				t.Fatalf("first shift+tab = tab %d, want config", m.tab)
			}
			next, _ = m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
			m = next.(shellModel)
			if m.tab != tabScan {
				t.Fatalf("shift+tab past config with no proposal = tab %d, want scan", m.tab)
			}

			m.screens[tabReview] = &probe{name: "review"}
			m.tab = tabScan
			next, _ = m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
			if got := next.(shellModel).tab; got != tabReview {
				t.Errorf("shift+tab with a ready review = tab %d, want review", got)
			}
		}},
		// The scan's prefetched review must never yank a user out of a
		// half-answered form; the tab bar says it's ready instead.
		{"ReadyReviewWaitsWhileTheUserIsInTheWizard", func(t *testing.T) {
			m := testShell(t)
			m.screens[tabSettings] = &probe{name: "config"}
			m.tab = tabSettings

			next, _ := m.Update(tui.SwitchMsg{Next: &probe{name: "review"}})
			m = next.(shellModel)
			if m.tab != tabSettings {
				t.Errorf("switched away from the wizard to tab %d", m.tab)
			}
			if !m.reviewReady() {
				t.Error("the review should be marked ready")
			}
			if v := ansi.Strip(m.tabBar()); !strings.Contains(v, "Organise ●") {
				t.Errorf("tab bar should mark the ready review: %q", v)
			}

			// A plain handover never moves the user; one they picked does.
			m.tab = tabScan
			next, _ = m.Update(tui.SwitchMsg{Next: &probe{name: "review"}})
			if got := next.(shellModel).tab; got != tabScan {
				t.Errorf("a handover moved the user to tab %d", got)
			}
			next, _ = m.Update(tui.SwitchMsg{Next: &probe{name: "review"}, Open: true})
			if got := next.(shellModel).tab; got != tabReview {
				t.Errorf("a picked review should open, got tab %d", got)
			}
			next, _ = m.Update(tui.OpenReviewMsg{})
			if got := next.(shellModel).tab; got != tabReview {
				t.Errorf("OpenReviewMsg with a kept review should open it, got tab %d", got)
			}
		}},
		// Unlike tui.Shell, a nil Next is not "quit": one plan is settled, the
		// session continues with a fresh folder input.
		{"FinishedReviewReturnsHomeInsteadOfQuitting", func(t *testing.T) {
			m := testShell(t)
			m.screens[tabReview] = &probe{name: "review"}
			m.tab = tabReview

			next, cmd := m.Update(tui.Leave{})
			m = next.(shellModel)
			for _, msg := range flattenTeaCmd(cmd) {
				if _, quit := msg.(tea.QuitMsg); quit {
					t.Fatal("a finished review must not quit the app")
				}
			}
			if m.tab != tabScan || m.reviewReady() {
				t.Fatalf("want the scan tab with the stale review dropped, got tab=%d ready=%v", m.tab, m.reviewReady())
			}
			if _, ok := m.screens[tabScan].(tui.HomeModel); !ok {
				t.Errorf("the scan tab should hold a fresh home screen, got %T", m.screens[tabScan])
			}
		}},
		// coming back to a finished scan's tab means "scan something else"
		{"ReturningToTheScanTabOffersAnotherScan", func(t *testing.T) {
			m := testShell(t)
			m.screens[tabSettings] = &probe{name: "config"}
			m.screens[tabScan] = finishedScan(t, nil)
			m.tab = tabSettings

			next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
			m = next.(shellModel)
			if m.tab != tabScan {
				t.Fatalf("shift+tab = tab %d, want scan", m.tab)
			}
			if _, ok := m.screens[tabScan].(tui.HomeModel); !ok {
				t.Fatalf("a finished scan's tab should offer a folder input, got %T", m.screens[tabScan])
			}
			if cmd == nil {
				t.Error("the new home screen needs its Init")
			}
			if v := ansi.Strip(m.View()); !strings.Contains(v, "Add more photos from") {
				t.Errorf("the finished run should be summarized above the input:\n%s", v)
			}
		}},
		// A failed run keeps its screen — it is the only place the reason is
		// written, and replacing it with an input throws that away unread.
		{"AFailedScanKeepsItsScreen", func(t *testing.T) {
			m := testShell(t)
			m.screens[tabSettings] = &probe{name: "config"}
			m.screens[tabScan] = finishedScan(t, errors.New("disk went away"))
			m.tab = tabSettings

			next, _ := m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
			m = next.(shellModel)
			if _, ok := m.screens[tabScan].(tui.HomeModel); ok {
				t.Fatal("a failed scan's screen must survive, error and all")
			}
			if v := ansi.Strip(m.View()); !strings.Contains(v, "disk went away") {
				t.Errorf("the failure should still be readable:\n%s", v)
			}
		}},
		// esc on a failed run goes back to its folders, listed again to fix.
		{"EscFromAFailedScanKeepsItsFolders", func(t *testing.T) {
			m := testShell(t)
			scan := tui.NewScanModel(tui.ScanConfig{Paths: []string{"/pics"}, Pipeline: func() error { return errors.New("disk went away") }})
			for _, msg := range flattenTeaCmd(scan.Init()) {
				next, _ := scan.Update(msg)
				scan = next.(tui.ScanModel)
			}
			m.screens[tabScan] = scan

			next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
			m = next.(shellModel)
			next, _ = m.Update(leaveFrom(t, cmd))
			m = next.(shellModel)
			if _, ok := m.screens[tabScan].(tui.HomeModel); !ok {
				t.Fatalf("esc should bring the folder input back, got %T", m.screens[tabScan])
			}
			if v := ansi.Strip(m.View()); !strings.Contains(v, filepath.FromSlash("/pics")) {
				t.Errorf("the failed run's folders should be listed again:\n%s", v)
			}
		}},
		// A folder overlapping the library is refused before the scan screen,
		// and a switch to another library runs that scan there.
		{"AnOverlappingScanRunsInTheNextLibrary", func(t *testing.T) {
			m := testShell(t)
			t.Cleanup(m.a.Close)
			lib := m.a.OutputDir()
			if err := m.a.Open(context.Background()); err != nil {
				t.Fatal(err)
			}

			next, cmd := m.Update(tui.StartScanMsg{Paths: []string{lib}})
			m = next.(shellModel)
			next, _ = m.Update(cmd())
			m = next.(shellModel)
			if _, ok := m.screens[tabScan].(tui.HomeModel); !ok {
				t.Fatalf("a refused scan must leave the folder input, got %T", m.screens[tabScan])
			}
			if v := ansi.Strip(m.View()); !strings.Contains(v, "overlaps the library") {
				t.Errorf("want the overlap on screen:\n%s", v)
			}

			m.libraryBefore = lib
			if err := m.a.Switch(context.Background(), filepath.Join(t.TempDir(), "other")); err != nil {
				t.Fatal(err)
			}
			next, cmd = m.Update(tui.SettingsSavedMsg{})
			m = next.(shellModel)
			var retried bool
			for _, msg := range flattenTeaCmd(cmd) {
				if s, ok := msg.(tui.StartScanMsg); ok && len(s.Paths) == 1 && s.Paths[0] == lib {
					retried = true
				}
			}
			if !retried {
				t.Error("switching library should run the refused scan")
			}
		}},
		// A lock held by another process is not fatal: it renders on the home
		// screen and the app stays up.
		{"LockFailureRendersOnHome", func(t *testing.T) {
			m := testShell(t)
			next, _ := m.Update(scanReadyMsg{err: errors.New("already running (PID 42)")})
			m = next.(shellModel)
			if v := ansi.Strip(m.View()); !strings.Contains(v, "already running") {
				t.Errorf("want the lock failure on screen:\n%s", v)
			}
		}},
		// A running copy applies the draft and then removes it: an edit made
		// meanwhile would be lost, so Organise stays shut on every way in.
		{"ReviewIsShutWhileACopyRuns", func(t *testing.T) {
			m := testShell(t)
			seedProposal(t, m.a)
			m.refresh()
			m.screens[tabReview] = &probe{name: "review"}
			m.screens[tabCopy] = &busyProbe{probe{name: "copy"}}
			m.tab = tabCopy
			if m.canReview() || m.nextTab() == tabReview {
				t.Errorf("mid copy: canReview=%v nextTab=%d, want Organise shut", m.canReview(), m.nextTab())
			}
			next, _ := m.Update(tui.OpenReviewMsg{})
			if m = next.(shellModel); m.tab == tabReview {
				t.Error("an open-review request reached Organise mid copy")
			}
		}},
		// a plan on disk makes the review tab reachable without a prefetched
		// screen, after relaunch and after a save
		{"ReviewIsReachableFromAProposalOnDisk", func(t *testing.T) {
			m := testShell(t)
			if m.canReview() {
				t.Fatal("no database yet — nothing to review")
			}
			if v := ansi.Strip(m.tabBar()); strings.Contains(v, "●") {
				t.Errorf("tab bar marks a review with nothing to review: %q", v)
			}

			// An earlier run's database, no prefetched screen — exactly the
			// state a relaunch (or a finished save) leaves behind. The library
			// is read at the points where it can have changed rather than per
			// frame, and shift+tab is one of them.
			seedProposal(t, m.a)
			m.refresh()
			if !m.canReview() {
				t.Fatal("a proposal on disk must be reviewable without scanning again")
			}
			// The tab bar is the only thing that tells the user the plan is
			// there — saying nothing (a plain dim tab) reads as "not yet".
			if v := ansi.Strip(m.tabBar()); !strings.Contains(v, "Organise ●") {
				t.Errorf("tab bar should mark the proposal on disk: %q", v)
			}

			next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
			m = next.(shellModel)
			if !m.opening || cmd == nil {
				t.Fatalf("shift+tab into an unprefetched review should build one, opening=%v", m.opening)
			}
			// The tab only moves once the screen lands, so no blank frame.
			if m.tab == tabReview {
				t.Error("the review tab should not open before its screen exists")
			}
		}},
		// A scan replaces the proposal wholesale, so the tree on disk is about
		// to be stale — reviewing it mid-run would fight the vfs phase.
		{"ReviewIsClosedWhileAScanRuns", func(t *testing.T) {
			m := testShell(t)
			fakeProposal(t, m.a)
			m.refresh()
			m.screens[tabScan] = tui.NewScanModel(tui.ScanConfig{})
			if m.canReview() {
				t.Error("review must stay closed while a scan is running")
			}
		}},
		// A changed setting rewrites the plan off the UI goroutine. Until it
		// lands, a copy would place files under the old layout for good, a
		// review would edit folders about to be replaced, and a second save or
		// a scan would start a second plan beside it.
		{"PlanIsClosedWhileASettingsReplanRuns", func(t *testing.T) {
			m := testShell(t)
			seedProposal(t, m.a)
			m.refresh()
			s := m.a.Settings()
			s.Rules = []string{"device"}
			m.a.settingsToSave = &s
			m.settingsSaved("Settings saved.")

			if m.canReview() || m.nextTab() != tabScan {
				t.Errorf("mid re-plan: canReview=%v nextTab=%d, want every other tab shut", m.canReview(), m.nextTab())
			}
			for name, open := range map[string]func(*shellModel) tea.Cmd{
				"Organise": (*shellModel).openReview, "Copy": (*shellModel).openCopy, "Settings": (*shellModel).openSettings,
			} {
				open(&m)
				if m.tab != tabScan || m.opening {
					t.Errorf("%s opened mid re-plan", name)
				}
			}
			_, cmd := m.Update(tui.StartScanMsg{})
			if ready, ok := cmd().(scanReadyMsg); !ok || !errors.Is(ready.err, library.ErrReplanning) {
				t.Errorf("a scan started mid re-plan: %#v", cmd())
			}
			// an Organise screen whose build was already running when the
			// setting was saved shows the plan being replaced
			next, _ := m.Update(reviewOpenMsg{model: &probe{name: "review"}})
			if m = next.(shellModel); m.screens[tabReview] != nil || m.tab != tabScan {
				t.Error("a review built over the old plan was shown mid re-plan")
			}
			next, _ = m.Update(replanDoneMsg{})
			if m = next.(shellModel); m.replanning() || !m.canReview() {
				t.Error("the plan must reopen once the save lands")
			}
		}},
		// Quitting mid re-plan is allowed: shutdown cancels it, and a re-plan
		// cut short writes neither the new settings nor the new plan.
		{"QuitStopsAReplan", func(t *testing.T) {
			for _, keys := range [][]tea.Msg{
				{tea.KeyMsg{Type: tea.KeyEsc}, tea.KeyMsg{Type: tea.KeyEsc}},
				{tui.Leave{Quit: true}},
			} {
				m := testShell(t)
				m.a.Work.StartRewrite()
				var cmd tea.Cmd
				for _, msg := range keys {
					var next tea.Model
					next, cmd = m.Update(msg)
					m = next.(shellModel)
				}
				if !slices.ContainsFunc(flattenTeaCmd(cmd), func(msg tea.Msg) bool {
					_, quit := msg.(tea.QuitMsg)
					return quit
				}) {
					t.Errorf("%v during a re-plan did not quit", keys)
				}
			}
		}},
		// Two rows saved in a row are two re-plans; the first one landing must
		// not reopen the plan under the second.
		{"PlanReopensOnlyAfterTheLastReplan", func(t *testing.T) {
			m := testShell(t)
			seedProposal(t, m.a)
			m.refresh()
			first, _ := m.a.Work.StartRewrite()
			second, _ := m.a.Work.StartRewrite()

			done, _ := first()
			done()
			next, _ := m.Update(replanDoneMsg{})
			if m = next.(shellModel); m.canReview() {
				t.Error("the plan reopened while a second re-plan was still to run")
			}
			done, _ = second()
			done()
			next, _ = m.Update(replanDoneMsg{})
			if m = next.(shellModel); !m.canReview() {
				t.Error("the new plan must be reviewable once the last re-plan lands")
			}
		}},
		// A review whose build began before a re-plan (a scan's prefetch, or
		// Organise opening) can land after the re-plan did; it shows folders
		// that are gone, so it is dropped however late it arrives.
		{"AReviewBuiltBeforeAReplanIsDroppedAfterItLands", func(t *testing.T) {
			m := testShell(t)
			seedProposal(t, m.a)
			m.refresh()
			built := m.a.Work.Plan()
			m.scanPlan = built
			enter, _ := m.a.Work.StartRewrite()
			done, _ := enter()
			done()
			next, _ := m.Update(replanDoneMsg{})
			m = next.(shellModel)

			next, _ = m.Update(reviewOpenMsg{model: &probe{name: "review"}, plan: built})
			m = next.(shellModel)
			next, _ = m.Update(tui.SwitchMsg{Next: &probe{name: "review"}, Open: true})
			if m = next.(shellModel); m.screens[tabReview] != nil || m.tab == tabReview {
				t.Error("a review built over the replaced plan was kept")
			}
		}},
		// shift+tab builds the settings list, even before a library exists: the
		// first save creates it.
		{"SettingsTabOpensTheList", func(t *testing.T) {
			m := testShell(t)
			m.a.Deps = m.a.newDeps(nil, nil) // the list's geonames peek; never started

			next, _ := m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
			m = next.(shellModel)
			if m.tab != tabSettings || m.screens[tabSettings] == nil {
				t.Fatalf("shift+tab should build and open the settings, got tab=%d screen=%v", m.tab, m.screens[tabSettings])
			}
			if v := ansi.Strip(m.View()); !strings.Contains(v, "Settings for this library") || !strings.Contains(v, "Library folder") || strings.Contains(v, "Work") {
				t.Errorf("the settings list should be on screen, without Work:\n%s", v)
			}
		}},
		// esc twice quits an idle session. Neither esc is swallowed by the
		// shell, and a running scan turns the second into a warning.
		{"DoubleEscQuitsOnlyWhenIdle", func(t *testing.T) {
			esc := tea.KeyMsg{Type: tea.KeyEsc}
			m := testShell(t)
			next, _ := m.Update(esc)
			m = next.(shellModel)
			if !m.escArmed || m.notice == "" {
				t.Fatalf("the first esc should say a second one quits, got armed=%v notice=%q", m.escArmed, m.notice)
			}
			_, cmd := m.Update(esc)
			if cmd == nil || cmd() != tea.Msg(tea.QuitMsg{}) {
				t.Error("the second esc on an idle session should quit")
			}

			m.screens[tabScan] = tui.NewScanModel(tui.ScanConfig{})
			next, cmd = m.Update(esc)
			if cmd != nil && cmd() == tea.Msg(tea.QuitMsg{}) {
				t.Fatal("esc esc must not quit while a scan runs")
			}
			if !strings.Contains(next.(shellModel).notice, "busy") {
				t.Errorf("a running scan should be named, got notice %q", next.(shellModel).notice)
			}
		}},
		// A scan that planned nothing goes back to the folder list with the reason.
		{"NothingNewReturnsToTheFolderList", func(t *testing.T) {
			m := testShell(t)
			m.screens[tabScan] = tui.NewScanModel(tui.ScanConfig{})
			next, _ := m.Update(tui.NothingNewMsg{Text: vfs.ErrNothingNew.Error()})
			m = next.(shellModel)
			if _, ok := m.screens[tabScan].(tui.HomeModel); !ok {
				t.Fatalf("scan tab = %T, want the folder list", m.screens[tabScan])
			}
			if v := ansi.Strip(m.View()); !strings.Contains(v, "No new files to add.") {
				t.Errorf("the folder list should say why:\n%s", v)
			}
		}},
		// A saved wizard hands the tab back instead of taking the program (and
		// the scan under it) down with it. Driven with a stand-in form so the
		// test states one thing — the container's Done handling — rather than
		// the real wizard's field order.
		{"FinishedWizardHandsTheTabBack", func(t *testing.T) {
			m := testShell(t)
			yes := true
			form := tui.NewFormModel([]*tui.Field{{Kind: tui.FieldConfirm, Title: "Only step", BoolValue: &yes}}, nil)
			m.screens[tabSettings] = form
			m.tab = tabSettings
			// this stand-in hands no settings over, so the save must not kick off a re-plan

			next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
			m = next.(shellModel)
			// The key makes the form hand back; the container acts on that.
			next, cmd = m.Update(leaveFrom(t, cmd))
			m = next.(shellModel)
			for _, msg := range flattenTeaCmd(cmd) {
				if _, quit := msg.(tea.QuitMsg); quit {
					t.Fatal("saving the wizard must not quit the app")
				}
			}
			if m.tab != tabScan {
				t.Errorf("leaving the wizard = tab %d, want scan", m.tab)
			}
			if m.screens[tabSettings] != nil {
				t.Error("the finished form should be dropped, so the next visit re-seeds from disk")
			}
		}},
		// ctrl+c anywhere quits the app
		{"CtrlCQuitsFromEveryTab", func(t *testing.T) {
			// The screen says whether leaving means the session or just the
			// screen; the container acts on that one message rather than
			// remembering that a quit was asked for.
			t.Run("config", func(t *testing.T) {
				m := testShell(t)
				m.a.Deps = m.a.newDeps(nil, nil)
				next, _ := m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
				m = next.(shellModel)
				_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
				_, cmd = m.Update(leaveFrom(t, cmd))
				assertQuits(t, cmd, "ctrl+c in the wizard")
			})
			t.Run("review", func(t *testing.T) {
				m := testShell(t)
				m.screens[tabReview] = &probe{name: "review"}
				m.tab = tabReview

				_, cmd := m.Update(tui.Leave{Quit: true})
				assertQuits(t, cmd, "ctrl+c out of the review")
			})
			t.Run("leaving without asking to quit goes home", func(t *testing.T) {
				m := testShell(t)
				m.screens[tabReview] = &probe{name: "review"}
				m.tab = tabReview

				// esc out of the review is "done here", not "done with the
				// app": the session goes on, back at the folder input.
				next, cmd := m.Update(tui.Leave{})
				for _, msg := range flattenTeaCmd(cmd) {
					if _, quit := msg.(tea.QuitMsg); quit {
						t.Fatal("a review left without a quit must return home")
					}
				}
				if next.(shellModel).tab != tabScan {
					t.Errorf("want the scan tab, got %d", next.(shellModel).tab)
				}
			})
		}},
		// Leaving review mentions the kept edits only when the draft holds
		// some — a look around that changed nothing has nothing to point at.
		{"ReviewNoteOnlyWithDraftEdits", func(t *testing.T) {
			leave := func(t *testing.T, withEdit bool) string {
				m := testShell(t)
				if withEdit {
					seedDraft(t, m.a.OutputDir(), vfs.Edit{Seq: 1, Op: vfs.OpRename, Node: 1, To: "x"})
				}
				m.screens[tabReview] = &probe{name: "review"}
				m.tab = tabReview
				next, _ := m.Update(tui.Leave{})
				return ansi.Strip(next.(shellModel).View())
			}
			if v := leave(t, false); strings.Contains(v, "Your edits are saved") {
				t.Errorf("no edits, yet the home screen says edits were kept:\n%s", v)
			}
			if v := leave(t, true); !strings.Contains(v, "Your edits are saved") {
				t.Errorf("draft edits, yet no note on the home screen:\n%s", v)
			}
		}},
		// every subcommand is the same shell opened on its own tab
		{"SubcommandStartsOpenTheirOwnTab", func(t *testing.T) {
			for _, tc := range []struct {
				name  string
				start shellStart
				want  tea.Msg
			}{
				{
					"scan",
					shellStart{tab: tabScan, paths: []string{"/pics"}},
					tui.StartScanMsg{Paths: []string{"/pics"}},
				},
				{"config", shellStart{tab: tabSettings}, openSettingsMsg{}},
				{"review", shellStart{tab: tabReview}, tui.OpenReviewMsg{}},
			} {
				m := testShell(t)
				m.start = tc.start
				msgs := flattenTeaCmd(m.startCmd())
				if !slices.ContainsFunc(msgs, func(got tea.Msg) bool {
					return reflect.DeepEqual(got, tc.want)
				}) {
					t.Errorf("%s: startCmd() = %v, want it to ask for %#v", tc.name, msgs, tc.want)
				}
			}
		}},
		// the getting-ready screen holds everything until the dependencies are
		// in, then the session starts on its tab; a give-up is the exit error
		{"GateHoldsUntilDepsReady", func(t *testing.T) {
			m := testShell(t)
			m.start = shellStart{tab: tabSettings}
			m.gate = tui.NewReadyModel()

			next, _ := m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
			if got := next.(shellModel); got.tab != tabScan || got.gate == nil {
				t.Errorf("shift+tab while getting ready moved to tab %d, want the gate kept", got.tab)
			}
			next, cmd := next.(shellModel).Update(depsDoneMsg{})
			if next.(shellModel).gate != nil {
				t.Error("gate still up after the dependencies are ready")
			}
			if !slices.ContainsFunc(flattenTeaCmd(cmd), func(got tea.Msg) bool { return got == openSettingsMsg{} }) {
				t.Error("lifting the gate must ask for the starting tab")
			}

			failed := testShell(t)
			failed.gate = tui.NewReadyModel()
			giveUp := errors.New("couldn't download locationDB")
			next, _ = failed.Update(depsDoneMsg{err: giveUp})
			if err := next.(shellModel).exitStatus(); !errors.Is(err, giveUp) {
				t.Errorf("exitStatus() = %v, want the dependency failure", err)
			}
		}},
		// …and the tab it asks for is the tab it lands on. Config is the one
		// the container opens itself; scan and review land via their own
		// ready/open messages, so all three are checked through Update.
		{"SubcommandStartsLandOnTheirOwnTab", func(t *testing.T) {
			for _, tc := range []struct {
				name string
				msg  tea.Msg
				want int
			}{
				{"config", openSettingsMsg{}, tabSettings},
				{"review", reviewOpenMsg{model: &probe{name: "review"}}, tabReview},
				{"scan", scanReadyMsg{paths: []string{"/pics"}}, tabScan},
			} {
				m := testShell(t)
				m.tab = tabSettings // somewhere else, so landing is observable
				next, _ := m.Update(tc.msg)
				if got := next.(shellModel).tab; got != tc.want {
					t.Errorf("%s: landed on tab %d, want %d", tc.name, got, tc.want)
				}
			}
		}},
		// A bare `wandersort` opens on the folder input and asks for nothing.
		{"BareStartOpensTheHomeScreenOnly", func(t *testing.T) {
			m := testShell(t)
			for _, msg := range flattenTeaCmd(m.startCmd()) {
				switch msg.(type) {
				case tui.StartScanMsg, openSettingsMsg, tui.OpenReviewMsg:
					t.Errorf("a bare start should open no tab, got %#v", msg)
				}
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, tt.fn)
	}
}

// leaveFrom pulls the hand-back a screen's key produced, so a test can feed
// it to the container the way the program would.
func leaveFrom(t *testing.T, cmd tea.Cmd) tui.Leave {
	t.Helper()
	for _, msg := range flattenTeaCmd(cmd) {
		if l, ok := msg.(tui.Leave); ok {
			return l
		}
	}
	t.Fatalf("no tui.Leave in %v", flattenTeaCmd(cmd))
	return tui.Leave{}
}

func assertQuits(t *testing.T, cmd tea.Cmd, what string) {
	t.Helper()
	for _, msg := range flattenTeaCmd(cmd) {
		if _, quit := msg.(tea.QuitMsg); quit {
			return
		}
	}
	t.Errorf("%s should quit the app, got %v", what, flattenTeaCmd(cmd))
}

func flattenTeaCmd(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, c := range batch {
			out = append(out, flattenTeaCmd(c)...)
		}
		return out
	}
	return []tea.Msg{msg}
}

// TestConfigSavedReplansOnlyOnAChange: a settings save re-plans at once,
// without asking, but *only* when the settings really moved — a trip through
// the wizard that lands back where it started must not throw away the plan or
// the review edits made against it.
func TestConfigSavedReplansOnlyOnAChange(t *testing.T) {
	for _, tc := range []struct {
		name       string
		change     func(*config.Settings)
		wantReplan bool
	}{
		{"net-zero edit — plan and edits kept", func(*config.Settings) {}, false},
		{"changed rules — re-planned", func(s *config.Settings) { s.Rules = []string{"device"} }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := testShell(t)
			if err := m.a.Open(context.Background()); err != nil {
				t.Fatal(err)
			}
			s := m.a.Settings()
			tc.change(&s)
			m.a.settingsToSave = &s
			open := &probe{name: "review"}
			m.screens[tabReview] = open

			// The Cmd is deliberately not run: it re-plans against the open
			// library, which this shell has no Deps for. Dropping the stale
			// review screen is the observable half, and the half a shift+tab
			// can race.
			cmd := m.settingsSaved("Settings saved.")
			if v := ansi.Strip(m.screens[tabScan].View()); !strings.Contains(v, "Settings saved") {
				t.Errorf("the save is only confirmed on the home screen, and it didn't say so:\n%s", v)
			}
			if tc.wantReplan {
				// The drop happens in settingsSaved itself, not inside the Cmd:
				// a shift+tab before the re-plan finishes must not find a screen
				// built over folder IDs that no longer exist.
				if m.screens[tabReview] != nil || !m.replanning() {
					t.Error("the stale review screen must be dropped and the plan shut before the re-plan runs")
				}
				return
			}
			if m.screens[tabReview] != open || m.replanning() || cmd == nil {
				t.Error("a save that changed nothing must not drop the open review or shut the plan")
			}
		})
	}
}

// A change to ignored folders alone keeps the Organise edits, so the receipt
// doesn't say they start over; a layout change does.
func TestConfigSavedSaysWhenEditsStartOver(t *testing.T) {
	for _, tc := range []struct {
		name      string
		change    func(*testing.T, *config.Settings)
		startOver bool
	}{
		{"an ignored folder", func(t *testing.T, s *config.Settings) {
			if _, err := s.IgnoreFolder(path.New(), t.TempDir()); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"the layout", func(_ *testing.T, s *config.Settings) { s.Rules = []string{"device"} }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := testShell(t)
			if err := m.a.Open(context.Background()); err != nil {
				t.Fatal(err)
			}
			draft := filepath.Join(m.a.OutputDir(), vfs.DraftFileName)
			if err := os.WriteFile(draft, []byte(`{"seq":1,"op":"drop"}`+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			s := m.a.Settings()
			tc.change(t, &s)
			m.a.settingsToSave = &s
			m.settingsSaved("Settings saved.") // its Cmd saves; only the receipt is under test
			v := ansi.Strip(m.screens[tabScan].View())
			if got := strings.Contains(v, "start over"); got != tc.startOver {
				t.Errorf("receipt says the edits start over: %v, want %v:\n%s", got, tc.startOver, v)
			}
		})
	}
}

// Cancelling one scan leaves the session's context alive for the next scan,
// review and download.
func TestScanCancelLeavesSessionAlive(t *testing.T) {
	a := &app{Session: library.New(testConfig(t), logger.NewNoopLogger(), nil)}
	session, cancel := context.WithCancel(context.Background())
	defer cancel()

	screen := a.newScanScreen(session, nil, false)
	screen.Update(tea.KeyMsg{Type: tea.KeyCtrlC})

	if err := session.Err(); err != nil {
		t.Errorf("session context = %v after a scan's ctrl+c, want alive", err)
	}
}

// seedDraft writes edits as the review's journal in dir, the way a review
// session left them, without needing a plan they apply to.
func seedDraft(t *testing.T, dir string, edits ...vfs.Edit) {
	t.Helper()
	var buf []byte
	for _, e := range edits {
		line, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		buf = append(append(buf, line...), '\n')
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, vfs.DraftFileName), buf, 0o644); err != nil {
		t.Fatal(err)
	}
}

// Organise on a folder that is no library shows there is nothing, and makes none.
func TestOrganiseMakesNoLibraryByLooking(t *testing.T) {
	m := testShell(t)
	cmd := m.openReview()
	if msg, ok := cmd().(reviewOpenMsg); !ok || !errors.Is(msg.err, vfs.ErrNothingNew) {
		t.Errorf("openReview = %#v, want ErrNothingNew", msg)
	}
	if m.a.LibraryExists() || m.a.DB() != nil {
		t.Error("looking made a library")
	}
}
