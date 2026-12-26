package db

import (
	"context"
	"fmt"
	stdpath "path"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
)

// Where a planned file stands, with no status column: placed once
// file_registry.placed is set, failed while it has a TRANSFER error, pending
// otherwise. Phases use these helpers rather than writing the columns.

// PendingTransfer is the SQL predicate for "unplaced, no TRANSFER error".
// fileID is the caller's file id expression (vfe.file_id, ...).
func PendingTransfer(fileID string) string {
	return fmt.Sprintf(`(%[1]s IN (SELECT id FROM file_registry WHERE placed = 0)
		AND %[1]s NOT IN (SELECT file_id FROM errors WHERE stage = '%[2]s'))`, fileID, StageTransfer)
}

// LeftOut is the SQL predicate for "the library leaves this file out": still
// recorded, and planned until a plan is next made, but shown in no folder of
// the plan, counted in no planned total and copied by no copy. It matches the
// list itself, so a file of a listed content is out however it came to be
// planned; the list drives the join, so its index answers it.
// One in a folder copied as is is not out (left_out_as_is).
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

// ForgetChanged forgets the registry row at dir/name on volume when the file
// there is no longer the one recorded, or always when force is set; dependants
// cascade. Changed means another size, or a modification time that differs both
// as an instant and as wall clock: a time zone change moves only one of the two.
func ForgetChanged(ctx context.Context, tx *sqlx.Tx, volume, dir, name string, size int64, modified time.Time, force bool) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM file_registry
		WHERE volume_uuid = ? AND file_dir = ? AND file_name = ?
		AND (file_size != ? OR (file_mtime_ns != ? AND file_modified_at != ?) OR ?)`,
		volume, dir, name, size, modified.UnixNano(), FormatTime(modified), force); err != nil {
		return fmt.Errorf("forget changed file: %w", err)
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
