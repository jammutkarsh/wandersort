// Package execute copies planned files into the library (sources are never
// modified): every
// pending row is placed at outputDir/target_path, success sets placed, failure
// records a TRANSFER error. The only phase that touches the user's media.
//
// Sequential (nothing has measured its throughput) and resumable by
// construction: it only selects pending rows, so a stopped run resumes where it
// stopped. Every run retries the files an earlier one failed to transfer.
package execute

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	stdpath "path"
	"path/filepath"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/db"
	"github.com/jammutkarsh/wandersort/pkg/human"
	"github.com/jammutkarsh/wandersort/pkg/logger"
	wspath "github.com/jammutkarsh/wandersort/pkg/path"
	"github.com/jammutkarsh/wandersort/pkg/volume"
)

// Options controls one Run.
type Options struct {
	// OnApplied runs once the review's edits are in the plan, before any file
	// moves (never on a dry run).
	OnApplied func()
	// OnProgress reports after each row: target, source size, done/total.
	OnProgress func(target string, bytes int64, done, total int)
	// OnStep reports each step as it starts (StepSpace … StepCopy); never on a
	// dry run.
	OnStep func(step string)

	// freeSpace reports the output volume's free and total bytes; nil means
	// volume.Space. Tests set it to run out of room.
	freeSpace func(path string) (free, total uint64, err error)
	// volumeOf names the drive a path is on; nil means volume.Proven. Tests
	// set it to unplug one.
	volumeOf func(path string) string
	// DryRun touches nothing and reports the paths a real run would use, review
	// edits applied.
	DryRun bool
}

// The steps of a run, in order, as OnStep names them.
const (
	StepSpace  = "space"
	StepApply  = "apply"
	StepBackup = "backup"
	StepCopy   = "copy"
)

func (o Options) step(name string) {
	if o.OnStep != nil && !o.DryRun {
		o.OnStep(name)
	}
}

// Report is what a Run produced.
type Report struct {
	Done, Failed int
	// Gone is how many files were skipped because the user deleted their
	// originals (see deletions). They are no failure, and stay planned.
	Gone  int
	Bytes int64
}

// NotEnoughSpaceError is Run refusing a transfer the output volume can't
// hold. Nothing was changed: the check runs before the edits apply.
type NotEnoughSpaceError struct {
	Needed, Files, Reserve, Free uint64
}

func (e *NotEnoughSpaceError) Error() string {
	return fmt.Sprintf("not enough free space: the plan needs %s (%s of files, plus room for the database backup and %s kept free), only %s free at the output — nothing was changed",
		volume.HumanBytes(e.Needed), volume.HumanBytes(e.Files), volume.HumanBytes(e.Reserve), volume.HumanBytes(e.Free))
}

// Pending counts every planned file not yet in the library, and their total
// size: what a transfer started now would copy, since it retries earlier
// failures too, but not what notCopied matches. Review edits never change sizes.
func Pending(ctx context.Context, database *db.DB) (files int, bytes int64, err error) {
	ignored, args, err := notCopied(ctx, database, nil)
	if err != nil {
		return 0, 0, err
	}
	var n struct {
		Files int   `db:"files"`
		Bytes int64 `db:"bytes"`
	}
	if err := database.SQL.GetContext(ctx, &n,
		`SELECT count(*) AS files, COALESCE(SUM(fr.file_size), 0) AS bytes
		FROM virtual_fs_entries ve JOIN file_registry fr ON fr.id = ve.file_id
		WHERE fr.placed = 0 AND NOT `+ignored, args...); err != nil {
		return 0, 0, fmt.Errorf("count pending files: %w", err)
	}
	return n.Files, n.Bytes, nil
}

// PendingSidecars counts the planned, not yet placed files that are edit
// sidecars (Photos' .AAE and the like): they travel with a photo, so they are
// part of Pending but not of "how many photos". Like Pending, it doesn't count
// what notCopied matches.
func PendingSidecars(ctx context.Context, database *db.DB) (int, error) {
	ignored, args, err := notCopied(ctx, database, nil)
	if err != nil {
		return 0, err
	}
	var n int
	if err := database.SQL.GetContext(ctx, &n,
		`SELECT count(*) FROM virtual_fs_entries ve JOIN file_registry fr ON fr.id = ve.file_id
		WHERE fr.placed = 0 AND fr.media_type = ? AND NOT `+ignored,
		append([]any{classifier.MediaTypeSidecar}, args...)...); err != nil {
		return 0, fmt.Errorf("count pending sidecars: %w", err)
	}
	return n, nil
}

// notCopied is the SQL condition, with its arguments, matching the files left
// out (db.LeftOut) or under a folder the library ignores now. The plan keeps
// them until it is next made, but no copy brings them in. With spell, the
// folders are matched under every spelling (config.Settings.Resolved: files
// recorded before a rename in letter case); without it, as stored, which looks
// at no disk: the counts shown on a UI goroutine (Pending) take that.
func notCopied(ctx context.Context, database *db.DB, spell config.Spell) (string, []any, error) {
	settings, err := config.LoadSettings(ctx, database)
	if err != nil {
		return "", nil, err
	}
	if spell != nil {
		settings = settings.Resolved(ctx, database, spell)
	}
	where, args := db.UnderAny("fr.file_dir", settings.IgnoredFolders())
	return "(" + where + " OR " + db.LeftOut("fr.id") + ")", args, nil
}

// LeftBehind lists, as source paths, every scanned file no transfer will bring
// in because it was never read, but those under ignored folders. The next add
// retries them; anyone about to treat a source as done needs them named. It
// looks at the ignored folders on disk: call it off a UI goroutine.
func LeftBehind(ctx context.Context, database *db.DB) ([]string, error) {
	// none under an ignored folder: no copy is meant to bring those in
	ignored, args, err := notCopied(ctx, database, config.DiskSpelling)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		Dir  string `db:"file_dir"`
		Name string `db:"file_name"`
	}
	if err := database.SQL.SelectContext(ctx, &rows, `
		SELECT fr.file_dir, fr.file_name FROM file_registry fr
		WHERE fr.placed = 0 AND NOT `+ignored+`
		  AND NOT EXISTS (SELECT 1 FROM file_metadata m WHERE m.file_id = fr.id)
		ORDER BY fr.file_dir, fr.file_name`, args...); err != nil {
		return nil, fmt.Errorf("list files left behind: %w", err)
	}
	paths := make([]string, len(rows))
	for i, r := range rows {
		paths[i] = filepath.Join(wspath.FromSourcePath(r.Dir), r.Name)
	}
	return paths, nil
}

// ErrLibraryGone stops a copy whose library folder went away (a drive
// unplugged): the rest stays pending for when it is back.
var ErrLibraryGone = errors.New("the library folder is gone; copy stopped")

// Run is the whole transfer: make earlier failures pending again, refuse a plan
// the output can't hold (*NotEnoughSpaceError, no file or plan changed), apply
// the review draft, back up the database, then place every pending entry. A dry
// run writes nothing. The caller holds the output lock: front ends call
// library.Session.Copy, which runs it as the library's one job.
func Run(ctx context.Context, database *db.DB, log logger.Logger, outputDir string, o Options) (Report, error) {
	xfer := productionTransfer
	if o.DryRun {
		xfer = dryRunTransfer
	}
	return run(ctx, database, log, outputDir, o, xfer)
}

// pendingRow is one file a run will place.
type pendingRow struct {
	SourcePath string `db:"source_path"`
	TargetPath string `db:"target_path"`
	FileSHA256 string `db:"file_sha256"`
	ID         int64  `db:"id"`
	FileID     int64  `db:"file_id"`
	Size       int64  `db:"file_size"`
}

func (r pendingRow) scanned() scanned {
	return scanned{hash: r.FileSHA256, size: r.Size}
}

// loadPending reads the rows a run places, but those ignored matches (see notCopied).
func loadPending(ctx context.Context, q sqlx.QueryerContext, ignored string, args []any) ([]pendingRow, error) {
	var rows []pendingRow
	if err := sqlx.SelectContext(ctx, q, &rows,
		`SELECT ve.id, ve.file_id, ve.source_path, ve.target_path, COALESCE(fm.file_sha256, '') AS file_sha256,
			fr.file_size
		FROM virtual_fs_entries ve JOIN file_registry fr ON fr.id = ve.file_id
		LEFT JOIN file_metadata fm ON fm.file_id = ve.file_id
		WHERE `+db.PendingTransfer("ve.file_id")+` AND NOT `+ignored+` ORDER BY ve.id`, args...); err != nil {
		return nil, fmt.Errorf("load pending entries: %w", err)
	}
	return rows, nil
}

// prepare does the pre-transfer steps in order: make earlier failures pending
// again, space check (a refusal changes nothing else), apply the draft, read
// the pending rows. A dry run does all of it in a rolled-back transaction.
func prepare(ctx context.Context, database *db.DB, outputDir string, o Options) ([]pendingRow, error) {
	// read first: a dry run's transaction holds the one connection; a copy
	// runs off any UI goroutine, so it matches every spelling
	ignored, args, err := notCopied(ctx, database, config.DiskSpelling)
	if err != nil {
		return nil, err
	}
	if o.DryRun {
		var rows []pendingRow
		err := vfs.PreviewDraft(ctx, database, outputDir, func(ctx context.Context, tx *sqlx.Tx) error {
			if err := db.RetryFailedTransfers(ctx, tx); err != nil {
				return err
			}
			var err error
			rows, err = loadPending(ctx, tx, ignored, args)
			return err
		})
		return rows, err
	}
	if err := database.Writer.WriteSync(ctx, func(ctx context.Context, tx *sqlx.Tx) error {
		return db.RetryFailedTransfers(ctx, tx)
	}); err != nil {
		return nil, err
	}
	freeSpace := o.freeSpace
	if freeSpace == nil {
		freeSpace = volume.Space
	}
	o.step(StepSpace)
	if err := checkFits(ctx, database, outputDir, freeSpace); err != nil {
		return nil, err
	}
	o.step(StepApply)
	if err := vfs.ApplyDraft(ctx, database, outputDir); err != nil {
		return nil, fmt.Errorf("apply review edits: %w", err)
	}
	if o.OnApplied != nil {
		o.OnApplied()
	}
	return loadPending(ctx, database.SQL, ignored, args)
}

// CheckFits reports *NotEnoughSpaceError when the output volume can't hold
// the pending transfer; nil when it can, or when free space can't be read.
// The same check Run refuses on, for callers that only want to warn.
func CheckFits(ctx context.Context, database *db.DB, outputDir string) error {
	return checkFits(ctx, database, outputDir, volume.Space)
}

// Space is what copying the pending plan needs at the output and what is free; Known is false if unreadable.
type Space struct {
	Needed, Files, Reserve, Free uint64
	Known                        bool
}

// Fits reports whether the output can hold the plan; an unknown free space counts as fitting.
func (s Space) Fits() bool { return !s.Known || s.Needed <= s.Free }

// SpaceFor is Run's space check, for a caller that wants the numbers before starting.
func SpaceFor(ctx context.Context, database *db.DB, outputDir string) (Space, error) {
	return spaceFor(ctx, database, outputDir, volume.Space)
}

// spaceFor sizes a transfer: pending files, room for the backup and a reserve (volume.TransferNeeds).
func spaceFor(ctx context.Context, database *db.DB, outputDir string, freeSpace func(string) (uint64, uint64, error)) (Space, error) {
	_, pending, err := Pending(ctx, database)
	if err != nil {
		return Space{}, err
	}
	var dbBytes int64
	if err := database.SQL.GetContext(ctx, &dbBytes,
		`SELECT page_count * page_size FROM pragma_page_count(), pragma_page_size()`); err != nil {
		return Space{}, fmt.Errorf("size the database: %w", err)
	}
	s := Space{Files: uint64(pending)}
	free, _, err := freeSpace(outputDir)
	if err != nil {
		return s, nil
	}
	s.Needed = volume.TransferNeeds(uint64(pending), uint64(dbBytes))
	s.Reserve = s.Needed - uint64(pending) - 2*uint64(dbBytes)
	s.Free, s.Known = free, true
	return s, nil
}

// checkFits refuses a transfer the output can't hold; an unreadable free space lets it run.
func checkFits(ctx context.Context, database *db.DB, outputDir string, freeSpace func(string) (uint64, uint64, error)) error {
	s, err := spaceFor(ctx, database, outputDir, freeSpace)
	if err != nil || s.Fits() {
		return err
	}
	return &NotEnoughSpaceError{Needed: s.Needed, Files: s.Files, Free: s.Free, Reserve: s.Reserve}
}

func run(ctx context.Context, database *db.DB, log logger.Logger, outputDir string, o Options, xfer transfer) (Report, error) {
	rows, err := prepare(ctx, database, outputDir, o)
	if err != nil {
		return Report{}, err
	}
	if len(rows) == 0 {
		return Report{}, nil
	}
	// back up first: the database is the only record of the plan
	o.step(StepBackup)
	if !o.DryRun {
		if err := database.Backup(ctx, filepath.Join(outputDir, db.BackupFileName)); err != nil {
			return Report{}, fmt.Errorf("back up database: %w", err)
		}
	}

	o.step(StepCopy)
	start := time.Now()
	var rep Report
	deleted := deletions{volumeOf: o.volumeOf, looks: map[uint64]driveLook{}}
	if deleted.volumeOf == nil {
		deleted.volumeOf = volume.Proven
	}
	for i, r := range rows {
		if ctx.Err() != nil {
			break // everything left stays pending — the next run picks it up
		}
		// a drive unplugged mid-copy can leave an empty mount point the next
		// file's folders would be created under, on another disk
		if _, err := os.Stat(config.DBPath(outputDir)); err != nil && !o.DryRun {
			return rep, fmt.Errorf("%w: %w", ErrLibraryGone, err)
		}

		// source_path is stored via path.ToSourcePath (separator only);
		// convert back to the OS's native form before touching the filesystem.
		src := wspath.FromSourcePath(r.SourcePath)
		dst := filepath.Join(outputDir, r.TargetPath)

		// committed is what the report counts. A file on disk that no row
		// records is the one outcome worth never reporting as success.
		var committed string
		commit := func(landed string) error {
			target := r.TargetPath
			if rel, err := filepath.Rel(outputDir, landed); err == nil {
				target = wspath.ToLibrary(rel)
			}
			if !o.DryRun {
				if err := markPlaced(ctx, database, r.ID, r.FileID, target); err != nil {
					return &stepError{opCommit, fmt.Errorf("record the placed file: %w", err)}
				}
			}
			committed = target
			return nil
		}

		landed, size, xerr := xfer(ctx, src, dst, r.scanned(), commit)
		if committed == "" && failedOp(xerr) == opStat && errors.Is(xerr, fs.ErrNotExist) {
			gone, everyCopy, err := deleted.photo(ctx, database, r.FileID)
			if err != nil && ctx.Err() == nil {
				log.Warn("could not tell a deleted file from an unplugged drive", "source", src, "error", err)
			}
			if everyCopy {
				rep.Gone++
				log.Debug("skipped a file whose original was deleted", "source", src)
				continue
			}
			if gone {
				xerr = &stepError{opStat, fmt.Errorf("%w: %w", db.ErrDeletedCopy, xerr)}
			}
		}
		if xerr != nil && committed == "" && ctx.Err() != nil {
			break // stopped mid-file: nothing landed, so it stays pending
		}
		if xerr != nil && committed == "" {
			// a record that may have landed is left as it reads: the next run
			// settles it, and a TRANSFER error would sit on a placed file
			if !o.DryRun && !errors.Is(xerr, db.ErrCommitUnknown) {
				if err := markFailed(ctx, database, r.FileID, xerr); err != nil {
					log.Error("could not record a failed transfer", "source", src, "error", err)
				}
			}
			rep.Failed++
			log.Warn("could not transfer file", "source", src, "target", landed, "error", xerr)
			continue
		}
		if xerr != nil {
			// placed and recorded, but e.g. a move's source wasn't removed
			log.Warn("placed file, but the transfer did not finish cleanly", "source", src, "target", committed, "error", xerr)
		}
		rep.Done++
		rep.Bytes += size
		if o.OnProgress != nil {
			o.OnProgress(committed, size, i+1, len(rows))
		}
	}
	if err := database.Writer.Flush(); err != nil {
		return rep, fmt.Errorf("record transfer results: %w", err)
	}

	say := func(end string) {
		log.Info(summary(o, rep, time.Since(start).Round(time.Millisecond))+end, logger.UserKey, true)
		if rep.Gone > 0 {
			log.Info("Skipped "+human.Plural(rep.Gone, "file whose original was deleted or moved", "files whose originals were deleted or moved"), logger.UserKey, true)
		}
	}
	if err := ctx.Err(); err != nil {
		// stopped between files: the rest stays pending; duplicate cleanup
		// waits for a run that finishes
		say(" — stopped")
		return rep, err
	}

	if !o.DryRun {
		// GC failure leaves duplicates a little longer; never fail the run over it
		if err := cleanupPlacedDuplicates(ctx, database, outputDir); err != nil {
			log.Warn("could not clean up placed duplicates", "error", err)
		}
	}

	say("")
	return rep, nil
}

// cleanupPlacedDuplicates hard-deletes every registry row whose hashes match a
// placed file (election losers, re-scanned copies). Reads placed fresh each
// run, so a stopped run is picked up next time. One beside a video or sidecar
// still to copy stays until that is in: it may be the only record of whose the
// video is, its photo copied from another folder under another name.
func cleanupPlacedDuplicates(ctx context.Context, database *db.DB, outputDir string) error {
	// every metadata row sharing a placed file's hashes, read up front as a fixed
	// id list, with the placed file's path to check first
	var rows []struct {
		ID          int64  `db:"id"`
		PlacedDir   string `db:"placed_dir"`
		PlacedName  string `db:"placed_name"`
		PlacedBytes int64  `db:"placed_size"`
	}
	if err := database.SQL.SelectContext(ctx, &rows, `
		WITH waits AS MATERIALIZED (
			SELECT DISTINCT w.file_dir, w.volume_uuid FROM file_registry w JOIN file_metadata wm ON wm.file_id = w.id
			WHERE w.placed = 0 AND w.media_type IN (?, ?) AND NOT EXISTS (
				SELECT 1 FROM file_metadata m JOIN file_registry p ON p.id = m.file_id AND p.placed = 1
				WHERE m.file_hash = wm.file_hash AND m.file_sha256 = wm.file_sha256))
		SELECT fm.file_id AS id, fr2.file_dir AS placed_dir,
			fr2.file_name AS placed_name, fr2.file_size AS placed_size
		FROM file_metadata fm
		JOIN file_registry fr ON fr.id = fm.file_id
		JOIN file_metadata fm2 ON fm2.file_hash = fm.file_hash AND fm2.file_sha256 = fm.file_sha256
		JOIN file_registry fr2 ON fr2.id = fm2.file_id AND fr2.placed = 1
		WHERE fr.placed = 0 AND NOT EXISTS (
			SELECT 1 FROM waits WHERE waits.file_dir = fr.file_dir AND waits.volume_uuid = fr.volume_uuid)`,
		classifier.MediaTypeVideo, classifier.MediaTypeSidecar); err != nil {
		return fmt.Errorf("find placed duplicates: %w", err)
	}

	// only forget duplicates while the placed copy is really there (exists,
	// right size): otherwise the database loses its only record of the
	// survivors. Hashing is check --full's job.
	var ids []int64
	for _, r := range rows {
		abs := filepath.Join(outputDir, wspath.FromLibrary(stdpath.Join(r.PlacedDir, r.PlacedName)))
		if info, err := os.Stat(abs); err != nil || info.Size() != r.PlacedBytes {
			continue
		}
		ids = append(ids, r.ID)
	}
	if len(ids) == 0 {
		return nil
	}

	if err := database.Forget(ctx, ids); err != nil {
		return fmt.Errorf("clean up placed duplicates: %w", err)
	}
	return nil
}

func summary(o Options, rep Report, elapsed time.Duration) string {
	msg := fmt.Sprintf("Copied %s (%s) in %s", human.Plural(rep.Done, "file", "files"), volume.HumanBytes(uint64(rep.Bytes)), elapsed)
	if o.DryRun {
		msg = fmt.Sprintf("Would copy %s (%s)", human.Plural(rep.Done, "file", "files"), volume.HumanBytes(uint64(rep.Bytes)))
	}
	if rep.Failed > 0 {
		msg += fmt.Sprintf(" — %d failed", rep.Failed)
	}
	return msg
}

// markPlaced records the file in the library at target. Synchronous: in a
// batch, a rolled-back "placed" row could be reported as done. Not cancelled
// with ctx: a verified copy is always recorded.
func markPlaced(ctx context.Context, database *db.DB, id, fileID int64, target string) error {
	return database.Writer.WriteSync(context.WithoutCancel(ctx), func(ctx context.Context, tx *sqlx.Tx) error {
		return db.MarkPlaced(ctx, tx, id, fileID, target)
	})
}

// markFailed records a TRANSFER error and leaves the row, and so its folder,
// where it was planned: a retry lands where the user reviewed it.
func markFailed(ctx context.Context, database *db.DB, fileID int64, xerr error) error {
	xerr = db.WithStack(xerr) // frames must be taken here, not on the writer's goroutine
	return database.Writer.WriteSync(context.WithoutCancel(ctx), func(ctx context.Context, tx *sqlx.Tx) error {
		return db.MarkFailed(ctx, tx, fileID, failedOp(xerr), xerr)
	})
}
