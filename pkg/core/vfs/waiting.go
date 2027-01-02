package vfs

import (
	"context"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/db"
)

// Waiting is the one rule for which planned files wait for a copy: those not in
// the library that nothing keeps out. A file left out (db.LeftOut) or in a folder
// the library ignores is hidden: it keeps its place in the plan, and the review
// edits made on it, until a plan is next made, but is shown in no folder, counted
// in no total and copied by no copy.
//
// Each condition is SQL with its arguments, about a file_registry row the query
// has joined under the name given. A reader adds only what it narrows to.
type Waiting struct{ ignored []string }

// WaitingUnder is the rule under settings' folder rules. Their folders match as
// spelled there: as stored they look at no disk, which a UI goroutine needs; a
// copy gives every spelling (config.Settings.Resolved), so no file recorded before
// a rename in letter case slips in.
func WaitingUnder(settings config.Settings) Waiting {
	return Waiting{settings.IgnoredFolders()}
}

// LoadWaiting is WaitingUnder the library's own settings, as stored. Call it
// before a transaction: that holds the one connection.
func LoadWaiting(ctx context.Context, database *db.DB) (Waiting, error) {
	settings, err := config.LoadSettings(ctx, database)
	return WaitingUnder(settings), err
}

// Files is the condition for a file that waits. One whose last copy failed does
// too: every copy tries it again.
func (w Waiting) Files(file string) (string, []any) {
	hidden, args := w.hidden(file)
	return "(" + file + ".placed = 0 AND NOT " + hidden + ")", args
}

// InReview is Files without those that failed: they stay where they were reviewed,
// so no edit moves them and no folder shows them.
func (w Waiting) InReview(file string) (string, []any) {
	files, args := w.Files(file)
	return "(" + files + " AND NOT " + db.FailedTransfer(file+".id") + ")", args
}

// hidden is the condition for a file kept out of the review and every copy.
func (w Waiting) hidden(file string) (string, []any) {
	ignored, args := w.inIgnored(file)
	return "(" + ignored + " OR " + db.LeftOut(file+".id") + ")", args
}

// inIgnored is the condition for a file in an ignored folder.
func (w Waiting) inIgnored(file string) (string, []any) {
	return db.UnderAny(file+".file_dir", w.ignored)
}
