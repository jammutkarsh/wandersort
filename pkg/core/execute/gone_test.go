package execute

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/jammutkarsh/wandersort/pkg/db"
	"github.com/jammutkarsh/wandersort/pkg/db/dbtest"
	"github.com/jammutkarsh/wandersort/pkg/logger"
	"github.com/jammutkarsh/wandersort/pkg/volume"
)

// seedOnDrive plans a photo at src, recorded on drive.
func seedOnDrive(t *testing.T, d *db.DB, id int64, src, drive string) {
	t.Helper()
	const content = "hello"
	writeSource(t, src, content)
	dbtest.SeedFile(t, d, id, filepath.Dir(src), filepath.Base(src), int64(len(content)))
	dbtest.SeedHash(t, d, id, hashOf(content))
	if _, err := d.SQL.Exec(`UPDATE file_registry SET volume_uuid = ? WHERE id = ?`, drive, id); err != nil {
		t.Fatal(err)
	}
}

func writeSource(t *testing.T, src, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func remove(t *testing.T, p string) {
	t.Helper()
	if err := os.RemoveAll(p); err != nil {
		t.Fatal(err)
	}
}

// A photo deleted from a drive that is there is skipped and stays planned.
// Whenever its drive isn't there, or can't be told, it is a failure: it may be
// on a drive that comes back.
func TestRunSkipsOnlyPhotosDeletedFromADriveThatIsThere(t *testing.T) {
	const drive, computer = "the-drive", "the-computer"
	for _, tc := range []struct {
		name     string
		recorded string // the drive the scan recorded
		now      string // what the mount folder, or the nearest one above it, is on
		change   func(t *testing.T, mount, src string)
		gone     bool
	}{
		{"the photo deleted", drive, drive, func(t *testing.T, _, src string) { remove(t, src) }, true},
		{"its folder deleted", drive, drive, func(t *testing.T, _, src string) { remove(t, filepath.Dir(src)) }, true},
		{"unplugged, the mount folder gone", drive, computer, func(t *testing.T, mount, _ string) { remove(t, mount) }, false},
		{"unplugged, an empty mount folder left", drive, computer, func(t *testing.T, mount, src string) { remove(t, filepath.Dir(src)) }, false},
		{"another drive at that path", drive, "another-drive", func(t *testing.T, _, src string) { remove(t, src) }, false},
		{"a drive that can't be told now", drive, "", func(t *testing.T, _, src string) { remove(t, src) }, false},
		{"a drive the scan didn't know", "", drive, func(t *testing.T, _, src string) { remove(t, src) }, false},
		{"a drive never known, as a network share", "", "", func(t *testing.T, _, src string) { remove(t, src) }, false},
		{"its folder moved to a drive not there, a link left", drive, drive, func(t *testing.T, mount, src string) {
			remove(t, filepath.Dir(src))
			if err := os.Symlink(filepath.Join(mount, "not-mounted"), filepath.Dir(src)); err != nil {
				t.Skip(err)
			}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, out := dbtest.New(t), libraryDir(t)
			mount := filepath.Join(t.TempDir(), "mount")
			src := filepath.Join(mount, "DCIM", "photo.jpg")
			seedOnDrive(t, d, 1, src, tc.recorded)
			dbtest.SeedEntry(t, d, 1, src, "2024/photo.jpg")
			dbtest.SeedTransferError(t, d, 1, "an earlier copy missed it")
			seedApproved(t, d, 2, "2024/here.jpg", "world")
			tc.change(t, mount, src)
			o := Options{volumeOf: func(string) string { return tc.now }}
			want, status := Report{Done: 1, Failed: 1, Bytes: 5}, stateFailed
			if tc.gone {
				want, status = Report{Done: 1, Gone: 1, Bytes: 5}, statePending
			}

			dry := o
			dry.DryRun = true
			if rep, err := Run(context.Background(), d, logger.NewNoopLogger(), out, dry); err != nil || rep != want {
				t.Errorf("dry run = %+v, %v; want %+v", rep, err, want)
			}
			if rep, err := Run(context.Background(), d, logger.NewNoopLogger(), out, o); err != nil || rep != want {
				t.Errorf("copy = %+v, %v; want %+v", rep, err, want)
			}
			if got, _ := rowStatus(t, d, 1); got != status {
				t.Errorf("status = %q, want %q", got, status)
			}
		})
	}
}

// A photo that comes back is copied: skipping it took nothing off the plan.
func TestRunCopiesASkippedPhotoThatCameBack(t *testing.T) {
	d, out := dbtest.New(t), libraryDir(t)
	src := filepath.Join(t.TempDir(), "photo.jpg")
	seedOnDrive(t, d, 1, src, "the-drive")
	dbtest.SeedEntry(t, d, 1, src, "2024/photo.jpg")
	remove(t, src)
	o := Options{volumeOf: func(string) string { return "the-drive" }}
	if rep, err := Run(context.Background(), d, logger.NewNoopLogger(), out, o); err != nil || rep.Gone != 1 {
		t.Fatalf("copy = %+v, %v; want the photo skipped", rep, err)
	}
	writeSource(t, src, "hello")
	if rep, err := Run(context.Background(), d, logger.NewNoopLogger(), out, o); err != nil || rep.Done != 1 || rep.Gone != 0 {
		t.Errorf("copy = %+v, %v; want the photo copied", rep, err)
	}
}

// A drive plugged in just after the copy missed its photo is there, and so is
// the photo: nobody deleted it.
func TestRunFailsAPhotoWhoseDriveCameBackAsItLooked(t *testing.T) {
	d, out := dbtest.New(t), libraryDir(t)
	src := filepath.Join(t.TempDir(), "photo.jpg")
	seedOnDrive(t, d, 1, src, "the-drive")
	dbtest.SeedEntry(t, d, 1, src, "2024/photo.jpg")
	remove(t, src)
	o := Options{volumeOf: func(string) string {
		writeSource(t, src, "hello")
		return "the-drive"
	}}
	if rep, err := Run(context.Background(), d, logger.NewNoopLogger(), out, o); err != nil || rep.Failed != 1 || rep.Gone != 0 {
		t.Errorf("copy = %+v, %v; want a failure", rep, err)
	}
}

// The plan holds one copy of a photo found twice. Deleting that one doesn't
// pass the photo over while the other copy is there, or may be.
func TestRunFailsADeletedPhotoWithAnotherCopyLeft(t *testing.T) {
	for _, tc := range []struct {
		name         string
		otherDrive   string
		otherDeleted bool
		gone         bool
	}{
		{"the other copy is there", "the-drive", false, false},
		{"the other copy's drive is unplugged", "unplugged", true, false},
		{"both deleted", "the-drive", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, out := dbtest.New(t), libraryDir(t)
			dir := t.TempDir()
			src, other := filepath.Join(dir, "photo.jpg"), filepath.Join(dir, "copies", "photo.jpg")
			seedOnDrive(t, d, 1, src, "the-drive")
			dbtest.SeedEntry(t, d, 1, src, "2024/photo.jpg")
			seedOnDrive(t, d, 2, other, tc.otherDrive)
			remove(t, src)
			if tc.otherDeleted {
				remove(t, other)
			}
			o := Options{volumeOf: func(string) string { return "the-drive" }}
			rep, err := Run(context.Background(), d, logger.NewNoopLogger(), out, o)
			want := Report{Failed: 1}
			if tc.gone {
				want = Report{Gone: 1}
			}
			if err != nil || rep != want {
				t.Errorf("copy = %+v, %v; want %+v", rep, err, want)
			}
		})
	}
}

// On this computer's own disk, asked for real.
func TestRunSkipsAPhotoDeletedFromThisComputer(t *testing.T) {
	d, out := dbtest.New(t), libraryDir(t)
	src := filepath.Join(t.TempDir(), "trip", "photo.jpg")
	seedOnDrive(t, d, 1, src, "")
	dbtest.SeedEntry(t, d, 1, src, "2024/photo.jpg")
	drive := volume.ForPath(filepath.Dir(src))
	if drive == "" {
		t.Skip("this computer names no volumes")
	}
	if _, err := d.SQL.Exec(`UPDATE file_registry SET volume_uuid = ?`, drive); err != nil {
		t.Fatal(err)
	}
	remove(t, filepath.Dir(src))
	if rep, err := Run(context.Background(), d, logger.NewNoopLogger(), out, Options{}); err != nil || rep.Gone != 1 || rep.Failed != 0 {
		t.Errorf("copy = %+v, %v; want the photo skipped", rep, err)
	}
}

// A card swapped for another during a copy may get the first one's path and
// device number, so what drive that number names is asked again in time.
func TestDeletionsNoticesASwappedCard(t *testing.T) {
	src := filepath.Join(t.TempDir(), "photo.jpg")
	card := "card-a"
	d := deletions{volumeOf: func(string) string { return card }, looks: map[uint64]driveLook{}}
	if !d.deleted(src, "card-a") {
		t.Fatal("a photo missing from the card that is there is not told as deleted")
	}
	card = "card-b"
	for device, look := range d.looks {
		look.at = look.at.Add(-driveLookAge)
		d.looks[device] = look
	}
	if d.deleted(src, "card-a") {
		t.Error("a photo on the card taken out is told as deleted")
	}
}
