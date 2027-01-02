package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/db"
	"github.com/jammutkarsh/wandersort/pkg/db/dbtest"
	"github.com/jammutkarsh/wandersort/pkg/install/installtest"
	"github.com/jammutkarsh/wandersort/pkg/location"
	"github.com/jammutkarsh/wandersort/pkg/logger"
	"github.com/jammutkarsh/wandersort/pkg/path"
)

func newTestWorkflow(t *testing.T) (*Workflow, *db.DB) {
	t.Helper()
	d := dbtest.New(t)
	cfg := &config.Configuration{
		Workers:   2,
		AppDBPath: filepath.Join(t.TempDir(), ".wandersort.db"),
	}
	wf := NewWorkflow(d, logger.NewNoopLogger(), cfg, Deps{})
	return wf, d
}

func TestWorkflowRunPhase(t *testing.T) {
	tests := []struct {
		name      string
		run       func(context.Context) (int, error)
		wantCount int
		wantErr   string
		wantIs    error
	}{
		{"success", func(context.Context) (int, error) { return 5, nil }, 5, "", nil},
		{
			"failure names the phase and keeps the cause",
			func(context.Context) (int, error) { return 0, errDiskFull },
			0, "metadata phase failed: disk full", errDiskFull,
		},
		{
			"cancellation stays visible to errors.Is",
			func(context.Context) (int, error) { return 0, context.Canceled },
			0, "pipeline cancelled during metadata phase: context canceled", context.Canceled,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wf, _ := newTestWorkflow(t)
			count, err := wf.run(context.Background(), workflowPhase{kind: workflowPhaseMetadata, starting: "Reading…", run: tt.run, summary: func(int) string { return "Read" }})
			if count != tt.wantCount {
				t.Errorf("count = %d, want %d", count, tt.wantCount)
			}
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("err = %v, want nil", err)
				}
				return
			}
			if err == nil || err.Error() != tt.wantErr {
				t.Errorf("err = %v, want %q", err, tt.wantErr)
			}
			if !errors.Is(err, tt.wantIs) {
				t.Errorf("errors.Is(err, %v) = false", tt.wantIs)
			}
		})
	}
}

var errDiskFull = errors.New("disk full")

func TestRunScanReturnsContextCanceledWithoutRunning(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	wf, _ := newTestWorkflow(t)

	res, err := wf.RunScan(ctx, []string{"/some/path"}, false)
	if res.Roots != nil {
		t.Errorf("roots: got %v, want nil", res.Roots)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err: got %v, want context.Canceled", err)
	}
}

// A scan root that is the library, holds it, or sits in it is refused before
// anything is walked; a sibling folder is fine.
func TestRunScanRefusesRootsOverlappingTheLibrary(t *testing.T) {
	base := t.TempDir()
	library := filepath.Join(base, "library")
	for _, d := range []string{"library/2024", "photos", "library-old"} {
		if err := os.MkdirAll(filepath.Join(base, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name    string
		root    string
		refused bool
	}{
		{"the library itself", library, true},
		{"a folder holding the library", base, true},
		{"a folder inside the library", filepath.Join(library, "2024"), true},
		{"a sibling whose name starts the same", filepath.Join(base, "library-old"), false},
	}
	d := dbtest.New(t)
	cfg := &config.Configuration{Workers: 1, AppDBPath: filepath.Join(library, ".wandersort.db")}
	wf := NewWorkflow(d, logger.NewNoopLogger(), cfg, Deps{})
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := CheckRoots(wf.path, wf.outputDir, config.Settings{}, []string{tt.root})
			if got := errors.Is(err, ErrOverlapsLibrary); got != tt.refused {
				t.Errorf("refused = %v (err %v), want %v", got, err, tt.refused)
			}
		})
	}

	// and RunScan asks before walking anything
	if _, err := wf.RunScan(context.Background(), []string{base}, false); !errors.Is(err, ErrOverlapsLibrary) {
		t.Errorf("RunScan over the library's parent = %v, want ErrOverlapsLibrary", err)
	}
}

// A scan root that is an ignored folder or sits in one is refused before
// anything is walked, naming the folder to stop ignoring, even beside a
// folder holding it; a folder holding an ignored one is scanned without it.
func TestRunScanRefusesRootsInIgnoredFolders(t *testing.T) {
	r := path.New()
	base, err := r.RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"photos/wallpapers/2024", "photos/wallpapers-old"} {
		if err := os.MkdirAll(filepath.Join(base, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	wallpapers := filepath.Join(base, "photos", "wallpapers")
	settings := config.DefaultSettings()
	if _, err := settings.IgnoreFolder(r, wallpapers); err != nil {
		t.Fatal(err)
	}
	photos := filepath.Join(base, "photos")
	tests := []struct {
		name    string
		roots   []string
		refused bool
	}{
		{"the ignored folder", []string{wallpapers}, true},
		{"a folder inside it", []string{filepath.Join(wallpapers, "2024")}, true},
		{"a folder holding it", []string{photos}, false},
		{"a sibling whose name starts the same", []string{filepath.Join(base, "photos", "wallpapers-old")}, false},
		{"the ignored folder beside one holding it", []string{photos, wallpapers}, true},
	}
	library := filepath.Join(base, "library")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := CheckRoots(r, library, settings, tt.roots)
			if got := errors.Is(err, ErrIgnoredFolder); got != tt.refused {
				t.Errorf("refused = %v (err %v), want %v", got, err, tt.refused)
			}
		})
	}

	shown := &path.Resolver{HomeDir: base}
	_, err = CheckRoots(shown, library, settings, []string{filepath.Join(wallpapers, "2024")})
	want := "photos/wallpapers/2024, in your home folder is inside photos/wallpapers, in your home folder, which is ignored; stop ignoring it to add it"
	if err == nil || err.Error() != filepath.FromSlash(want) {
		t.Errorf("message = %v, want %q", err, want)
	}

	// and RunScan asks the library's own settings before walking anything
	wf, d := newTestWorkflow(t)
	wf.deps.Exiftool = func(context.Context) (string, error) { return "", errors.New("a scan ran") }
	if err := config.SaveSettings(context.Background(), d, settings); err != nil {
		t.Fatal(err)
	}
	if _, err := wf.RunScan(context.Background(), []string{wallpapers}, false); !errors.Is(err, ErrIgnoredFolder) {
		t.Errorf("RunScan of an ignored folder = %v, want ErrIgnoredFolder", err)
	}
}

// TestWorkflowPhasesOrderAndMessages pins the phase pipeline order
// (scan→metadata→vfs) and that every phase kind has a start message —
// a phase with no entry in phaseMessageByKind silently falls back to the
// generic "Working…" line, which would go unnoticed without this check.
func TestWorkflowPhasesOrderAndMessages(t *testing.T) {
	wf, _ := newTestWorkflow(t)

	phases := wf.workflowPhases(&Result{Roots: []string{"/root"}}, false)

	wantKinds := []workflowPhaseKind{
		workflowPhaseScan, workflowPhaseMetadata, workflowPhaseVFS,
	}
	if len(phases) != len(wantKinds) {
		t.Fatalf("phase count: got %d, want %d", len(phases), len(wantKinds))
	}
	for i, k := range wantKinds {
		if phases[i].kind != k {
			t.Errorf("phase %d: got kind %q, want %q", i, phases[i].kind, k)
		}
		if phases[i].starting == "" {
			t.Errorf("phase %q has no start line", phases[i].kind)
		}
		if phases[i].summary == nil {
			t.Errorf("phase %q has no summary func", phases[i].kind)
		}
	}
}

// TestPhaseSummaryFormatting pins the exact wording of each phase's
// user-facing summary line — these are read by real users in the console/TUI,
// so a silent format change should fail a test, not just look different.
func TestPhaseSummaryFormatting(t *testing.T) {
	wf, _ := newTestWorkflow(t)
	phases := wf.workflowPhases(&Result{Roots: []string{"/root"}, Found: 3}, false)

	want := map[workflowPhaseKind]string{
		workflowPhaseScan:     "Found 3 files",
		workflowPhaseMetadata: "Read dates and places from 3 files",
		workflowPhaseVFS:      "Sorted 3 files into folders",
	}
	for _, p := range phases {
		got := p.summary(3)
		if got != want[p.kind] {
			t.Errorf("%s summary: got %q, want %q", p.kind, got, want[p.kind])
		}
	}

	// fewer planned than found says why the counts differ
	res := &Result{Roots: []string{"/root"}, Found: 5}
	vfsPhase := wf.workflowPhases(res, false)[2]
	if got, want := vfsPhase.summary(3), "Sorted 3 files into folders · 2 skipped: already in the library, duplicates or unreadable"; got != want {
		t.Errorf("vfs summary after a skip: got %q, want %q", got, want)
	}

	// files left out are neither skipped nor in the library, and are named
	res = &Result{Roots: []string{"/root"}, Found: 6, LeftOut: 2}
	vfsPhase = wf.workflowPhases(res, false)[2]
	if got, want := vfsPhase.summary(3), "Sorted 3 files into folders · 2 left out · 1 skipped: already in the library, duplicates or unreadable"; got != want {
		t.Errorf("vfs summary with files left out: got %q, want %q", got, want)
	}
	if got, want := vfsPhase.summary(4), "Sorted 4 files into folders · 2 left out"; got != want {
		t.Errorf("vfs summary with only files left out: got %q, want %q", got, want)
	}

	// more planned than found: earlier adds still wait to be copied
	res = &Result{Roots: []string{"/root"}, Found: 1}
	vfsPhase = wf.workflowPhases(res, false)[2]
	if got, want := vfsPhase.summary(3), "Sorted 3 files into folders, with files from earlier adds not copied yet"; got != want {
		t.Errorf("vfs summary over earlier adds: got %q, want %q", got, want)
	}
}

// TestMetadataPhaseWrapsExiftoolDepsError pins the "exiftool: %w" wrapping the
// metadata phase applies when the download dependency never became ready — the
// phase must fail rather than run metadata.New with an empty path.
func TestMetadataPhaseWrapsExiftoolDepsError(t *testing.T) {
	wf, _ := newTestWorkflow(t)
	wf.deps = Deps{
		Exiftool: func(context.Context) (string, error) { return "", errors.New("download failed") },
	}

	phases := wf.workflowPhases(&Result{Roots: []string{"/root"}}, false)
	var metaPhase *workflowPhase
	for i := range phases {
		if phases[i].kind == workflowPhaseMetadata {
			metaPhase = &phases[i]
		}
	}
	if metaPhase == nil {
		t.Fatal("no metadata phase found")
	}

	_, err := metaPhase.run(context.Background())
	if err == nil || err.Error() != "exiftool: download failed" {
		t.Errorf("got %v, want wrapped \"exiftool: download failed\"", err)
	}
}

// TestVFSPhaseWrapsLocationDepsError mirrors the metadata case for the vfs
// phase's "location resolver: %w" wrap.
func TestVFSPhaseWrapsLocationDepsError(t *testing.T) {
	wf, _ := newTestWorkflow(t)
	wf.deps = Deps{
		Location: func(context.Context) (*location.Resolver, error) { return nil, errors.New("download failed") },
	}

	phases := wf.workflowPhases(&Result{Roots: []string{"/root"}}, false)
	var vfsPhase *workflowPhase
	for i := range phases {
		if phases[i].kind == workflowPhaseVFS {
			vfsPhase = &phases[i]
		}
	}
	if vfsPhase == nil {
		t.Fatal("no vfs phase found")
	}

	_, err := vfsPhase.run(context.Background())
	if err == nil || err.Error() != "location resolver: download failed" {
		t.Errorf("got %v, want wrapped \"location resolver: download failed\"", err)
	}
}

// A save that lands after the workflow was built survives its plan step: the
// plan is built from, and keeps, the library's settings, not the workflow's copy.
func TestVFSPhaseKeepsSettingsSavedSinceItWasBuilt(t *testing.T) {
	ctx := context.Background()
	wf, d := newTestWorkflow(t)
	wf.deps = Deps{Location: func(context.Context) (*location.Resolver, error) { return nil, nil }}
	saved := config.DefaultSettings()
	saved.Rules = []string{"date"}
	if err := config.SaveSettings(ctx, d, saved); err != nil {
		t.Fatal(err)
	}

	for _, phase := range wf.workflowPhases(&Result{}, false) {
		if phase.kind != workflowPhaseVFS {
			continue
		}
		if _, err := phase.run(ctx); err != nil {
			t.Fatal(err)
		}
	}
	got, err := config.LoadSettings(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(saved) {
		t.Errorf("library settings after a scan = %v, want the saved %v", got.Rules, saved.Rules)
	}
}

// A copy-as-is rule is saved with the library, so every scan's plan step puts
// the folder's files there again, new files included: unlike a one-off
// Organise edit, which the next scan's plan replaces.
func TestFolderRuleSurvivesARescan(t *testing.T) {
	ctx := context.Background()
	wf, d := newTestWorkflow(t)
	wf.deps = Deps{Location: func(context.Context) (*location.Resolver, error) { return nil, nil }}
	saved := config.DefaultSettings()
	saved.FolderRules = []config.FolderRule{{Source: "/drive/walls", SendTo: "Wallpapers"}}
	if err := config.SaveSettings(ctx, d, saved); err != nil {
		t.Fatal(err)
	}
	wf.rules = saved // as RunScan resolves them; no such folder here
	scan := func() {
		t.Helper()
		for _, phase := range wf.workflowPhases(&Result{}, false) {
			if phase.kind != workflowPhaseVFS {
				continue
			}
			if _, err := phase.run(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}

	dbtest.SeedFile(t, d, 1, "/drive/walls", "IMG_0001.JPG", 10)
	dbtest.SeedHash(t, d, 1, "a")
	scan()
	dbtest.SeedFile(t, d, 2, "/drive/walls/2019", "IMG_0002.JPG", 10)
	dbtest.SeedHash(t, d, 2, "b")
	scan()

	var targets []string
	if err := d.SQL.SelectContext(ctx, &targets, `SELECT target_path FROM virtual_fs_entries ORDER BY file_id`); err != nil {
		t.Fatal(err)
	}
	want := []string{"Wallpapers/IMG_0001.JPG", "Wallpapers/2019/IMG_0002.JPG"}
	if !slices.Equal(targets, want) {
		t.Errorf("targets after a re-scan = %v, want %v", targets, want)
	}
}

// A caller hears every step start and end, in order, with what to say.
func TestScanReportsItsSteps(t *testing.T) {
	exiftool := installtest.Exiftool(t)
	wf, _ := newTestWorkflow(t)
	var phases []Phase
	var texts []string
	var read atomic.Int64
	wf.deps = Deps{
		Exiftool: func(context.Context) (string, error) { return exiftool, nil },
		Location: func(context.Context) (*location.Resolver, error) { return nil, nil },
		OnStep: func(s Step) {
			if s.Done != (len(phases)%2 == 1) {
				t.Errorf("step %d = %+v, want each to start, then end", len(phases), s)
			}
			phases, texts = append(phases, s.Phase), append(texts, s.Text)
		},
		OnProgress: func(p Progress) {
			ofRead := p.Phase == PhaseRead && p.File != "" // not the start of the read
			if (p.Content != "") != ofRead {
				t.Errorf("progress %+v; want the content of a file read, and only then", p)
			}
			if ofRead {
				read.Add(1)
			}
		},
	}
	dir := t.TempDir()
	for _, name := range []string{"a.jpg", "a.aae", "b.dng", "c.mov"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := wf.RunScan(context.Background(), []string{dir}, false); err != nil {
		t.Fatal(err)
	}
	if n := read.Load(); n != 4 {
		t.Errorf("heard of %d files read, want 4", n)
	}
	if want := []Phase{PhaseWalk, PhaseWalk, PhaseRead, PhaseRead, PhasePlan, PhasePlan}; !slices.Equal(phases, want) {
		t.Errorf("steps = %v, want %v", phases, want)
	}
	if slices.Contains(texts, "") {
		t.Errorf("a step says nothing: %q", texts)
	}
}

// A stop once the plan is made comes too late: the scan finished, and its
// result counts what waits.
func TestAStopAfterThePlanStillFinishes(t *testing.T) {
	exiftool := installtest.Exiftool(t)
	wf, d := newTestWorkflow(t)
	photos := t.TempDir()
	for _, name := range []string{"IMG_0001.JPG", "IMG_0001.AAE"} {
		if err := os.WriteFile(filepath.Join(photos, name), []byte("bytes of "+name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dbtest.SeedFile(t, d, 1, "/unplugged", "IMG_0002.JPG", 1) // from an earlier scan, never read
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	wf.deps = Deps{
		Exiftool: func(context.Context) (string, error) { return exiftool, nil },
		Location: func(context.Context) (*location.Resolver, error) { return nil, nil },
		OnStep: func(s Step) {
			if s.Phase == PhasePlan && s.Done {
				stop()
			}
		},
	}
	res, err := wf.RunScan(ctx, []string{photos}, false)
	if err != nil || ctx.Err() == nil {
		t.Fatalf("scan stopped (%v) once its plan was made = %v, want it finished", ctx.Err(), err)
	}
	if res.Pending != 2 || res.Sidecars != 1 || res.LeftBehind != 1 {
		t.Errorf("pending %d, sidecars %d, left behind %d; want 2, 1 and 1", res.Pending, res.Sidecars, res.LeftBehind)
	}
}

// A scan never says a file left out is already in the library: people wipe a
// card on that. It counts those found under its own folders, each copy and
// companion, and one the library does hold as what it is.
func TestAScanCountsWhatIsLeftOut(t *testing.T) {
	ctx := context.Background()
	exiftool := installtest.Exiftool(t)
	wf, d := newTestWorkflow(t)
	card, other := t.TempDir(), t.TempDir()
	write := func(dir, name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(card, "IMG_1.JPG", "blurry")
	write(card, "IMG_1.MOV", "its video")
	write(card, "beach.JPG", "beach")
	write(other, "IMG_9.JPG", "also blurry")
	var said string
	wf.deps = Deps{
		Exiftool: func(context.Context) (string, error) { return exiftool, nil },
		Location: func(context.Context) (*location.Resolver, error) { return nil, nil },
		OnStep: func(s Step) {
			if s.Phase == PhasePlan && s.Done {
				said = s.Text
			}
		},
	}
	scan := func(dirs ...string) Result {
		t.Helper()
		res, err := wf.RunScan(ctx, dirs, false)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := scan(card, other); res.LeftOut != 0 || res.Planned != 4 {
		t.Fatalf("first scan: %d left out, %d planned; want 0 and 4", res.LeftOut, res.Planned)
	}
	var blurry []string
	if err := d.SQL.Select(&blurry, `SELECT fm.file_hash FROM file_metadata fm JOIN file_registry fr ON fr.id = fm.file_id
		WHERE fr.file_name IN ('IMG_1.JPG', 'IMG_9.JPG')`); err != nil {
		t.Fatal(err)
	}
	if _, err := vfs.LeaveOut(ctx, d, nil, blurry, "Blurry"); err != nil {
		t.Fatal(err)
	}
	if res := scan(card); res.Found != 3 || res.LeftOut != 2 || res.Planned != 1 || res.Pending != 1 {
		t.Errorf("the card again = %d found, %d left out, %d planned, %d pending; want 3, 2, 1 and 1", res.Found, res.LeftOut, res.Planned, res.Pending)
	}
	if !strings.HasPrefix(said, "Sorted 1 file into folders · 2 left out") || strings.Contains(said, "already in the library") {
		t.Errorf("the scan says %q", said)
	}

	// the library holds the photo after all: its copy on the card is safe to
	// lose, and its video is copied to it
	if _, err := d.SQL.Exec(`INSERT INTO file_registry (id, file_dir, file_name, file_size, file_modified_at, file_extension, media_type, discovered_at, last_seen_at, placed)
		VALUES (900, '2024', 'IMG_1.JPG', 6, 'm', '.JPG', 'IMAGE', 'd', 's', 1);
		INSERT INTO file_metadata (file_id, file_hash, file_sha256) SELECT 900, fm.file_hash, fm.file_sha256
		FROM file_metadata fm JOIN file_registry fr ON fr.id = fm.file_id WHERE fr.file_name = 'IMG_1.JPG' AND fr.placed = 0`); err != nil {
		t.Fatal(err)
	}
	if res := scan(card); res.LeftOut != 0 || res.Planned != 2 || !strings.Contains(said, "Sorted 2 files into folders · 1 skipped: already in the library") {
		t.Errorf("with the photo in the library: %d left out, %d planned, says %q; want none and 2", res.LeftOut, res.Planned, said)
	}
}

// The log of a scan says what was found and skipped in counts: it takes no
// more lines for many files than for a few, so a big drive doesn't fill it.
func TestAScansLogDoesNotGrowWithItsFiles(t *testing.T) {
	exiftool := installtest.Exiftool(t)
	lines := func(files int) int {
		t.Helper()
		photos := t.TempDir()
		for i := range files {
			for _, name := range []string{"IMG_%d.JPG", "notes_%d.txt", "._IMG_%d.JPG"} {
				name = fmt.Sprintf(name, i)
				if err := os.WriteFile(filepath.Join(photos, name), []byte("bytes of "+name), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(photos, fmt.Sprintf("empty_%d.JPG", i)), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		logs := logger.NewFile(t.TempDir())
		t.Cleanup(func() { logs.Close() }) // Windows can't remove an open file
		cfg := &config.Configuration{Workers: 2, AppDBPath: filepath.Join(t.TempDir(), ".wandersort.db")}
		wf := NewWorkflow(dbtest.New(t), logger.NewTUI(logs, func(logger.Event) {}), cfg, Deps{
			Exiftool: func(context.Context) (string, error) { return exiftool, nil },
			Location: func(context.Context) (*location.Resolver, error) { return nil, nil },
		})
		if res, err := wf.RunScan(context.Background(), []string{photos}, false); err != nil || res.Read != files {
			t.Fatalf("read %d files (%v), want %d", res.Read, err, files)
		}
		logs.Persist()
		log, err := os.ReadFile(logs.Path())
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(log), "\n")
	}
	if few, many := lines(2), lines(20); many != few {
		t.Errorf("the log took %d lines for 2 photos and %d for 20", few, many)
	}
}

// A scan with nothing but long videos to read says so before the first one ends.
func TestAScanSaysOnlyLongVideosAreLeft(t *testing.T) {
	exiftool := installtest.Exiftool(t)
	wf, d := newTestWorkflow(t)
	for i, name := range []string{"a.mov", "b.mov"} { // found by an earlier scan, so no gigabytes are written here
		dbtest.SeedFile(t, d, int64(i+1), "/unplugged", name, 2_000_000_000)
	}
	if _, err := d.SQL.Exec(`UPDATE file_registry SET media_type = ?`, classifier.MediaTypeVideo); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var said []string
	wf.deps = Deps{
		Exiftool: func(context.Context) (string, error) { return exiftool, nil },
		Location: func(context.Context) (*location.Resolver, error) { return nil, nil },
		OnProgress: func(p Progress) {
			mu.Lock()
			defer mu.Unlock()
			if p.Phase == PhaseRead {
				said = append(said, p.OnlyHugeLeft())
			}
		},
	}
	if _, err := wf.RunScan(context.Background(), []string{t.TempDir()}, false); err != nil {
		t.Fatal(err)
	}
	if want := "Reading 2 large videos (4.0 GB)"; len(said) != 3 || said[0] != want {
		t.Errorf("said while reading = %q, want %q first, then once for each video", said, want)
	}
}

// What is read is named only once nothing but long videos is left.
func TestOnlyHugeLeft(t *testing.T) {
	for _, tc := range []struct {
		p    Progress
		want string
	}{
		{Progress{Done: 5, Total: 10, HugeVideos: 2, HugeBytes: 23 << 30}, ""},
		{Progress{Done: 8, Total: 10, HugeVideos: 2, HugeBytes: 23_400_000_000}, "Reading 2 large videos (23 GB)"},
		{Progress{Done: 9, Total: 10, HugeVideos: 1, HugeBytes: 3_000_000_000}, "Reading 1 large video (3.0 GB)"},
		{Progress{Done: 0, Total: 1, HugeVideos: 1, HugeBytes: 3_000_000_000}, "Reading 1 large video (3.0 GB)"}, // as the read starts
		{Progress{Done: 10, Total: 10}, ""},
		{Progress{Phase: PhaseWalk, Done: 10}, ""},
	} {
		if got := tc.p.OnlyHugeLeft(); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.p, got, tc.want)
		}
	}
}
