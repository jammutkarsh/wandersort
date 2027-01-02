package db

import (
	"context"
	"fmt"
	stdpath "path"
	"slices"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
)

// Where a planned file stands, with no status column: placed once
// file_registry.placed is set, failed while it has a TRANSFER error, pending
// otherwise. Phases use these helpers rather than writing the columns.

// PendingTransfer is the SQL predicate for "unplaced, no TRANSFER error": the
// plan's rows a new plan or an edit may still move, those hidden from the review
// too. What is shown, counted or copied asks vfs.Waiting.
// fileID is the caller's file id expression (vfe.file_id, ...). It looks up that
// one file: a list of the unplaced ones is made again for every query.
func PendingTransfer(fileID string) string {
	return fmt.Sprintf(`(EXISTS (SELECT 1 FROM file_registry unplaced WHERE unplaced.id = %[1]s AND unplaced.placed = 0)
		AND NOT %[2]s)`, fileID, FailedTransfer(fileID))
}

// FailedTransfer is the SQL predicate for "the last copy of this file failed".
func FailedTransfer(fileID string) string {
	return fmt.Sprintf(`%s IN (SELECT file_id FROM errors WHERE stage = '%s')`, fileID, StageTransfer)
}

// LeftOut is the SQL predicate for "the library leaves this file out" (what that
// keeps it from is vfs.Waiting's to say). It matches the list itself, so a file of a
// listed content is out however it came to be planned; the list drives the join, so
// its index answers it. One in a folder copied as is is not out (left_out_as_is).
func LeftOut(fileID string) string {
	return fileID + ` IN (SELECT file_id FROM left_out_companions UNION ALL
		SELECT m.file_id FROM left_out CROSS JOIN file_metadata m ON m.file_hash = left_out.file_hash
		WHERE m.file_id NOT IN (SELECT file_id FROM left_out_as_is))`
}

// MarkPlaced records a file as in the library at target (library-relative, so
// the database travels with the library), sets placed and clears its errors.
// A library path names no source volume, so the volume is cleared: one row per
// library path. Run it inside WriteSync.
func MarkPlaced(ctx context.Context, tx *sqlx.Tx, entryID, fileID int64, target string) error {
	if _, err := tx.ExecContext(ctx,
		`UPDATE virtual_fs_entries SET source_path = ?, target_path = ? WHERE id = ?`,
		target, target, entryID); err != nil {
		return fmt.Errorf("mark placed: repoint plan row: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE file_registry SET file_dir = ?, file_name = ?, volume_uuid = '', placed = 1 WHERE id = ?`,
		stdpath.Dir(target), stdpath.Base(target), fileID); err != nil {
		return fmt.Errorf("mark placed: repoint file: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM errors WHERE file_id = ?`, fileID); err != nil {
		return fmt.Errorf("mark placed: clear errors: %w", err)
	}
	return nil
}

// MarkFailed records a failed transfer. The plan row stays where it was
// planned, so a retry lands where the user reviewed it.
func MarkFailed(ctx context.Context, tx *sqlx.Tx, fileID int64, op string, err error) error {
	return RecordError(ctx, tx, fileID, StageTransfer, op, err)
}

// RetryFailedTransfers makes every unplaced file with a failed transfer pending
// again, so the next transfer tries it once more.
func RetryFailedTransfers(ctx context.Context, x sqlx.ExecerContext) error {
	if _, err := x.ExecContext(ctx, `DELETE FROM errors WHERE stage = ?
		AND file_id IN (SELECT id FROM file_registry WHERE placed = 0)`, StageTransfer); err != nil {
		return fmt.Errorf("retry failed transfers: %w", err)
	}
	return nil
}

// Forget deletes the records of files the library no longer tracks: gone from
// their source, gone from the library, or duplicates of a placed file. Hash,
// plan and error rows cascade. The one way a file's record ends: a row means
// a file that exists, so there is no backup or limit, only the caller's check
// that the file really is gone.
func (d *DB) Forget(ctx context.Context, fileIDs []int64) error {
	if len(fileIDs) == 0 {
		return nil
	}
	if err := d.Writer.WriteSync(ctx, func(ctx context.Context, tx *sqlx.Tx) error {
		return ForgetIn(ctx, tx, fileIDs)
	}); err != nil {
		return fmt.Errorf("forget files: %w", err)
	}
	return nil
}

// ForgetIn is Forget inside the caller's transaction.
func ForgetIn(ctx context.Context, tx *sqlx.Tx, fileIDs []int64) error {
	return ExecIn(ctx, tx, `DELETE FROM file_registry WHERE id IN (?)`, fileIDs)
}

// SameFile reports whether a file of size, last modified at modified, is still the
// one recorded: of the same size, and with a modification time that is the same as
// an instant or as wall clock (FormatTime), since a time zone change moves only one
// of the two. For a source, whose time was read from its own drive; a copy goes by
// SameCopy.
func SameFile(recordedSize, recordedNs int64, recorded string, size int64, modified time.Time) bool {
	return size == recordedSize && (modified.UnixNano() == recordedNs || FormatTime(modified) == recorded)
}

// SameCopy is SameFile for a file copied into the library, which has its source's
// time on record: its drive may keep that in coarser steps (sameTime). Never for a
// source, where such a time can be an edit's that was put back in whole seconds.
func SameCopy(recordedSize, recordedNs int64, recorded string, size int64, modified time.Time) bool {
	if size != recordedSize {
		return false
	}
	if SameFile(recordedSize, recordedNs, recorded, size, modified) || sameTime(modified, time.Unix(0, recordedNs)) {
		return true
	}
	wall, err := time.Parse(TimeLayout, recorded)
	y, m, d := modified.Date()
	return err == nil && sameTime(time.Date(y, m, d, modified.Hour(), modified.Minute(), modified.Second(), modified.Nanosecond(), time.UTC), wall)
}

// timeSteps are the steps file systems keep a modification time in: exFAT, HFS+, FAT.
var timeSteps = []time.Duration{10 * time.Millisecond, time.Second, 2 * time.Second}

// sameTime reports whether a file's time is what is left of recorded on a drive
// with coarser times: a whole step, less than one from it.
func sameTime(file, recorded time.Time) bool {
	off := file.Sub(recorded).Abs()
	return slices.ContainsFunc(timeSteps, func(step time.Duration) bool {
		return off < step && file.Equal(file.Truncate(step))
	})
}

// ForgetChanged forgets the registry row at dir/name on volume when the file
// there is no longer the one recorded (SameFile), or always when force is set;
// dependants cascade.
func ForgetChanged(ctx context.Context, tx *sqlx.Tx, volume, dir, name string, size int64, modified time.Time, force bool) error {
	var rows []struct {
		ID         int64  `db:"id"`
		Size       int64  `db:"file_size"`
		ModifiedNs int64  `db:"file_mtime_ns"`
		Modified   string `db:"file_modified_at"`
	}
	if err := tx.SelectContext(ctx, &rows, `SELECT id, file_size, file_mtime_ns, file_modified_at FROM file_registry
		WHERE volume_uuid = ? AND file_dir = ? AND file_name = ?`, volume, dir, name); err != nil {
		return fmt.Errorf("find the file recorded: %w", err)
	}
	for _, r := range rows { // one at most
		if !force && SameFile(r.Size, r.ModifiedNs, r.Modified, size, modified) {
			continue
		}
		if err := ForgetIn(ctx, tx, []int64{r.ID}); err != nil {
			return fmt.Errorf("forget changed file: %w", err)
		}
	}
	return nil
}

// maxInIDs is how many ids one IN (?) statement binds; SQLite allows 32,766
// variables per statement.
const maxInIDs = 10_000

// ExecIn runs query, whose one IN (?) takes ids, in batches of maxInIDs within
// tx, so any number of ids works.
func ExecIn(ctx context.Context, tx *sqlx.Tx, query string, ids []int64) error {
	for start := 0; start < len(ids); start += maxInIDs {
		q, args, err := sqlx.In(query, ids[start:min(start+maxInIDs, len(ids))])
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, tx.Rebind(q), args...); err != nil {
			return fmt.Errorf("ids %d–%d: %w", start, min(start+maxInIDs, len(ids))-1, err)
		}
	}
	return nil
}

// UnderAny is an SQL condition, with its arguments, matching a row whose
// column (a folder in source-path form) is one of dirs or below one: a range
// per folder (dir, dir+"/", dir+"0"), so it seeks and needs no LIKE escaping.
// With no dirs it matches nothing.
func UnderAny(column string, dirs []string) (string, []any) {
	if len(dirs) == 0 {
		return "0", nil
	}
	conds := make([]string, 0, len(dirs))
	args := make([]any, 0, 3*len(dirs))
	for _, d := range dirs {
		// trimmed, or "/" becomes the range ["//", "/0"), which matches nothing
		d = strings.TrimSuffix(d, "/")
		conds = append(conds, fmt.Sprintf("(%[1]s = ? OR (%[1]s >= ? AND %[1]s < ?))", column))
		args = append(args, d, d+"/", d+string(rune('/'+1)))
	}
	return "(" + strings.Join(conds, " OR ") + ")", args
}
