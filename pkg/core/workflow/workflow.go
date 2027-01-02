package workflow

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/core/execute"
	"github.com/jammutkarsh/wandersort/pkg/core/metadata"
	"github.com/jammutkarsh/wandersort/pkg/core/scanner"
	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/db"
	"github.com/jammutkarsh/wandersort/pkg/human"
	"github.com/jammutkarsh/wandersort/pkg/location"
	"github.com/jammutkarsh/wandersort/pkg/logger"
	"github.com/jammutkarsh/wandersort/pkg/path"
	"github.com/jammutkarsh/wandersort/pkg/volume"
)

// Deps supplies what a scan needs from its caller: the two downloadable
// dependencies, blocking until each is ready, and where progress goes.
type Deps struct {
	Exiftool func(context.Context) (string, error)             // path to the exiftool binary
	Location func(context.Context) (*location.Resolver, error) // open geonames resolver
	// OnProgress, when set, hears each file walked and read, several at once from
	// the scan's own goroutines, and the plan step starting. With files to read,
	// it first hears the read start: one event with no File, before any worker's.
	// It is called for every file read, by the worker that read it and before that
	// worker takes its next file: work on the file done there finds it still in
	// memory, and holds up that worker alone. Else it must not block.
	OnProgress func(Progress)
	// OnStep, when set, hears each step start and, once it succeeded, end, in
	// order; the scan waits for it.
	OnStep func(Step)
	// Spell looks a rule's folder up on disk (config.Settings.Resolved); nil
	// is config.DiskSpelling. A test's stub may hang as a network share does.
	Spell config.Spell
}

// Phase names a step of a scan.
type Phase string

const (
	PhaseWalk Phase = "walk" // finding files; Total is unknown (0)
	PhaseRead Phase = "read" // hashing and reading each file's metadata
	// PhasePlan is sorting into folders, heard once as it starts (Done and
	// Total 0); the scan returns when it ends.
	PhasePlan Phase = "plan"
)

// Progress is how far a scan's step has got.
type Progress struct {
	Phase       Phase
	Done, Total int
	// File is the source path of the file just found or read, one that could
	// not be read too; "" as PhaseRead starts (Done 0) and in PhasePlan
	File string
	// Photo is File when it is a photo that was read, else ""
	Photo string
	// Content is File's content (library.LibraryFile.Content) when it was read, a
	// photo or any other; "" when it wasn't: found only, failed, or read by an
	// earlier scan and only asked for its Live Photo id
	Content string
	// HugeVideos are the long videos still to read, and HugeBytes their size
	// together (see OnlyHugeLeft)
	HugeVideos int
	HugeBytes  int64
}

// OnlyHugeLeft says what is being read once only long videos are left, when the
// count of files stands still for minutes; "" before that.
func (p Progress) OnlyHugeLeft() string {
	if p.HugeVideos == 0 || p.Total-p.Done > p.HugeVideos {
		return ""
	}
	return fmt.Sprintf("Reading %s (%s)", human.Plural(p.HugeVideos, "large video", "large videos"), volume.HumanBytes(uint64(p.HugeBytes)))
}

// Step is a step of a scan starting or, with Done, ended.
type Step struct {
	Phase Phase
	Done  bool
	// Text says what the step is about to do or, with Done, what it did
	Text string
}

// ErrOverlapsLibrary means a folder to scan is, holds, or sits inside the
// library.
var ErrOverlapsLibrary = errors.New("overlaps the library")

// ErrIgnoredFolder means a folder to scan is one the library ignores, or sits
// inside one.
var ErrIgnoredFolder = errors.New("is ignored")

// Workflow orchestrates the phases of one scan.
type Workflow struct {
	log    logger.Logger
	deps   Deps
	db     *db.DB
	appCfg *config.Configuration

	/* Utilities */
	path *path.Resolver

	scanner   *scanner.Scanner
	outputDir string
	// rules is the library's folder rules as RunScan resolved them
	rules config.Settings
	// lastScan is the number of the scan before this one (last_seen_scan)
	lastScan int64

	workers int
}

type workflowPhase struct {
	run func(ctx context.Context) (int, error)
	// summary is the phase's one user-facing success line; elapsed time is
	// appended to it
	summary func(count int) string
	kind    workflowPhaseKind
	step    Phase
	// starting says what the phase is about to do
	starting string
}

type workflowPhaseKind string

const (
	workflowPhaseScan workflowPhaseKind = "scan"
	// hashing and EXIF are one phase: reading each file twice cost a second
	// trip to disk once the page cache had evicted it (see pkg/core/metadata)
	workflowPhaseMetadata workflowPhaseKind = "metadata"
	// electing one copy of each duplicate is not a phase of its own: it is a
	// pure function of the rows the vfs phase already loads (see vfs/elect.go)
	workflowPhaseVFS workflowPhaseKind = "vfs"
)

func NewWorkflow(db *db.DB, log logger.Logger, cfg *config.Configuration, deps Deps) *Workflow {
	vfsCfg := vfs.ConfigFor(cfg)
	// show the output folder and rules up front: they come from flags/history
	// and the library's settings
	rules := "none (flat Year/Month)"
	if len(vfsCfg.Rules) > 0 {
		rules = strings.Join(vfsCfg.Rules, ", ")
	}
	log.Info("Pipeline configured",
		"workers", cfg.Workers,
		"output", filepath.Dir(cfg.AppDBPath),
		"rules", "Year/Month/"+rules)
	return &Workflow{
		db:        db,
		deps:      deps,
		appCfg:    cfg,
		scanner:   newScanner(db, log, cfg.Workers, deps.OnProgress),
		workers:   cfg.Workers,
		log:       log,
		path:      path.New(),
		outputDir: filepath.Dir(cfg.AppDBPath),
	}
}

// newScanner is a scanner that reports each file walked to onProgress, if set.
func newScanner(db *db.DB, log logger.Logger, workers int, onProgress func(Progress)) *scanner.Scanner {
	s := scanner.New(db, log, workers)
	if onProgress != nil {
		s.Progress = func(found int, file string) { onProgress(Progress{Phase: PhaseWalk, Done: found, File: file}) }
	}
	return s
}

// Result is what one scan did, and what waits in the library once it ended.
type Result struct {
	Roots   []string
	Found   int // files the walk saw
	Read    int // files hashed and read this run
	Planned int // files the plan proposes a place for
	// Unseen is every folder the walk could not open and file it could not
	// look at: nothing in them was added.
	Unseen []string
	// Ignored is every folder the walk skipped because the library ignores
	// it: nothing in them was added.
	Ignored []string
	// NotRead is every file found under Roots that could not be read, one that
	// already failed in an earlier scan too, as full paths: not in the plan. A
	// stopped scan lists those it knows of.
	NotRead []string
	// LeftOut is how many of Found the library leaves out, so no copy brings them
	// in: every copy of a content left out, the other photos of its shot, and the
	// Live Photo videos and sidecars that go with them, but none the library
	// already holds. It is no part of Planned or Pending; Found less LeftOut and
	// less what the plan takes from Roots is what is already in the library, a
	// duplicate or unread. Zero unless the plan was made.
	LeftOut int

	// The counts below are of the whole library, whatever folder each file
	// came from; zero unless the scan finished.

	Pending    int // files a copy would bring in now, Sidecars included
	Sidecars   int // how many of Pending are edit files travelling with a photo
	LeftBehind int // files no scan could read (execute.LeftBehind)
}

// RunScan runs the pipeline over paths (nested roots pruned); a stop wraps
// context.Canceled. Front ends call library.Session.Scan, which runs it as the library's one job.
func (wf *Workflow) RunScan(ctx context.Context, paths []string, force bool) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	// the library's own, not the copy this workflow was built with
	settings, err := config.LoadSettings(ctx, wf.db)
	if err != nil {
		return Result{}, err
	}
	// looked up on disk once for the whole scan: the walk and the plan match by it
	spell := wf.deps.Spell
	if spell == nil {
		spell = config.DiskSpelling
	}
	wf.rules = settings.Resolved(ctx, wf.db, spell)
	roots, err := CheckRoots(wf.path, wf.outputDir, wf.rules, paths)
	if err != nil {
		wf.log.Warn("Invalid scan roots", "error", err)
		return Result{}, err
	}

	storedPaths := make([]string, 0, len(roots))
	for _, p := range roots {
		storedPaths = append(storedPaths, wf.path.RelativeToHome(p))
	}
	wf.log.Info("Starting scan", "paths", storedPaths)

	// the walk stamps every file it finds with a higher number
	if err := wf.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(last_seen_scan), 0) FROM file_registry`).Scan(&wf.lastScan); err != nil {
		return Result{}, fmt.Errorf("number of the last scan: %w", err)
	}
	res := Result{Roots: roots}
	err = wf.runPhases(ctx, &res, force)
	if err == nil {
		// the plan is made and reported: a stop from here on comes too late to undo it
		err = wf.countWaiting(context.WithoutCancel(ctx), &res)
	}
	// a stopped scan's ctx is over, and its last failures may still be queued
	flushErr := wf.db.Writer.Flush()
	notRead, listErr := metadata.NotRead(context.WithoutCancel(ctx), wf.db, wf.lastScan)
	res.NotRead = notRead
	if err != nil {
		if missed := errors.Join(flushErr, listErr); missed != nil {
			wf.log.Warn("Could not list every file that wasn't read", "error", missed)
		}
		wf.log.Error("Pipeline finished", "error", err)
		return res, err
	}
	if err := errors.Join(flushErr, listErr); err != nil {
		return res, err
	}
	wf.log.Info("Pipeline finished")
	return res, nil
}

// countWaiting fills in res's counts of the whole library.
func (wf *Workflow) countWaiting(ctx context.Context, res *Result) (err error) {
	if res.Pending, _, err = execute.Pending(ctx, wf.db); err != nil {
		return err
	}
	if res.Sidecars, err = execute.PendingSidecars(ctx, wf.db); err != nil {
		return err
	}
	left, err := execute.LeftBehind(ctx, wf.db)
	res.LeftBehind = len(left)
	return err
}

// CheckRoots is the folders a scan of paths walks (nested ones pruned), or why
// it can't: a folder that is the library, holds it, or sits in it, or one that
// settings ignore, asked for alone or beside a folder holding it. The library
// folder need not exist yet, so a scan is refused before one is made.
func CheckRoots(r *path.Resolver, outputDir string, settings config.Settings, paths []string) ([]string, error) {
	// every folder asked for, before nested ones are pruned
	for _, p := range paths {
		dir, err := r.RealPath(filepath.Clean(p))
		if err != nil {
			continue // ReduceRoots says why
		}
		if folder, ignored := settings.IgnoredFolder(dir); ignored {
			shown := r.Friendly(path.FromSourcePath(folder))
			if path.ToSourcePath(dir) != folder {
				shown = r.Friendly(dir) + " is inside " + shown + ", which"
			}
			return nil, fmt.Errorf("%s %w; stop ignoring it to add it", shown, ErrIgnoredFolder)
		}
	}
	roots, err := path.ReduceRoots(r, paths)
	if err != nil {
		return nil, err
	}
	library, err := r.RealOrPlanned(outputDir)
	if err != nil {
		return nil, fmt.Errorf("resolve library folder: %w", err)
	}
	for _, root := range roots {
		if path.Overlaps(root, library) {
			return nil, fmt.Errorf("%s %w; pick another folder", r.RelativeToHome(root), ErrOverlapsLibrary)
		}
	}
	return roots, nil
}

// runPhases runs the phases in order and stops at the first that fails.
func (wf *Workflow) runPhases(ctx context.Context, res *Result, force bool) error {
	wf.log.Info("Workflow started", "phases", "scanning → reading → organizing")
	counts := map[workflowPhaseKind]*int{
		workflowPhaseScan:     &res.Found,
		workflowPhaseMetadata: &res.Read,
		workflowPhaseVFS:      &res.Planned,
	}
	for _, phase := range wf.workflowPhases(res, force) {
		n, err := wf.run(ctx, phase)
		*counts[phase.kind] = n
		if err != nil {
			return err
		}
	}
	// last thing before the run is done, so it sits next to the "review"
	// hint; the same check execute refuses on, so the two never disagree
	var full *execute.NotEnoughSpaceError
	if err := execute.CheckFits(ctx, wf.db, wf.outputDir); errors.As(err, &full) {
		wf.log.Warn(fmt.Sprintf("Library drive may be too small: the plan needs %s, %s free",
			volume.HumanBytes(full.Needed), volume.HumanBytes(full.Free)), logger.UserKey, true)
	} else if err != nil {
		wf.log.Warn("Could not check the output volume's free space", "error", err)
	}
	return nil
}

func (wf *Workflow) workflowPhases(res *Result, force bool) []workflowPhase {
	paths := res.Roots
	return []workflowPhase{
		{
			kind:     workflowPhaseScan,
			step:     PhaseWalk,
			starting: "Finding your files…",
			run: func(ctx context.Context) (int, error) {
				var mu sync.Mutex // roots are walked at once
				wf.scanner.Unseen = func(p string) {
					mu.Lock()
					defer mu.Unlock()
					res.Unseen = append(res.Unseen, p)
				}
				wf.scanner.Ignored = func(p string) {
					mu.Lock()
					defer mu.Unlock()
					res.Ignored = append(res.Ignored, p)
				}
				n, err := wf.scanner.Run(ctx, paths, force, wf.rules)
				if len(res.Unseen) > 0 {
					slices.Sort(res.Unseen)
					more := ""
					if rest := len(res.Unseen) - 1; rest > 0 {
						more = fmt.Sprintf(" and %s more", human.Count(rest))
					}
					wf.log.Warn(fmt.Sprintf("Couldn't open %s%s, so nothing in there was added. Keep it, fix its permissions, and add again.",
						wf.path.RelativeToHome(res.Unseen[0]), more), logger.UserKey, true, "unopened", len(res.Unseen))
				}
				if len(res.Ignored) > 0 {
					slices.Sort(res.Ignored)
					more := ""
					if rest := len(res.Ignored) - 1; rest > 0 {
						more = fmt.Sprintf(" and %s more", human.Count(rest))
					}
					// said every time: the rule names a path, and another card mounted there is skipped too
					wf.log.Warn(fmt.Sprintf("Skipped %s%s, which the library ignores: nothing in there was added.",
						wf.path.RelativeToHome(res.Ignored[0]), more), logger.UserKey, true, "ignored", len(res.Ignored))
				}
				return n, err
			},
			summary: func(count int) string { return "Found " + human.Plural(count, "file", "files") },
		},
		{
			kind:     workflowPhaseMetadata,
			step:     PhaseRead,
			starting: "Reading dates and places…",
			run: func(ctx context.Context) (int, error) {
				// blocks here (not at construction) if exiftool is still
				// downloading — the walk has already run meanwhile
				exiftoolPath, err := wf.deps.Exiftool(ctx)
				if err != nil {
					return 0, fmt.Errorf("exiftool: %w", err)
				}
				extractor, err := metadata.New(wf.db, wf.log, exiftoolPath, wf.workers)
				if err != nil {
					return 0, err
				}
				extractor.LastScan = wf.lastScan
				if on := wf.deps.OnProgress; on != nil {
					extractor.Progress = func(h metadata.Handled) {
						on(Progress{
							Phase: PhaseRead, Done: h.Done, Total: h.Total, File: h.File, Photo: h.Photo, Content: h.Content,
							HugeVideos: h.HugeVideos, HugeBytes: h.HugeBytes,
						})
					}
				}
				return extractor.Run(ctx)
			},
			summary: func(count int) string { return "Read dates and places from " + human.Plural(count, "file", "files") },
		},
		{
			kind:     workflowPhaseVFS,
			step:     PhasePlan,
			starting: "Sorting into folders…",
			run: func(ctx context.Context) (int, error) {
				resolver, err := wf.deps.Location(ctx)
				if err != nil {
					return 0, fmt.Errorf("location resolver: %w", err)
				}
				// the library's settings now, not the copy this workflow was
				// built with: a save that landed since must not be undone
				settings, err := config.LoadSettings(ctx, wf.db)
				if err != nil {
					return 0, err
				}
				cfg := *wf.appCfg
				cfg.Settings = settings
				if on := wf.deps.OnProgress; on != nil {
					on(Progress{Phase: PhasePlan})
				}
				count, err := vfs.Propose(ctx, wf.db, resolver, &cfg, wf.rules.FolderRules, wf.log, nil)
				if err != nil {
					return count, err
				}
				// the plan is made: a stop now comes too late to undo it
				res.LeftOut, err = vfs.LeftOutFound(context.WithoutCancel(ctx), wf.db, wf.lastScan)
				return count, err
			},
			summary: func(count int) string {
				s := "Sorted " + human.Plural(count, "file", "files") + " into folders"
				if res.LeftOut > 0 {
					s += fmt.Sprintf(" · %d left out", res.LeftOut)
				}
				// found counts this run's folders, planned the whole library: either
				// side larger needs a word, or the counts read as a mistake
				switch skipped := res.Found - res.LeftOut - count; {
				case skipped > 0:
					s += fmt.Sprintf(" · %d skipped: already in the library, duplicates or unreadable", skipped)
				case skipped < 0:
					s += ", with files from earlier adds not copied yet"
				}
				return s
			},
		},
	}
}

// run executes one phase, logging and reporting its start and end. The error
// names the phase and wraps the cause, so context.Canceled stays visible to
// errors.Is.
func (wf *Workflow) run(ctx context.Context, phase workflowPhase) (int, error) {
	report := func(done bool, text string) {
		if wf.deps.OnStep != nil {
			wf.deps.OnStep(Step{Phase: phase.step, Done: done, Text: text})
		}
	}
	wf.log.Info(phase.starting)
	report(false, phase.starting)
	start := time.Now()
	count, err := phase.run(ctx)
	elapsed := time.Since(start)
	if errors.Is(err, context.Canceled) {
		return count, fmt.Errorf("pipeline cancelled during %s phase: %w", phase.kind, err)
	}
	if err != nil {
		return count, fmt.Errorf("%s phase failed: %w", phase.kind, err)
	}

	// make this phase's writes visible to the next one; a lost write fails it
	if err := wf.db.Writer.Flush(); err != nil {
		return count, fmt.Errorf("%s phase failed: %w", phase.kind, err)
	}

	// checkpoint after every phase to keep the WAL small; not fatal
	if cpErr := wf.db.Checkpoint(); cpErr != nil {
		wf.log.Warn("Database checkpoint failed", "error", cpErr)
	}

	// one line per phase: what it did and how long it took
	summary := phase.summary(count)
	wf.log.Info(fmt.Sprintf("%s in %s", summary, elapsed.Round(time.Millisecond)), logger.UserKey, true)
	report(true, summary)

	return count, nil
}
