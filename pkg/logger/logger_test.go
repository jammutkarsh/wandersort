package logger

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestNewWithConsoleReturnsWorkingLogger(t *testing.T) {
	l := New(nil)
	if _, ok := l.(*SlogAdapter); !ok {
		t.Fatalf("New(nil) should return a *SlogAdapter, got %T", l)
	}

	out := captureStderr(t, func() {
		l.Info("hello console", UserKey, true)
	})
	if !strings.Contains(out, "hello console") {
		t.Errorf("expected message on console, got %q", out)
	}
}

// readOnlyLog returns the contents of the single log file in dir.
func readOnlyLog(t *testing.T, dir string) string {
	t.Helper()
	logs := Recent(dir, 0)
	if len(logs) != 1 {
		t.Fatalf("want exactly one log file in %s, got %v", dir, logs)
	}
	data, err := os.ReadFile(logs[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestFileBuffersUntilPersist(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	f := NewFile(dir)
	t.Cleanup(func() { f.Close() }) // Windows can't remove an open file
	l := New(f)
	l.Debug("debug-only detail", "key", "value")

	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("an unpersisted run must write nothing, not even the folder (err %v)", err)
	}
	if f.Path() != "" {
		t.Errorf("Path() = %q before Persist, want empty", f.Path())
	}

	f.Persist()
	f.Persist() // idempotent: still one file
	l.Info("after persist")

	if filepath.Dir(f.Path()) != dir || !strings.Contains(f.Path(), fmt.Sprint(os.Getpid())) {
		t.Errorf("Path() = %q, want a file in %s named with this PID", f.Path(), dir)
	}
	got := readOnlyLog(t, dir)
	for _, want := range []string{"debug-only detail", `"key":"value"`, `"source"`, "after persist"} {
		if !strings.Contains(got, want) {
			t.Errorf("log missing %s, got %q", want, got)
		}
	}
}

func TestFilePersistsOnWarning(t *testing.T) {
	dir := t.TempDir()
	f := NewFile(dir)
	t.Cleanup(func() { f.Close() })
	l := New(f)
	l.Info("context before the problem")
	if len(Recent(dir, 0)) != 0 {
		t.Fatal("an info line must not persist the log")
	}
	l.Warn("something went wrong")
	got := readOnlyLog(t, dir)
	if !strings.Contains(got, "context before the problem") || !strings.Contains(got, "something went wrong") {
		t.Errorf("a warning must flush the buffered lines and itself, got %q", got)
	}
}

func TestFilePersistsPastBufferCap(t *testing.T) {
	dir := t.TempDir()
	f := NewFile(dir)
	t.Cleanup(func() { f.Close() })
	if _, err := f.Write(make([]byte, maxBuffered+1)); err != nil {
		t.Fatal(err)
	}
	if f.Path() == "" {
		t.Error("a buffer past maxBuffered must persist")
	}
}

func TestFilePersistPrunes(t *testing.T) {
	dir := t.TempDir()
	for i := range keepLogs + 5 {
		name := fmt.Sprintf("2026-01-01T10-00-%02dZ_1.log", i)
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// a page beside a pruned log goes with it; one beside a kept log stays
	prunedPage := filepath.Join(dir, "2026-01-01T10-00-00Z_1"+PageExt)
	keptPage := filepath.Join(dir, "2026-01-01T10-00-10Z_1"+PageExt)
	for _, p := range []string{prunedPage, keptPage} {
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	f := NewFile(dir)
	t.Cleanup(func() { f.Close() })
	f.Persist()
	if _, err := os.Stat(prunedPage); !os.IsNotExist(err) {
		t.Errorf("the pruned log's page is still there: %v", err)
	}
	if _, err := os.Stat(keptPage); err != nil {
		t.Errorf("a kept log's page was removed: %v", err)
	}

	got := Recent(dir, 0)
	if len(got) != keepLogs {
		t.Fatalf("after prune %d logs left, want %d", len(got), keepLogs)
	}
	if got[0] != f.Path() {
		t.Errorf("newest log = %s, want this run's %s", got[0], f.Path())
	}
	if want := fmt.Sprintf("2026-01-01T10-00-%02dZ_1.log", 6); filepath.Base(got[keepLogs-1]) != want {
		t.Errorf("oldest survivor = %s, want %s", filepath.Base(got[keepLogs-1]), want)
	}
	if _, err := os.Stat(filepath.Join(dir, "notes.txt")); err != nil {
		t.Errorf("non-log file must be left alone: %v", err)
	}
	if n := len(Recent(dir, 3)); n != 3 {
		t.Errorf("Recent(dir, 3) returned %d files", n)
	}
	if Recent(filepath.Join(dir, "missing"), 0) != nil {
		t.Error("Recent on a missing folder should be empty")
	}
}

// The full-screen interface hears warnings and errors only, each saying
// whether it is worded for the user; the file log has every line.
func TestNewTUIRoutesToSinkAndFile(t *testing.T) {
	dir := t.TempDir()
	f := NewFile(dir)
	t.Cleanup(func() { f.Close() })

	var events []Event
	l := NewTUI(f, func(e Event) { events = append(events, e) })
	l.Debug("only in the file")
	l.Info("a milestone", UserKey, true)
	l.Warn("low disk", "free", 1)
	l.Error("a folder is shut", UserKey, true)
	f.Persist()

	if want := []Event{{Message: "low disk"}, {Message: "a folder is shut", UserFacing: true}}; !slices.Equal(events, want) {
		t.Errorf("events = %+v, want %+v", events, want)
	}
	if !strings.Contains(readOnlyLog(t, dir), "only in the file") {
		t.Error("the file log misses a line the sink doesn't get")
	}
}
