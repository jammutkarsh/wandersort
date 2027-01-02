package library

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/location"
	"github.com/jammutkarsh/wandersort/pkg/path"
)

// LeftOutFile is one content the library leaves out.
type LeftOutFile struct {
	Content string `db:"file_hash"` // as a scan stored it
	Label   string `db:"label"`     // why, as LeaveOut was given it
	Added   string `db:"added_at"`  // wall clock, as db.FormatTime writes it
	Path    string `db:"-"`         // full, of one file with it; "" when none is recorded any more
	// AsIs is true when it is copied all the same, from a folder copied as is
	// (Path): on the list, but not left out while that rule stands
	AsIs bool `db:"as_is"`
}

// LeaveOut keeps every file of contents (a LibraryFile.Content each, any
// number) out of the library in dir, with label saying why: every copy of them,
// now and on every later scan, until PutBack. The photos of one shot go
// together, whichever was asked for: a RAW, its JPG and an edited version
// (IMG_E…), of one name, second and device in one folder, and their Live Photo
// video and sidecars with them. Files already copied stay, and what is still to
// copy of their shots does unless asked for by itself. So does every file in a
// folder copied as is, which is copied whole: answer.AsIs names the contents
// that are copied all the same, so say that they stay. The rule decides,
// whenever it was made: take it away and what is on the list is left out there
// too.
//
// No plan is made: the files are out of the review, its totals and any copy
// once this returns, and Organise edits stay, those on a folder it empties too.
// The plan changed, so an open review is stale (Review.Stale).
//
// answer.Added is the contents not left out before, what an undo puts back, the
// other photos of the shots among them; one that was keeps its first label and
// date. answer.Unknown is those the library has no record of (never scanned,
// not read yet, or forgotten since): nothing is saved for them, so ask again
// once a scan has read them. Refused beside a scan, copy or check (*BusyError),
// for a library switched away from (ErrLibraryChanged) and where there is none
// (ErrNotOpen).
func (s *Session) LeaveOut(ctx context.Context, dir string, contents []string, label string) (answer vfs.LeaveOutAnswer, err error) {
	ctx, cancel := s.bound(ctx)
	defer cancel()
	done, err := s.rewrite(ctx, dir)
	if err != nil {
		return vfs.LeaveOutAnswer{}, err
	}
	defer done()
	answer, err = vfs.LeaveOut(ctx, s.DB(), s.folderRules(ctx, s.Settings()), contents, label)
	if err != nil || len(answer.Added) > 0 {
		s.Work.plan.Add(1)
	}
	return answer, err
}

// PutBack takes contents off the list LeaveOut made, for the library in dir,
// and with a photo every other of its shot, whichever was left out. One not on
// it is skipped, without an error: so is a video or sidecar the Left out row
// shows because its photo is out, which comes back with that photo. Until a
// plan is made again the files are still where the plan had them, so they are
// back there once this returns and Organise edits stay. Unless the list ends up
// empty it reads every file not copied yet, about as long as LeaveOut takes, so
// put many back in one call. A plan made since has no place for them: a new one
// is made, as for a settings change (see UpdateSettings), refused with
// ErrDiscardsEdits, nothing changed, while Organise edits wait, unless
// overEdits. Only then is places asked for the location database that plan
// names places from, with the library free meanwhile. The plan changed either
// way. Refused as LeaveOut is.
func (s *Session) PutBack(ctx context.Context, dir string, contents []string, places func(context.Context) (*location.Resolver, error), overEdits bool) error {
	ctx, cancel := s.bound(ctx)
	defer cancel()
	replan, err := s.putBack(ctx, dir, contents, overEdits, nil)
	if err != nil || !replan {
		return err
	}
	resolver, err := places(ctx)
	if err != nil {
		return fmt.Errorf("location database: %w", err)
	}
	_, err = s.putBack(ctx, dir, contents, overEdits, func(cfg *config.Configuration) error {
		resolved := cfg.Settings.Resolved(ctx, s.DB(), config.DiskSpelling)
		_, err := vfs.Propose(ctx, s.DB(), resolver, cfg, resolved.FolderRules, s.log, s.planStep(), contents...)
		return err
	})
	return err
}

// putBack is one try of PutBack. When it takes a new plan, propose makes it;
// with none, replan is true and nothing was changed.
func (s *Session) putBack(ctx context.Context, dir string, contents []string, overEdits bool, propose func(*config.Configuration) error) (replan bool, err error) {
	done, err := s.rewrite(ctx, dir)
	if err != nil {
		return false, err
	}
	defer done()
	cfg := s.Configuration()
	replan, err = vfs.PutBack(ctx, s.DB(), s.folderRules(ctx, cfg.Settings), contents)
	if err != nil || !replan {
		s.Work.plan.Add(1)
		return false, err
	}
	if !overEdits {
		if n, err := vfs.CountEdits(dir); err != nil || n > 0 {
			return false, ErrDiscardsEdits
		}
	}
	if propose == nil {
		return true, nil
	}
	s.Work.plan.Add(1)
	if err := propose(cfg); err != nil {
		return false, fmt.Errorf("re-plan: %w", err)
	}
	return false, nil
}

// folderRules is settings' folder rules as a copy matches them: every spelling,
// looked up on disk for a bounded time.
func (s *Session) folderRules(ctx context.Context, settings config.Settings) []config.FolderRule {
	return settings.Resolved(ctx, s.DB(), config.DiskSpelling).FolderRules
}

// rewrite holds the library in dir, opened if it is there, for a change to its
// plan: refused beside a job (*BusyError) and once switched away from
// (ErrLibraryChanged).
func (s *Session) rewrite(ctx context.Context, dir string) (done func(), err error) {
	enter, err := s.Work.StartRewrite()
	if err != nil {
		return nil, err
	}
	if done, err = enter(); err != nil {
		return nil, err
	}
	if s.OutputDir() != dir {
		err = ErrLibraryChanged
	} else {
		err = s.openExisting(ctx)
	}
	if err != nil {
		done()
		return nil, err
	}
	return done, nil
}

// LeftOut is every content left out, in the order it was, opening the library
// first. dir is as KnownFiles gives it.
func (s *Session) LeftOut(ctx context.Context) (dir string, files []LeftOutFile, err error) {
	ctx, cancel := s.bound(ctx)
	defer cancel()
	done, err := s.Work.StartOnLibrary()
	if err != nil {
		return "", nil, err
	}
	defer done()
	if err := s.openExisting(ctx); err != nil {
		return "", nil, err
	}
	var rows []struct {
		LeftOutFile
		Dir    string `db:"file_dir"`
		Name   string `db:"file_name"`
		Placed bool   `db:"placed"`
	}
	if err := s.DB().SQL.SelectContext(ctx, &rows, `
		SELECT lo.file_hash, lo.label, lo.added_at, COALESCE(fr.file_dir, '') AS file_dir,
			COALESCE(fr.file_name, '') AS file_name, COALESCE(fr.placed, 0) AS placed,
			COALESCE(fr.placed = 0 AND fr.id IN (SELECT file_id FROM left_out_as_is), 0) AS as_is
		FROM left_out lo
		LEFT JOIN file_metadata fm ON fm.file_hash = lo.file_hash
		LEFT JOIN file_registry fr ON fr.id = fm.file_id
		ORDER BY lo.rowid, fr.placed DESC, as_is DESC, fr.id`); err != nil {
		return "", nil, fmt.Errorf("list the files left out: %w", err)
	}
	dir = s.OutputDir()
	for _, r := range rows {
		if n := len(files); n > 0 && files[n-1].Content == r.Content {
			continue // another copy of it
		}
		if r.Name != "" {
			r.Path = filepath.Join(path.FromSourcePath(r.Dir), r.Name)
			if r.Placed { // recorded relative to the library, which may have moved
				r.Path = filepath.Join(dir, r.Path)
			}
		}
		files = append(files, r.LeftOutFile)
	}
	return dir, files, nil
}
