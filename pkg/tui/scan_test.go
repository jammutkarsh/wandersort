package tui

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/core/workflow"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// stubScreen is a minimal Tab that records what it was sent, standing in for
// a real screen the scan hands control to.
type stubScreen struct {
	view    string
	initCmd tea.Cmd
	msgs    []tea.Msg
}

func (s *stubScreen) Init() tea.Cmd { return s.initCmd }

func (s *stubScreen) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	s.msgs = append(s.msgs, msg)
	return s, nil
}

func (s *stubScreen) View() string { return s.view }

func (s *stubScreen) Busy() bool { return false }

func TestScanModel(t *testing.T) {
	reviewNext := func() (Tab, error) { return &stubScreen{view: "review"}, nil }

	tests := []struct {
		name string
		fn   func(t *testing.T)
	}{
		// A finished plan opens Organise; the review prefetched while the scan
		// ran is handed over unopened until then.
		{"PlanReadyOpensOrganise", func(t *testing.T) {
			m := NewScanModel(ScanConfig{ReviewNext: reviewNext})
			prefetched := &stubScreen{view: "review"}

			next, cmd := m.Update(reviewReadyMsg{model: prefetched})
			for _, msg := range flattenCmd(cmd) {
				if sm, ok := msg.(SwitchMsg); !ok || sm.Next != Tab(prefetched) || sm.Open {
					t.Errorf("the prefetch should be handed over unopened, got %#v", msg)
				}
			}
			_, cmd = next.(ScanModel).Update(scanDoneMsg{})
			if msgs := flattenCmd(cmd); len(msgs) != 1 || msgs[0] != (SwitchMsg{Next: prefetched, Open: true}) {
				t.Errorf("finishing = %#v, want Organise opened", msgs)
			}
		}},
		// Warnings keep the plan-ready question up, so they're read before Organise.
		{"WarningsKeepThePlanReadyScreen", func(t *testing.T) {
			m := NewScanModel(ScanConfig{ReviewNext: reviewNext})
			m.warnings = []string{"2 files couldn't be read"}
			next, _ := m.Update(reviewReadyMsg{model: &stubScreen{view: "review"}})
			next, cmd := next.(ScanModel).Update(scanDoneMsg{})
			if cmd != nil {
				t.Errorf("finishing with warnings must not switch, got %v", flattenCmd(cmd))
			}
			if v := ansi.Strip(next.View()); !strings.Contains(v, "Folders ready") || !strings.Contains(v, "Organise folders") || !strings.Contains(v, "couldn't be read") {
				t.Errorf("want the warnings and the plan-ready choice:\n%s", v)
			}
		}},
		// A scan that planned nothing to copy skips the plan-ready question and
		// sends the shell back to the folder list, whichever of the finish and
		// the review answer comes last.
		{"NothingNewSkipsThePlanReadyScreen", func(t *testing.T) {
			noNews := func(msgs []tea.Msg) bool {
				return len(msgs) == 1 && msgs[0] == (NothingNewMsg{Text: vfs.ErrNothingNew.Error()})
			}
			m := NewScanModel(ScanConfig{ReviewNext: reviewNext})
			next, cmd := m.Update(reviewReadyMsg{err: vfs.ErrNothingNew})
			if cmd != nil {
				t.Errorf("the scan is still running, got %v", flattenCmd(cmd))
			}
			_, cmd = next.(ScanModel).Update(scanDoneMsg{})
			if msgs := flattenCmd(cmd); !noNews(msgs) {
				t.Errorf("finishing after the review answered = %#v, want NothingNewMsg", msgs)
			}

			next, _ = m.Update(scanDoneMsg{})
			_, cmd = next.(ScanModel).Update(reviewReadyMsg{err: vfs.ErrNothingNew})
			if msgs := flattenCmd(cmd); !noNews(msgs) {
				t.Errorf("review answering after the finish = %#v, want NothingNewMsg", msgs)
			}
		}},
		// Warnings only the log has in full are counted in the footer, not the body.
		{"LogWarningsCountInTheFooter", func(t *testing.T) {
			m := NewScanModel(ScanConfig{LogPath: "logs/run.log"})
			m.logWarnings = 15
			if v := ansi.Strip(m.View()); !strings.Contains(v, "⚠ 15 problems noted while adding. Details: logs/run.log") {
				t.Errorf("want the warning count in the footer:\n%s", v)
			}
		}},
		{"ChoicesDoWhatTheySay", func(t *testing.T) {
			done := func() ScanModel {
				m := NewScanModel(ScanConfig{ReviewNext: reviewNext})
				next, _ := m.Update(reviewReadyMsg{model: &stubScreen{}})
				next, _ = next.(ScanModel).Update(scanDoneMsg{})
				return next.(ScanModel)
			}
			// pick presses what a click on the n-th choice presses
			pick := func(m ScanModel, n int) []tea.Msg {
				var model tea.Model = m
				for _, key := range append(MoveKeys(0, n), "enter") {
					var cmd tea.Cmd
					model, cmd = model.Update(KeyMsgFor(key))
					if key == "enter" {
						return flattenCmd(cmd)
					}
				}
				return nil
			}
			if msgs := pick(done(), 0); len(msgs) != 1 || msgs[0] != (OpenReviewMsg{}) {
				t.Errorf("first = %v, want OpenReviewMsg", msgs)
			}
			if msgs := pick(done(), 1); len(msgs) != 1 || msgs[0] != (OpenCopyMsg{}) {
				t.Errorf("second = %v, want OpenCopyMsg", msgs)
			}
			if msgs := pick(done(), 2); len(msgs) != 1 || msgs[0] != (Leave{}) {
				t.Errorf("third = %v, want a plain Leave (back to the folder input)", msgs)
			}
		}},
		// The review is built once the scan has returned, not when its plan
		// step ends: until then the scan holds the library and the
		// session refuses a review as busy.
		{"ReviewFetchedOnceTheScanReturns", func(t *testing.T) {
			m := NewScanModel(ScanConfig{ReviewNext: reviewNext})
			next, cmd := m.Update(scanStepMsg{workflow.Step{Phase: workflow.PhasePlan, Done: true}})
			m.events <- scanDoneMsg{}
			msg := cmd()
			if _, ok := msg.(scanDoneMsg); !ok {
				t.Fatalf("plan step done = %#v, want only the wait for the scan's end", msg)
			}
			_, cmd = next.(ScanModel).Update(msg)
			msgs := flattenCmd(cmd)
			if len(msgs) != 1 {
				t.Fatalf("scan returned = %#v, want the review fetched", msgs)
			}
			if _, ok := msgs[0].(reviewReadyMsg); !ok {
				t.Errorf("scan returned = %#v, want reviewReadyMsg", msgs[0])
			}
		}},
		// Picking the folders before the review lands opens them when it does.
		{"PickBeforePrefetchOpensOnArrival", func(t *testing.T) {
			m := NewScanModel(ScanConfig{ReviewNext: reviewNext})
			next, _ := m.Update(scanDoneMsg{})
			next, cmd := next.(ScanModel).Update(tea.KeyMsg{Type: tea.KeyEnter})
			if cmd != nil {
				t.Fatalf("nothing to open yet, got %v", flattenCmd(cmd))
			}
			if v := ansi.Strip(next.View()); !strings.Contains(v, "opening…") {
				t.Errorf("want the pick shown as opening:\n%s", v)
			}
			landed := &stubScreen{view: "review"}
			_, cmd = next.(ScanModel).Update(reviewReadyMsg{model: landed})
			msgs := flattenCmd(cmd)
			if len(msgs) != 1 || msgs[0] != (SwitchMsg{Next: landed, Open: true}) {
				t.Errorf("arrival should hand over and open, got %#v", msgs)
			}
		}},
		// Warn-once-then-act: the first ctrl+c cancels and says what that
		// costs, the second gives up on a pipeline that won't unwind. Without
		// the second, a wedged phase leaves the screen unquittable.
		{"SecondCtrlCQuitsAWedgedPipeline", func(t *testing.T) {
			cancelled := 0
			m := NewScanModel(ScanConfig{Cancel: func() { cancelled++ }})

			next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
			m = next.(ScanModel)
			if cmd != nil {
				t.Fatal("the first ctrl+c should cancel and wait, not quit")
			}
			if cancelled != 1 || m.state != scanCancelling {
				t.Fatalf("first ctrl+c should cancel the pipeline: calls=%d state=%v", cancelled, m.state)
			}
			if v := viewText(m.View()); !strings.Contains(v, "Stopping") || !strings.Contains(v, "quit now") {
				t.Errorf("want the stop note and the way to quit now:\n%s", v)
			}

			// The screen asks to end the session; it must not end the
			// program itself, which would take the other tabs with it.
			_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
			l, left := leaveOf(cmd)
			if !left || !l.Quit {
				t.Errorf("the second ctrl+c should ask to quit, got %v", flattenCmd(cmd))
			}
		}},
		// esc stops a running scan like ctrl+c, but a second esc is not a
		// quit: the shell reserves esc esc for an idle session.
		{"EscStopsARunningScanAndNeverQuits", func(t *testing.T) {
			cancelled := 0
			m := NewScanModel(ScanConfig{Cancel: func() { cancelled++ }})
			next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
			m = next.(ScanModel)
			if cmd != nil || cancelled != 1 || m.state != scanCancelling {
				t.Fatalf("esc should stop the scan: cmd=%v calls=%d state=%v", cmd, cancelled, m.state)
			}
			next, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
			if _, left := leaveOf(cmd); left || cancelled != 1 {
				t.Errorf("a second esc must not quit or cancel again: left=%v calls=%d", left, cancelled)
			}
			// unwound, it goes back to the folders
			next, cmd = next.Update(scanDoneMsg{err: context.Canceled})
			if !next.(ScanModel).Stopped() {
				t.Error("a scan stopped by esc doesn't count as stopped: its folders aren't listed again")
			}
			if cmd == nil {
				t.Fatal("a stopped scan stays on its screen")
			}
			if msg, ok := cmd().(NothingNewMsg); !ok {
				t.Errorf("a scan stopped by esc = %#v, want it back on Add", msg)
			}
		}},
		{"CtrlCEndsTheAppOnceTheScanUnwound", func(t *testing.T) {
			m := NewScanModel(ScanConfig{Cancel: func() {}})
			next, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
			_, cmd := next.Update(scanDoneMsg{err: context.Canceled})
			if l, left := leaveOf(cmd); !left || !l.Quit {
				t.Errorf("ctrl+c on a running scan: left=%v %+v, want a quit", left, l)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, tt.fn)
	}
}

// The scan screen shows one row per workflow phase and no others: a row with
// no phase behind it never gets an event and sits pending forever (the old
// Score row, after duplicate election moved into vfs).
func TestScanModelStagesMatchWorkflowPhases(t *testing.T) {
	var keys []string
	for _, s := range NewScanModel(ScanConfig{}).sl.stages {
		keys = append(keys, s.Key)
	}
	if want := []string{string(workflow.PhaseWalk), string(workflow.PhaseRead), string(workflow.PhasePlan)}; !slices.Equal(keys, want) {
		t.Errorf("stages = %v, want %v", keys, want)
	}
}

// A running scan shows the step's own words, then the file it is on and a bar
// that counts files that failed too, and each finished step what it did.
func TestScanModelDrawsTheScansProgress(t *testing.T) {
	var onStep func(workflow.Step)
	var onProgress func(workflow.Progress)
	var m tea.Model = NewScanModel(ScanConfig{Pipeline: func(step func(workflow.Step), progress func(workflow.Progress)) error {
		onStep, onProgress = step, progress
		return nil
	}})
	m, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	run := m.Init()().(tea.BatchMsg)[1]
	run()
	next := m.(ScanModel).next
	next() // the end, already reached: the steps below are what it would have said
	step := func(s workflow.Step) {
		onStep(s)
		m, _ = m.Update(next())
	}
	shows := func(when string, want ...string) {
		t.Helper()
		m, _ = m.Update(spinner.TickMsg{})
		v := viewText(m.View())
		for _, w := range want {
			if !strings.Contains(v, w) {
				t.Errorf("%s: want %q shown:\n%s", when, w, v)
			}
		}
	}

	step(workflow.Step{Phase: workflow.PhaseWalk, Text: "Finding your files…"})
	shows("walking", "Finding your files…")
	onProgress(workflow.Progress{Phase: workflow.PhaseWalk, Done: 2, File: "/card/b.jpg"})
	shows("a file found", "Finding your files…", "/card/b.jpg")
	step(workflow.Step{Phase: workflow.PhaseWalk, Done: true, Text: "Found 2 files"})
	step(workflow.Step{Phase: workflow.PhaseRead, Text: "Reading dates and places…"})
	shows("reading", "✓ Found 2 files", "Reading dates and places…")
	onProgress(workflow.Progress{Phase: workflow.PhaseRead, Total: 2, HugeVideos: 2, HugeBytes: 23 << 30})
	shows("nothing but long videos from the start", "0 / 2", "Reading 2 large videos (")
	onProgress(workflow.Progress{Phase: workflow.PhaseRead, Done: 1, Total: 2, File: "/card/b.jpg", HugeVideos: 1, HugeBytes: 23 << 30})
	shows("only a long video left", "1 / 2", "Reading 1 large video (")
	onProgress(workflow.Progress{Phase: workflow.PhaseRead, Done: 2, Total: 2, File: "/card/failed.jpg"})
	shows("the last file failed", "2 / 2", "/card/failed.jpg")
}
