package explain

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
	"testing"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/db"
)

func TestError(t *testing.T) {
	denied := &fs.PathError{Op: "open", Path: "/x", Err: syscall.EACCES}
	_, missing := os.Open("/definitely/not/here")
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"permission, wrapped", fmt.Errorf("scan: %w", denied), explanations[5].sentence},
		// the folder asked for is fine: it is the app's own list that is locked
		{"unreadable history", fmt.Errorf("%w: %w", config.ErrHistoryUnreadable, denied), explanations[4].sentence},
		{"missing path", missing, explanations[6].sentence},
		{"full drive", fmt.Errorf("copy: %w", syscall.ENOSPC), explanations[2].sentence},
		{
			"old hashes, wrapped", fmt.Errorf("app db: %w", db.ErrOldHashes),
			"This library was made by an older version and can't be opened. Nothing in it was changed. Start a new library in another folder, then add this one's folder to it, and any folders you hadn't finished copying.",
		},
		{"already plain", errors.New("that folder is inside the library"), "that folder is inside the library"},
		// a known cause in one failure must not hide the others
		{
			"joined", errors.Join(fmt.Errorf("copy: %w", syscall.ENOSPC), errors.New("could not reopen")),
			explanations[2].sentence + "\ncould not reopen",
		},
		{
			"several %w stay whole", fmt.Errorf("%w: worker 2: %w", errors.New("exiftool stopped"), errors.New("broken pipe")),
			"exiftool stopped: worker 2: broken pipe",
		},
	}
	for _, tt := range tests {
		if got := Error(tt.err); got != tt.want {
			t.Errorf("%s: Error = %q, want %q", tt.name, got, tt.want)
		}
	}
}
