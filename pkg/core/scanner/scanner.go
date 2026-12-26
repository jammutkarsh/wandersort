package scanner

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/db"
	"github.com/jammutkarsh/wandersort/pkg/human"
	"github.com/jammutkarsh/wandersort/pkg/logger"
	"github.com/jammutkarsh/wandersort/pkg/path"
	"github.com/jammutkarsh/wandersort/pkg/volume"
)

// Scanner is stateless across runs — mutable state lives in per-call
// locals, so concurrent scans need no locking on Scanner itself.
type Scanner struct {
	db         *db.DB
	classifier *classifier.FileClassifier
	log        logger.Logger
	path       *path.Resolver
	// volumeOf names the drive a path is on ("" when unknown); device tells
	// one drive from another while walking. provenVolumeOf is volumeOf where the
	// name proves that very drive is there, else "". Tests fake all three.
	volumeOf       func(path string) string
	provenVolumeOf func(path string) string
	device         func(fs.FileInfo) (uint64, bool)
	workers        int

	// Progress, when set, hears the path of each file the walk finds, with the run's count so far.
	Progress func(found int, file string)
	// Unseen, when set, hears each folder the walk could not list and each
	// file it could not stat: they may hold photos no one was told about.
	Unseen func(path string)
	// Ignored, when set, hears each folder the walk skipped because the
	// library ignores it: a rule saved for one card also skips that folder on
	// any other card mounted at the same path.
	Ignored func(path string)
}

func New(db *db.DB, log logger.Logger, workers int) *Scanner {
	return &Scanner{
		db:             db,
		classifier:     classifier.NewFileClassifier(),
		log:            log,
		path:           path.New(),
		volumeOf:       volume.ForPath,
		provenVolumeOf: volume.Proven,
		device:         volume.Device,
		workers:        workers,
	}
}

// Run scans all paths (as path.ReduceRoots gives them) concurrently and returns
// how many files it found. force replaces every touched row, so later phases
// re-read the files. No folder settings ignore is walked (its rules as the run
// resolved them, config.Settings.Resolved); the files recorded under one are
// kept for the plan to forget (vfs.Propose), so a scan that stops first changes
// no plan.
func (s *Scanner) Run(ctx context.Context, paths []string, force bool, settings config.Settings) (int, error) {
	s.log.Info("Scanner Phase: Processing all paths", "pathCount", len(paths))

	// every row seen is stamped with scan (one past the highest stored); the
	// sweep deletes older stamps. A counter, never a clock: clocks step back.
	var scan int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(last_seen_scan), 0) + 1 FROM file_registry`).Scan(&scan); err != nil {
		return 0, fmt.Errorf("number this scan: %w", err)
	}

	type scanResult struct {
		err    error
		root   string // canonical absolute root, "" when canonicalization failed
		volume string // the root's volume UUID, "" when unresolved
		walk   walkResult
		count  int
	}

	// Buffer exactly one result per path; no path produces more than one result
	results := make(chan scanResult, len(paths))
	var found atomic.Int64 // per run: a second Run counts from zero

	// Enqueue all work up front so workers can start immediately without blocking
	jobs := make(chan string, len(paths))
	for _, path := range paths {
		jobs <- path
	}

	// Accept no more jobs; workers will stop when they drain the queue
	close(jobs)

	// Spawn workers to drain the job queue concurrently
	var workers sync.WaitGroup
	for range s.workers {
		workers.Go(func() {
			for path := range jobs {
				// Canonicalize once; every stored file_dir and the sweep must
				// agree on the same absolute root spelling
				absRoot, err := s.path.RealPath(path)
				if err != nil {
					s.log.Error("Failed to resolve path", "path", path, "error", err)
					results <- scanResult{err: fmt.Errorf("resolve %s: %w", path, err)}
					continue
				}

				volumeUUID := s.volumeOf(absRoot)
				count, walk, err := s.scan(ctx, absRoot, volumeUUID, scan, force, settings, &found)
				if err != nil {
					s.log.Error("Failed to scan path", "path", absRoot, "error", err)
					results <- scanResult{root: absRoot, count: count, err: fmt.Errorf("scan failed for %s: %w", path, err)}
					continue
				}

				s.log.Info("Scanned path", "path", absRoot, "filesDiscovered", count)
				results <- scanResult{root: absRoot, volume: volumeUUID, count: count, walk: walk}
			}
		})
	}

	// Close results only after all workers are done writing to it
	workers.Wait()
	close(results)

	// flush the queued upserts so the sweep sees every last_seen_scan; a lost
	// upsert leaves its file's stamp old, so sweeping would delete a live row
	flushErr := s.db.Writer.Flush()

	totalFiles := 0
	var skipped skipCounts
	var firstScanErr error
	for result := range results {
		totalFiles += result.count
		skipped.unsupported += result.walk.skipped.unsupported
		skipped.empty += result.walk.skipped.empty
		skipped.ignored += result.walk.skipped.ignored
		skipped.ignoredFolders += result.walk.skipped.ignoredFolders
		skipped.hiddenFolders += result.walk.skipped.hiddenFolders
		if result.err != nil {
			if firstScanErr == nil {
				firstScanErr = result.err
			}
			continue
		}
		if flushErr != nil {
			continue
		}
		// a root inside this one is swept by its own walk alone, which knows
		// what it could not see
		for _, p := range paths {
			if p != result.root && within(p, result.root) {
				result.walk.gaps.dirs = append(result.walk.gaps.dirs, path.ToSourcePath(p))
			}
		}
		// each drive mounted inside the root is swept as a root of its own; the
		// root's sweep keeps their rows, which carry the drive's own volume
		roots := append([]sweptRoot{{root: result.root, volume: result.volume, seen: result.count}}, result.walk.drives...)
		for _, r := range roots {
			if err := s.sweep(ctx, scan, r, result.walk.gaps); err != nil {
				s.log.Error("Failed to sweep path", "path", r.root, "error", err)
				if firstScanErr == nil {
					firstScanErr = err
				}
			}
		}
	}

	s.log.Info("Scanned all paths", "filesFound", totalFiles,
		"unsupportedFiles", skipped.unsupported, "emptyFiles", skipped.empty, "ignoredFiles", skipped.ignored,
		"ignoredFolders", skipped.ignoredFolders, "hiddenFolders", skipped.hiddenFolders)

	if flushErr != nil {
		return totalFiles, fmt.Errorf("record scanned files (nothing removed): %w", flushErr)
	}
	return totalFiles, firstScanErr
}

// scan walks absRoot and queues one upsert per file it finds, returning how
// many it queued, the parts of the tree the walk could not see and the drives
// mounted inside it.
func (s *Scanner) scan(ctx context.Context, absRoot, volumeUUID string, scan int64, force bool, settings config.Settings, found *atomic.Int64) (int, walkResult, error) {
	s.log.Info("Scanning path", "path", absRoot)
	// A separate walker goroutine decouples traversal from queueing, so a
	// full writer queue never stalls the directory walk mid-read.
	discoveries := make(chan FileDiscovery, 2*s.workers)
	var walk walkResult
	var walkErr error
	go func() {
		defer close(discoveries)
		walk, walkErr = s.walkRoot(ctx, absRoot, volumeUUID, settings, discoveries, found)
		if walkErr != nil {
			s.log.Error("Walk root failed", "path", absRoot, "error", walkErr)
		}
	}()

	count := 0
	for file := range discoveries {
		if !s.db.Writer.Write(s.storeScan(file, scan, force)) {
			s.log.Warn("Bulk writer closed; dropping discovery write", "path", file.Name)
			continue
		}
		count++
	}
	// the channel closing is what makes walk and walkErr safe to read
	return count, walk, walkErr
}

func (s *Scanner) unseen(path string) {
	if s.Unseen != nil {
		s.Unseen(path)
	}
}

// walkResult is what a walk reports besides files: what it could not see, what
// it skipped, and each drive it found mounted inside the root.
type walkResult struct {
	gaps    walkGaps
	drives  []sweptRoot
	skipped skipCounts
}

// skipCounts is what a walk left out, by reason; a folder counts once, whatever
// it holds.
type skipCounts struct {
	unsupported, empty, ignored   int // files
	ignoredFolders, hiddenFolders int
}

// walkGaps is what a walk couldn't see: directories it couldn't list or
// skipped as ignored, files it couldn't stat. Their rows aren't gone, so the
// sweep keeps them.
type walkGaps struct {
	dirs  []string    // source-path form
	files [][2]string // (file_dir, file_name), source-path form
}

func (g walkGaps) empty() bool { return len(g.dirs) == 0 && len(g.files) == 0 }

// walkRoot walks absRoot (already canonical) and emits FileDiscovery records
// carrying the file's absolute directory and name, each labelled with the
// drive it is on: a folder on another device is a drive mounted inside the
// root, and gets its own volume. Folders settings ignore are skipped, the root
// included. found counts the run's files across its roots, for Progress.
func (s *Scanner) walkRoot(ctx context.Context, absRoot, volumeUUID string, settings config.Settings, output chan<- FileDiscovery, found *atomic.Int64) (walkResult, error) {
	// unseen, not gone: the sweep keeps the rows under ignored folders, in
	// every spelling, for the plan to forget
	gaps := walkGaps{dirs: settings.IgnoredFolders()}
	var skipped skipCounts // counted, not logged one by one: a drive can hold more of these than photos

	// drives[0] is the root's own; the rest are mounted inside it, in walk
	// order, so an inner drive always comes after the one holding it. Empty
	// when devices can't be told apart: every file then gets the root's volume.
	type drive struct {
		sweptRoot
		dev uint64
	}
	var drives []drive
	if info, err := os.Stat(absRoot); err == nil {
		if dev, ok := s.device(info); ok {
			drives = append(drives, drive{sweptRoot{root: absRoot, volume: volumeUUID}, dev})
		}
	}
	// innermost is the deepest drive holding p, nil without drives
	innermost := func(p string) *drive {
		for i := len(drives) - 1; i >= 0; i-- {
			if within(p, drives[i].root) {
				return &drives[i]
			}
		}
		return nil
	}

	err := filepath.WalkDir(absRoot, func(p string, d fs.DirEntry, err error) error {
		// Check for context cancellation
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		// Handle errors (permission denied, etc.)
		if err != nil {
			// An unreadable root means the whole scan of this path failed —
			// it must not look like "root is empty" (which would sweep the index)
			if p == absRoot {
				return fmt.Errorf("root unreadable: %w", err)
			}
			// the file log's detail: the run reports unseen folders in one warning
			s.log.Debug("Walk error", "inputPath", absRoot, "walkingPath", s.path.RelativeToHome(p), "error", err)
			// WalkDir reports a failure below the root for a directory it
			// could not list: everything under it is unseen, not gone
			gaps.dirs = append(gaps.dirs, path.ToSourcePath(p))
			s.unseen(p)
			return nil // Continue walking
		}

		// Skip ignored directories
		if d.IsDir() {
			// a hidden folder is walked only as the root, picked by name (.git too)
			hidden := strings.HasPrefix(d.Name(), ".")
			if hidden && p != absRoot {
				skipped.hiddenFolders++
				return filepath.SkipDir
			}
			if !hidden && s.classifier.ShouldIgnoreDir(d.Name()) {
				skipped.ignoredFolders++
				return filepath.SkipDir
			}
			if _, ignored := settings.IgnoredFolder(p); ignored {
				skipped.ignoredFolders++
				s.log.Debug("Ignored folder", "walkingPath", s.path.RelativeToHome(p))
				if s.Ignored != nil {
					s.Ignored(p)
				}
				return filepath.SkipDir
			}
			// compared with the drive holding it, so only the mount point
			// itself costs a volume lookup, not every folder below it
			if outer := innermost(p); outer != nil && p != absRoot {
				if info, err := d.Info(); err == nil {
					if dev, ok := s.device(info); ok && dev != outer.dev {
						drives = append(drives, drive{sweptRoot{root: p, volume: s.volumeOf(p)}, dev})
					}
				}
			}
			return nil
		}

		// skip symlinked files: the recorded size would be the link's. (WalkDir
		// never follows directory links either.)
		if d.Type()&fs.ModeSymlink != 0 {
			s.log.Warn("Skipping a link; add what it points to instead", "walkingPath", s.path.RelativeToHome(p))
			return nil
		}
		// a pipe, socket or device never ends when read, so hashing one would hang
		if !d.Type().IsRegular() {
			skipped.unsupported++
			s.log.Debug("Not a regular file", "walkingPath", s.path.RelativeToHome(p))
			return nil
		}

		// Classify file and apply ignore rules in one pass
		mediaType := s.classifier.ClassifyName(d.Name())
		switch mediaType {
		case classifier.MediaTypeIgnored:
			skipped.ignored++
			return nil
		case classifier.MediaTypeUnknown:
			skipped.unsupported++
			return nil
		}

		// Get file info
		info, err := d.Info()
		if err != nil {
			s.log.Warn("Failed to get file info", "inputPath", absRoot, "walkingPath", s.path.RelativeToHome(p), "error", err)
			gaps.files = append(gaps.files, [2]string{path.ToSourcePath(filepath.Dir(p)), d.Name()})
			s.unseen(p)
			return nil
		}
		// an empty file holds no picture, whatever its name
		if info.Size() == 0 {
			skipped.empty++
			return nil
		}

		file := FileDiscovery{
			Dir:        path.ToSourcePath(filepath.Dir(p)),
			Name:       d.Name(),
			Size:       info.Size(),
			ModTime:    info.ModTime(),
			Extension:  strings.ToLower(filepath.Ext(p)),
			VolumeUUID: volumeUUID,
			MediaType:  mediaType,
		}
		if on := innermost(p); on != nil {
			file.VolumeUUID = on.volume
			on.seen++
		}

		if s.Progress != nil {
			s.Progress(int(found.Add(1)), p)
		}

		// Send to processing channel
		select {
		case output <- file:
		case <-ctx.Done():
			return ctx.Err()
		}

		return nil
	})
	if notMedia := skipped.unsupported + skipped.empty; notMedia > 0 {
		s.log.Warn("Skipped "+human.Plural(notMedia, "file that is not a photo or video", "files that are not photos or videos"),
			"inputPath", s.path.RelativeToHome(absRoot))
	}
	if err != nil {
		return walkResult{gaps: gaps}, fmt.Errorf("walk %q: %w", absRoot, err)
	}
	walk := walkResult{gaps: gaps, skipped: skipped}
	for i, dr := range drives {
		if i > 0 { // drives[0] is the root, swept by the caller
			walk.drives = append(walk.drives, dr.sweptRoot)
		}
	}
	return walk, nil
}

// within reports whether p is dir or below it; "/" and a trailing separator
// both work.
func within(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator))
}

// maxSweepGaps bounds the exclusions a sweep spells out; past it the walk saw
// too little and the sweep is skipped.
const maxSweepGaps = 1000

// sweptRoot is one cleanly walked root, or a drive mounted inside one, as the
// sweep needs it: its canonical path, the volume it was on, and how many files
// the walk saw on it.
type sweptRoot struct {
	root, volume string
	seen         int
}

// sweep hard-deletes rows under root this scan didn't see (older
// last_seen_scan); metadata, plan and error rows cascade. Only for roots that
// walked cleanly. Placed files have library-relative paths, never under a root.
//
// Rows are kept where the walk may not have been looking:
//   - under gaps (unlistable folders, unstattable files);
//   - on a different volume than the one now at root (another card mounted at
//     the same path, or a drive mounted inside root that is unplugged now: its
//     rows carry its own volume);
//   - on no known volume while root's is known: they may be on a network share
//     inside root that is offline now. They go with their folder's, once a file
//     recorded there without a volume is seen on root's: it was root's folder,
//     recorded before the volume could be read;
//   - under a root that walked clean but empty while rows say it held files
//     (an unmounted drive's mount point), unless they were on the drive proven
//     there now: then every one of them was deleted.
func (s *Scanner) sweep(ctx context.Context, scan int64, r sweptRoot, gaps walkGaps) error {
	root := r.root
	if len(gaps.dirs)+len(gaps.files) > maxSweepGaps {
		s.log.Warn("Too much of this folder is unreadable; kept files that seem gone",
			logger.UserKey, true, "path", root, "unreadable", len(gaps.dirs)+len(gaps.files))
		return nil
	}
	// range match on file_dir: seeks, and needs no LIKE escaping. Convert
	// root the way file_dir is stored, and trim the trailing separator, or
	// "/" becomes the range ["//", "/0") which matches nothing.
	trimmed := strings.TrimSuffix(path.ToSourcePath(root), "/")
	prefix := trimmed + "/"
	prefixEnd := trimmed + string(rune('/'+1))

	// rows under the gaps are kept, and don't count toward the root's own
	unseen, unseenArgs := "", []any{}
	for _, d := range gaps.dirs {
		d = strings.TrimSuffix(d, "/")
		unseen += ` AND NOT ` + underDir
		unseenArgs = append(unseenArgs, d, d+"/", d+string(rune('/'+1)))
	}
	for _, f := range gaps.files {
		unseen += ` AND NOT (file_dir = ? AND file_name = ?)`
		unseenArgs = append(unseenArgs, f[0], f[1])
	}

	// an empty root sweeps only rows its own drive is known to have held, and
	// only while that very drive is proven there: asked after the walk, as one
	// unplugged since it began leaves an empty mount folder
	if r.seen == 0 && r.volume != "" && s.provenVolumeOf(root) != r.volume {
		r.volume = ""
	}

	// a root whose volume can't be read may be another card at the same path:
	// it sweeps only rows of no known volume, r.volume being "" too
	onVolume := `(volume_uuid = ? OR (volume_uuid = '' AND file_dir IN (
		SELECT old.file_dir FROM file_registry old
		JOIN file_registry seen ON seen.file_dir = old.file_dir AND seen.file_name = old.file_name
		WHERE old.volume_uuid = '' AND old.file_dir >= ? AND old.file_dir < ? AND seen.volume_uuid = ? AND seen.last_seen_scan = ?)))`
	volumeArgs := []any{r.volume, trimmed, prefixEnd, r.volume, scan}
	if r.seen == 0 {
		onVolume, volumeArgs = `(volume_uuid = ? AND volume_uuid != '')`, []any{r.volume}
		var kept int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM file_registry WHERE `+underDir+` AND NOT `+onVolume+unseen,
			slices.Concat([]any{trimmed, prefix, prefixEnd}, volumeArgs, unseenArgs)...).Scan(&kept); err != nil {
			return fmt.Errorf("sweep %q: %w", root, err)
		}
		if kept > 0 {
			s.log.Warn("Folder looks empty; kept its files in case the drive isn't mounted",
				logger.UserKey, true, "path", root, "known", kept)
		}
	}

	query := `SELECT id FROM file_registry WHERE last_seen_scan < ? AND ` + underDir +
		` AND ` + onVolume + unseen
	args := slices.Concat([]any{scan, trimmed, prefix, prefixEnd}, volumeArgs, unseenArgs)

	var gone []int64
	if err := s.db.SQL.SelectContext(ctx, &gone, query, args...); err != nil {
		return fmt.Errorf("sweep %q: %w", root, err)
	}
	if err := s.db.Forget(ctx, gone); err != nil {
		return fmt.Errorf("sweep %q: %w", root, err)
	}
	if len(gone) > 0 {
		s.log.Info("Removed vanished files", "path", root, "filesRemoved", len(gone))
	}
	return nil
}

// underDir matches a row in a directory or below it, as a range (dir, dir+"/",
// dir+"0").
const underDir = `(file_dir = ? OR (file_dir >= ? AND file_dir < ?))`

// storeScan builds the BulkWriter op for one discovered file. It must touch
// nothing outside tx: a failed batch replays every op.
func (s *Scanner) storeScan(file FileDiscovery, scan int64, force bool) db.DBOperation {
	const query = `
		INSERT INTO file_registry (
			file_dir, file_name, file_size, file_modified_at, file_mtime_ns,
			volume_uuid, media_type, file_extension,
			discovered_at, last_seen_at, last_seen_scan
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (file_dir, file_name, volume_uuid) DO UPDATE SET
			last_seen_at = excluded.last_seen_at,
			last_seen_scan = excluded.last_seen_scan`

	return func(ctx context.Context, tx *sqlx.Tx) error {
		now := db.FormatTime(time.Now())
		modifiedAt := db.FormatTime(file.ModTime)
		// a changed file (or any under force) is a new file: forget the old row
		// and let the insert make a fresh one. An error rolls both back; the
		// writer replays the batch without this op and reports it at Flush.
		if err := db.ForgetChanged(ctx, tx, file.VolumeUUID, file.Dir, file.Name, file.Size, file.ModTime, force); err != nil {
			return fmt.Errorf("replace changed %s: %w", file.Name, err)
		}
		if _, err := tx.ExecContext(ctx, query,
			file.Dir, file.Name, file.Size, modifiedAt, file.ModTime.UnixNano(),
			file.VolumeUUID, file.MediaType, file.Extension,
			now, now, scan,
		); err != nil {
			return fmt.Errorf("upsert %s: %w", file.Name, err)
		}
		return nil
	}
}
