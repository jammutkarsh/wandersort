// Package explain words errors as sentences a person can act on, for every
// front end.
package explain

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"syscall"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/db"
	"github.com/jammutkarsh/wandersort/pkg/lock"
)

// explanations is the plain sentence for the system errors people meet most, in match order.
var explanations = []struct {
	cause    error
	sentence string
}{
	{context.Canceled, "Stopped."},
	{lock.ErrHeld, "WanderSort is already open on this library. Close the other window first."},
	{syscall.ENOSPC, "The drive is full. Free some space, then try again."},
	{syscall.EROFS, "That drive is read-only. Pick a different folder or drive."},
	{config.ErrHistoryUnreadable, "WanderSort can't read its own list of the folders you used before, so it stopped rather than guess. Make the files libraries and sources in its app folder (.wandersort) readable, then try again."},
	{fs.ErrPermission, "WanderSort isn't allowed to use that folder. Check the folder's permissions, then try again."},
	{fs.ErrNotExist, "That folder or file isn't there. If it is on a drive, check the drive is plugged in."},
	{syscall.EIO, "The drive stopped answering. Check its cable, then try again."},
	{syscall.ENODEV, "The drive stopped answering. Check its cable, then try again."},
	{config.ErrBackupOnly, "This library's database is missing, but its backup is there. Restore the database from the backup to open it."},
	{db.ErrOldHashes, "This library was made by an older version and can't be opened. Nothing in it was changed. Start a new library in another folder, then add this one's folder to it, and any folders you hadn't finished copying."},
}

// Error is err as a sentence a person can act on. Errors it does not know
// are already worded for people, so they pass through; the log keeps every cause.
func Error(err error) string {
	// errors.Join is several failures, one per line, each explained on its
	// own; a fmt.Errorf with several %w reads differently and stays whole
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var raw, lines []string
		for _, part := range joined.Unwrap() {
			raw = append(raw, part.Error())
			lines = append(lines, Error(part))
		}
		if strings.Join(raw, "\n") == err.Error() {
			return strings.Join(lines, "\n")
		}
	}
	if db.Damaged(err) {
		return "This library's database is damaged. Restore it from its backup; the photos in the library are not affected."
	}
	for _, e := range explanations {
		if errors.Is(err, e.cause) {
			return e.sentence
		}
	}
	return err.Error()
}
