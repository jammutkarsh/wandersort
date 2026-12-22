package library

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/jammutkarsh/wandersort/pkg/path"
)

// KnownFiles is where the library's files are now, opening it first: a full
// path for each content (the file_hash a scan stored): its copy in the library,
// else the file planned to be copied, else any. A file no scan could read is
// left out. dir is the library folder read: compare it before writing the
// answer anywhere, since a switch may have come before or after.
func (s *Session) KnownFiles(ctx context.Context) (dir string, files map[string]string, err error) {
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
	rows, err := s.DB().SQL.QueryContext(ctx, `
		SELECT fm.file_hash, fr.file_dir, fr.file_name, fr.placed FROM file_registry fr
		JOIN file_metadata fm ON fm.file_id = fr.id
		LEFT JOIN virtual_fs_entries vfe ON vfe.file_id = fr.id
		ORDER BY fr.placed DESC, vfe.id IS NULL, fr.id`)
	if err != nil {
		return "", nil, fmt.Errorf("list the library's files: %w", err)
	}
	defer rows.Close()
	dir, files = s.OutputDir(), map[string]string{}
	for rows.Next() {
		var content, folder, name string
		var placed bool
		if err := rows.Scan(&content, &folder, &name, &placed); err != nil {
			return "", nil, fmt.Errorf("list the library's files: %w", err)
		}
		if files[content] != "" {
			continue
		}
		file := filepath.Join(path.FromSourcePath(folder), name)
		if placed { // recorded relative to the library, which may have moved
			file = filepath.Join(dir, file)
		}
		files[content] = file
	}
	if err := rows.Err(); err != nil {
		return "", nil, fmt.Errorf("list the library's files: %w", err)
	}
	return dir, files, nil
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
