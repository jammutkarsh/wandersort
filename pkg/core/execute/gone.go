package execute

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/db"
	wspath "github.com/jammutkarsh/wandersort/pkg/path"
	"github.com/jammutkarsh/wandersort/pkg/volume"
)

// driveLookAge is how long the name of the drive behind a device number is
// trusted. Asking can take a third of a second, too slow for every photo;
// ejecting a card and mounting another, which may get its number, takes longer.
const driveLookAge = 2 * time.Second

// deletions tells a photo the user deleted from one whose drive isn't here.
// Only the first may be skipped, so whatever it can't tell is no deletion.
type deletions struct {
	volumeOf func(path string) string // "" where a name can't prove the drive is there
	looks    map[uint64]driveLook     // by device number
}

type driveLook struct {
	volume string
	at     time.Time
}

// photo reports whether the file was deleted, and whether so was every copy of
// it the scan found and left out of the plan: one still there, or on a drive
// that isn't, can take its place.
func (d *deletions) photo(ctx context.Context, database *db.DB, fileID int64) (deleted, everyCopy bool, err error) {
	var copies []struct {
		Dir    string `db:"file_dir"`
		Name   string `db:"file_name"`
		Volume string `db:"volume_uuid"`
	}
	if err := database.SQL.SelectContext(ctx, &copies, `
		SELECT file_dir, file_name, volume_uuid FROM file_registry
		WHERE placed = 0 AND id IN (
			SELECT ? UNION
			SELECT twin.file_id FROM file_metadata fm
			JOIN file_metadata twin ON twin.file_hash = fm.file_hash AND twin.file_sha256 = fm.file_sha256
			WHERE fm.file_id = ? AND NOT EXISTS (SELECT 1 FROM virtual_fs_entries ve WHERE ve.file_id = twin.file_id))
		ORDER BY id != ?`,
		fileID, fileID, fileID); err != nil {
		return false, false, fmt.Errorf("find the copies of a missing file: %w", err)
	}
	for _, c := range copies { // the file itself first
		if !d.deleted(filepath.Join(wspath.FromSourcePath(c.Dir), c.Name), c.Volume) {
			return deleted, false, nil
		}
		deleted = true
	}
	return deleted, deleted, nil
}

// deleted reports whether nothing is at p while the drive it was scanned from
// is there: the nearest folder above p that exists is on that drive. An
// unplugged drive's is on another one, an empty mount folder left behind too.
func (d *deletions) deleted(p, drive string) bool {
	if drive == "" {
		return false
	}
	dir := filepath.Dir(p)
	info, err := os.Lstat(dir)
	for errors.Is(err, fs.ErrNotExist) && dir != filepath.Dir(dir) {
		dir = filepath.Dir(dir)
		info, err = os.Lstat(dir)
	}
	// not a plain folder: a link or a Windows mount point, to a drive that may not be here
	if err != nil || !info.IsDir() || d.volume(dir, info) != drive {
		return false
	}
	// asked last: the drive may have come back since the copy missed the file
	_, err = os.Lstat(p)
	return errors.Is(err, fs.ErrNotExist)
}

// volume names the drive dir is on, "" when it can't be told.
func (d *deletions) volume(dir string, info fs.FileInfo) string {
	device, ok := volume.Device(info)
	if !ok {
		return d.volumeOf(dir)
	}
	look, ok := d.looks[device]
	if !ok || time.Since(look.at) > driveLookAge {
		look = driveLook{at: time.Now()}
		look.volume = d.volumeOf(dir)
		d.looks[device] = look
	}
	return look.volume
}
