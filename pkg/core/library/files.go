package library

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/db"
	"github.com/jammutkarsh/wandersort/pkg/path"
)

// LibraryFile is one content the library knows, where a file of it is now.
type LibraryFile struct {
	Content    string `db:"file_hash"` // as a scan stored it
	Path       string `db:"-"`         // full: in the library once copied, else its source
	Size       int64  `db:"file_size"`
	ModifiedNs int64  `db:"file_mtime_ns"`    // Unix nanoseconds, 0 from a release that didn't record them
	Modified   string `db:"file_modified_at"` // wall clock, as db.FormatTime writes it
	Copied     bool   `db:"placed"`           // Path is in the library; the times are still its source's
	// Taken is when it was shot, wall clock, as the plan has it: what to list
	// files by. Zero when it has no date at all. For photos only: a video's time may
	// need the files around it (Session.CopiedInOrder).
	Taken time.Time `db:"-"`
	// Ratio is its width over its height, upright as it is shown. 0 when the scan
	// recorded no size, or for a video or a HEIC not how it is turned (a video read by
	// a release that didn't ask, a HEIC whose EXIF was stripped): only the file itself
	// tells then.
	Ratio float64 `db:"-"`
}

// IsAt reports whether info, of the file at Path now, is still of the file
// recorded: by the rule a scan has for a changed file, and for a copied one also
// with the time a drive with coarser times keeps (db.SameCopy). So it can't see a
// copied file edited in the library that kept its size and had its time put back in
// whole seconds; check --full reads the bytes and does.
func (f LibraryFile) IsAt(info fs.FileInfo) bool {
	if f.Copied {
		return db.SameCopy(f.Size, f.ModifiedNs, f.Modified, info.Size(), info.ModTime())
	}
	return db.SameFile(f.Size, f.ModifiedNs, f.Modified, info.Size(), info.ModTime())
}

// KnownFiles is where the library's files are now, opening it first: a full
// path for each content: its copy in the library, else the file planned to be
// copied, else any. A file no scan could read is left out. dir is the library
// folder read: compare it before writing the answer anywhere, since a switch
// may have come before or after.
func (s *Session) KnownFiles(ctx context.Context) (dir string, files map[string]string, err error) {
	dir, known, err := s.contents(ctx, func(config.Settings) (string, []any) {
		return `ORDER BY fr.placed DESC, vfe.id IS NULL, fr.id`, nil
	})
	if err != nil {
		return "", nil, err
	}
	files = make(map[string]string, len(known))
	for _, f := range known {
		files[f.Content] = f.Path
	}
	return dir, files, nil
}

// PlannedAndCopied is every image planned (one whose copy failed too) or
// copied, one for each content, opening the library first: those planned in
// the order they are copied, then those copied, the last added first. No
// video, raw photo or sidecar, and none planned from a folder the library
// ignores now or left out, which no copy brings in (see execute.Pending). dir is as
// KnownFiles gives it.
func (s *Session) PlannedAndCopied(ctx context.Context) (dir string, files []LibraryFile, err error) {
	return s.contents(ctx, func(settings config.Settings) (string, []any) {
		ignored, args := db.UnderAny("fr.file_dir", settings.IgnoredFolders())
		return `WHERE fr.media_type = ? AND (fr.placed = 1 OR (vfe.id IS NOT NULL AND NOT ` + ignored + ` AND NOT ` + db.LeftOut("fr.id") + `))
		ORDER BY fr.placed, CASE fr.placed WHEN 1 THEN -fr.id ELSE vfe.id END`, append([]any{classifier.MediaTypeImage}, args...)
	})
}

// contents reads the files the library knows that rest, an SQL tail made from
// the library's settings, picks: the first of each content in its order, with
// the library folder read.
func (s *Session) contents(ctx context.Context, rest func(config.Settings) (tail string, args []any)) (dir string, files []LibraryFile, err error) {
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
	tail, args := rest(s.Settings()) // held: no save lands before the read ends
	dir = s.OutputDir()
	all, err := readFiles(ctx, s.DB(), dir, tail, args...)
	if err != nil {
		return "", nil, err
	}
	seen := map[string]bool{}
	for _, f := range all {
		if !seen[f.Content] {
			seen[f.Content] = true
			files = append(files, f)
		}
	}
	return dir, files, nil
}

// readFiles reads the files with a content that tail, the end of an SQL query over
// file_registry fr, file_metadata fm and virtual_fs_entries vfe, picks; dir is the
// library folder.
func readFiles(ctx context.Context, d *db.DB, dir, tail string, args ...any) (files []LibraryFile, err error) {
	rows, err := d.SQL.QueryxContext(ctx, `
		SELECT fm.file_hash, fr.file_dir, fr.file_name, fr.placed, fr.file_size, fr.file_mtime_ns, fr.file_modified_at, fr.media_type,
			fm.exif_date_time_original, fm.exif_creation_date, fm.exif_create_date, fm.exif_media_create_date,
			COALESCE(fm.exif_image_width, 0) AS width, COALESCE(fm.exif_image_height, 0) AS height,
			COALESCE(fm.exif_orientation, 0) AS orientation
		FROM file_registry fr
		JOIN file_metadata fm ON fm.file_id = fr.id
		LEFT JOIN virtual_fs_entries vfe ON vfe.file_id = fr.id `+tail, args...)
	if err != nil {
		return nil, fmt.Errorf("list the library's files: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var row struct {
			LibraryFile
			vfs.Dates
			Dir         string `db:"file_dir"`
			Name        string `db:"file_name"`
			Media       string `db:"media_type"`
			Width       int64  `db:"width"`
			Height      int64  `db:"height"`
			Orientation int64  `db:"orientation"`
		}
		if err := rows.StructScan(&row); err != nil {
			return nil, fmt.Errorf("list the library's files: %w", err)
		}
		row.Path = filepath.Join(path.FromSourcePath(row.Dir), row.Name)
		if row.Copied { // recorded relative to the library, which may have moved
			row.Path = filepath.Join(dir, row.Path)
		}
		dates := row.Dates
		dates.Name, dates.Media, dates.Modified, dates.ModifiedNs = row.Name, row.Media, row.LibraryFile.Modified, row.LibraryFile.ModifiedNs
		row.Taken = dates.CaptureTime()
		// both hold a turn of their own, so they may be shown on their side with no orientation recorded
		turnsItself := row.Media == classifier.MediaTypeVideo || strings.EqualFold(filepath.Ext(row.Name), ".heic")
		turnKnown := row.Orientation > 0 || !turnsItself
		if row.Width > 0 && row.Height > 0 && turnKnown {
			row.Ratio = float64(row.Width) / float64(row.Height)
			if row.Orientation >= 5 && row.Orientation <= 8 { // stored on its side
				row.Ratio = 1 / row.Ratio
			}
		}
		files = append(files, row.LibraryFile)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the library's files: %w", err)
	}
	return files, nil
}

// LibrarySize is the bytes of every file copied into the open library. Like
// State it opens nothing, so a front end can show it at any time: ErrNotOpen
// while no library is open.
func (s *Session) LibrarySize(ctx context.Context) (bytes int64, err error) {
	ctx, cancel := s.bound(ctx)
	defer cancel()
	done, err := s.Work.StartOnLibrary()
	if err != nil {
		return 0, err
	}
	defer done()
	d := s.DB()
	if d == nil {
		return 0, ErrNotOpen
	}
	if err := d.SQL.GetContext(ctx, &bytes, `SELECT COALESCE(SUM(file_size), 0) FROM file_registry WHERE placed = 1`); err != nil {
		return 0, fmt.Errorf("add up the library's files: %w", err)
	}
	return bytes, nil
}
