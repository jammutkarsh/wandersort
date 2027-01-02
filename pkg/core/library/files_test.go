package library

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/core/execute"
	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/core/workflow"
	"github.com/jammutkarsh/wandersort/pkg/db/dbtest"
	"github.com/jammutkarsh/wandersort/pkg/install/installtest"
	"github.com/jammutkarsh/wandersort/pkg/logger"
	"github.com/jammutkarsh/wandersort/pkg/path"
)

// Every file the library knows can be opened where KnownFiles says: at its
// source before a copy, in the library after it, and still once the library
// folder was moved.
func TestKnownFilesFollowACopyAndAMove(t *testing.T) {
	ctx := context.Background()
	exiftool := installtest.Exiftool(t)
	s := testSession(t)
	base, err := path.New().RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	day := time.Date(2024, 6, 3, 12, 0, 0, 0, time.UTC)
	writeSources(t, base, day, "aa/IMG_0001 (1).jpg", "trip/beach.jpg", "trip/hut.jpg")
	// one photo in two folders: the plan takes the one with the better name
	twin, planned := filepath.Join(base, "aa", "IMG_0001 (1).jpg"), []string{filepath.Join(base, "trip", "beach.jpg"), filepath.Join(base, "trip", "hut.jpg")}
	if err := os.WriteFile(twin, []byte("bytes of trip/beach.jpg"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Scan(ctx, []string{base}, false, workflow.Deps{
		Exiftool: func(context.Context) (string, error) { return exiftool, nil },
		Location: noPlaces,
	}); err != nil {
		t.Fatal(err)
	}
	r, err := s.Review(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var inReview []string
	for _, top := range r.Tree() {
		files, err := r.Files(ctx, top)
		if err != nil {
			t.Fatal(err)
		}
		inReview = append(inReview, files...)
	}
	if slices.Sort(inReview); !slices.Equal(inReview, planned) {
		t.Errorf("the review's files = %v, want %v", inReview, planned)
	}
	dir, before, err := s.KnownFiles(ctx)
	if err != nil || dir != s.OutputDir() {
		t.Fatalf("KnownFiles = %q, %v; want those of %q", dir, err, s.OutputDir())
	}
	if got := slices.Sorted(maps.Values(before)); !slices.Equal(got, planned) {
		t.Errorf("before a copy: %v, want the planned %v", got, planned)
	}
	if size, err := s.LibrarySize(ctx); err != nil || size != 0 {
		t.Errorf("size before a copy = %d, %v; want 0", size, err)
	}

	bytes := map[string]string{} // each content's, read at its source
	var total int64
	for content, file := range before {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		bytes[content], total = string(b), total+int64(len(b))
	}
	if _, err := s.Copy(ctx, execute.Options{}); err != nil {
		t.Fatal(err)
	}
	inLibrary := func(when string, s *Session) {
		t.Helper()
		dir, files, err := s.KnownFiles(ctx)
		if err != nil || dir != s.OutputDir() || len(files) != len(bytes) {
			t.Fatalf("%s: KnownFiles = %q, %v, %v; want %d files of %q", when, dir, files, err, len(bytes), s.OutputDir())
		}
		for content, file := range files {
			if b, err := os.ReadFile(file); err != nil || string(b) != bytes[content] {
				t.Errorf("%s: %s holds %q, %v; want %q", when, file, b, err, bytes[content])
			}
			if rel, err := filepath.Rel(dir, file); err != nil || !filepath.IsLocal(rel) {
				t.Errorf("%s: %s isn't in the library", when, file)
			}
		}
		if size, err := s.LibrarySize(ctx); err != nil || size != total {
			t.Errorf("%s: size = %d, %v; want %d", when, size, err, total)
		}
	}
	inLibrary("after the copy", s)

	s.Close()
	moved := filepath.Join(t.TempDir(), "another drive")
	if err := os.Rename(s.OutputDir(), moved); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.New()
	if err != nil {
		t.Fatal(err)
	}
	cfg.SetOutput(moved)
	again := New(cfg, logger.NewNoopLogger(), nil)
	t.Cleanup(again.Close)
	if err := again.Open(ctx); err != nil {
		t.Fatal(err)
	}
	inLibrary("after the move", again)
}

// Of the files with one content KnownFiles names the library's copy, else the
// planned one, else any, and none once the library forgot them all.
func TestKnownFilesTakesTheBestCopyLeft(t *testing.T) {
	ctx := context.Background()
	s := testSession(t)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	d := s.DB()
	dbtest.SeedFile(t, d, 1, "/card", "a.jpg", 1)
	dbtest.SeedFile(t, d, 2, "/phone", "a.jpg", 1)
	dbtest.SeedEntry(t, d, 2, "/phone/a.jpg", "2024/a.jpg")
	dbtest.SeedFile(t, d, 3, "2023", "a.jpg", 1)
	dbtest.SeedEntry(t, d, 3, "2023/a.jpg", "2023/a.jpg")
	dbtest.SeedPlaced(t, d, 3)
	for id := range int64(3) {
		dbtest.SeedHash(t, d, id+1, "a")
	}
	dbtest.SeedFile(t, d, 4, "/card", "unread.jpg", 1)

	for _, want := range []struct {
		file   string
		forget int64
	}{
		{filepath.Join(s.OutputDir(), "2023", "a.jpg"), 3},
		{filepath.FromSlash("/phone/a.jpg"), 2},
		{filepath.FromSlash("/card/a.jpg"), 1},
		{},
	} {
		_, files, err := s.KnownFiles(ctx)
		if err != nil || files["md5-of-a"] != want.file || len(files) > 1 {
			t.Errorf("KnownFiles = %v, %v; want only %q", files, err, want.file)
		}
		if err := d.Forget(ctx, []int64{want.forget}); err != nil {
			t.Fatal(err)
		}
	}
}

// A source whose time was put back in whole seconds is another file; a copy with
// such a time is the one recorded, on a drive that keeps no finer ones.
func TestIsAtAllowsCoarserTimesForACopyOnly(t *testing.T) {
	ctx := context.Background()
	base, err := path.New().RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, scan := scanned(t, base, "trip/beach.jpg")
	fine := time.Date(2024, 6, 3, 12, 0, 1, 123_456_700, time.UTC)
	if err := os.Chtimes(filepath.Join(base, "trip", "beach.jpg"), fine, fine); err != nil {
		t.Fatal(err)
	}
	scan()
	isAt := func(modified time.Time) bool {
		t.Helper()
		_, files, err := s.PlannedAndCopied(ctx)
		if err != nil || len(files) != 1 {
			t.Fatalf("PlannedAndCopied = %+v, %v; want one file", files, err)
		}
		if err := os.Chtimes(files[0].Path, modified, modified); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(files[0].Path)
		if err != nil {
			t.Fatal(err)
		}
		return files[0].IsAt(info)
	}
	if isAt(fine.Truncate(time.Second)) {
		t.Error("a planned file with its time cut to the second is the one recorded")
	}
	if !isAt(fine) {
		t.Error("a planned file as it was scanned isn't the one recorded")
	}
	if _, err := s.Copy(ctx, execute.Options{}); err != nil {
		t.Fatal(err)
	}
	if !isAt(fine) || !isAt(fine.Truncate(time.Second)) {
		t.Error("a copied file, its time as it was or cut to the second, isn't the one recorded")
	}
	if isAt(fine.Add(time.Minute)) {
		t.Error("a copied file edited a minute later is the one recorded")
	}
}

// A photo edited after a scan that kept its size, its time put back in whole seconds
// (exiftool -P does), is read again by the next one: its new date is on record and
// it is copied.
func TestScanSeesAnEditWithItsTimePutBack(t *testing.T) {
	ctx := context.Background()
	exiftool := installtest.Exiftool(t)
	base, err := path.New().RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, scan := scanned(t, base)
	fine := time.Date(2024, 6, 3, 12, 0, 1, 123_456_700, time.UTC)
	date := func(name, taken string, modified time.Time) (size int64) {
		t.Helper()
		p := filepath.Join(base, name)
		if out, err := exec.Command(exiftool, "-overwrite_original", "-Artist="+name, "-DateTimeOriginal="+taken, p).CombinedOutput(); err != nil {
			t.Fatalf("date the test photo: %v: %s", err, out)
		}
		if err := os.Chtimes(p, modified, modified); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}
	var before int64
	for _, name := range []string{"beach.jpg", "hut.jpg"} {
		f, err := os.Create(filepath.Join(base, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(jpeg.Encode(f, image.NewGray(image.Rect(0, 0, 8, 8)), nil), f.Close()); err != nil {
			t.Fatal(err)
		}
		before = date(name, "2024:06:03 12:00:00", fine)
	}
	scan()
	if after := date("hut.jpg", "2023:02:01 09:00:00", fine.Truncate(time.Second)); after != before {
		t.Fatalf("the edit made the photo %d bytes, %d before; want one that keeps its size", after, before)
	}
	scan()

	var taken string
	if err := s.DB().SQL.Get(&taken, `SELECT fm.exif_date_time_original FROM file_metadata fm JOIN file_registry fr ON fr.id = fm.file_id
		WHERE fr.file_name = 'hut.jpg'`); err != nil || taken != "2023:02:01 09:00:00" {
		t.Errorf("the edited photo's date on record = %q, %v; want the new one", taken, err)
	}
	if _, err := s.Copy(ctx, execute.Options{}); err != nil {
		t.Errorf("copy: %v", err)
	}
	if got := libraryFiles(t, s); len(got) != 2 {
		t.Errorf("the library holds %v, want both photos", got)
	}
}

// PlannedAndCopied is one image for each content: planned ones in the order
// they are copied, one whose copy failed too, then copied ones, the last added
// first; nothing else the library knows.
func TestPlannedAndCopiedOrder(t *testing.T) {
	ctx := context.Background()
	s := testSession(t)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	d := s.DB()
	planned := func(id int64, name string) {
		dbtest.SeedFile(t, d, id, "/card", name, id)
		dbtest.SeedEntry(t, d, id, "/card/"+name, "2024/"+name)
	}
	copied := func(id int64, name string) {
		dbtest.SeedFile(t, d, id, "2023", name, id)
		dbtest.SeedPlaced(t, d, id)
	}
	copied(1, "first.jpg")
	copied(2, "last.jpg")
	planned(9, "copied-first.jpg")
	planned(3, "failed.jpg")
	dbtest.SeedTransferError(t, d, 3, "disk full")
	planned(4, "twin.jpg") // planned and copied: the planned one
	copied(5, "twin-copied.jpg")
	dbtest.SeedFile(t, d, 6, "/card", "duplicate.jpg", 6) // known, not planned
	planned(7, "clip.mov")
	planned(8, "photo.dng")
	planned(10, "edit.aae")
	planned(11, "unread.jpg")
	for id := range int64(10) {
		hash := fmt.Sprint(id + 1)
		if id+1 == 5 {
			hash = "4"
		}
		dbtest.SeedHash(t, d, id+1, hash)
	}
	for id, media := range map[int64]string{7: classifier.MediaTypeVideo, 8: classifier.MediaTypeRaw, 10: classifier.MediaTypeSidecar} {
		if _, err := d.SQL.ExecContext(ctx, `UPDATE file_registry SET media_type = ? WHERE id = ?`, media, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.SQL.ExecContext(ctx, `UPDATE file_registry SET file_mtime_ns = id * 100, file_modified_at = 'day ' || id`); err != nil {
		t.Fatal(err)
	}

	file := func(id int64, folder, name string) LibraryFile {
		return LibraryFile{Content: fmt.Sprint("md5-of-", id), Path: filepath.Join(filepath.FromSlash(folder), name), Size: id, ModifiedNs: id * 100, Modified: fmt.Sprint("day ", id)}
	}
	inPlace := func(id int64, name string) LibraryFile {
		f := file(id, filepath.Join(s.OutputDir(), "2023"), name)
		f.Copied = true
		return f
	}
	want := []LibraryFile{
		file(9, "/card", "copied-first.jpg"), file(3, "/card", "failed.jpg"), file(4, "/card", "twin.jpg"),
		inPlace(2, "last.jpg"), inPlace(1, "first.jpg"),
	}
	dir, got, err := s.PlannedAndCopied(ctx)
	if err != nil || dir != s.OutputDir() || !slices.Equal(got, want) {
		t.Errorf("PlannedAndCopied = %q, %v\n%+v\nwant\n%+v", dir, err, got, want)
	}
}

// CopiedInOrder has every copied file, by the time it was shot: a shot's files
// together, from two folders too, a sidecar with its photo, and a video with only a
// file date.
func TestCopiedInOrderHasEveryFile(t *testing.T) {
	ctx := context.Background()
	s := testSession(t)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	d := s.DB()
	var want []string
	for i, f := range []struct{ folder, name, media, shot, written string }{
		{"2023/raw", "a.dng", classifier.MediaTypeRaw, "2023:06:03 10:00:00", ""},
		{"2023", "a.jpg", classifier.MediaTypeImage, "2023:06:03 10:00:01", ""},
		{"2023", "a.aae", classifier.MediaTypeSidecar, "", "2023-06-09T10:00:00.000000000"},
		{"2023", "b.jpg", classifier.MediaTypeImage, "2023:06:03 10:00:00", ""},
		{"2023", "clip.mov", classifier.MediaTypeVideo, "", "2023-06-03T11:00:00.000000000"},
		{"2023", "c.jpg", classifier.MediaTypeImage, "2023:06:03 12:00:00", ""},
	} {
		id := int64(9 - i)
		dbtest.SeedFile(t, d, id, f.folder, f.name, id)
		dbtest.SeedPlaced(t, d, id)
		dbtest.SeedHash(t, d, id, f.name)
		if _, err := d.SQL.ExecContext(ctx, `UPDATE file_registry SET media_type = ?, file_modified_at = ? WHERE id = ?`, f.media, f.written, id); err != nil {
			t.Fatal(err)
		}
		if _, err := d.SQL.ExecContext(ctx, `UPDATE file_metadata SET exif_date_time_original = NULLIF(?, '') WHERE file_id = ?`, f.shot, id); err != nil {
			t.Fatal(err)
		}
		want = append(want, filepath.Join(s.OutputDir(), filepath.FromSlash(f.folder), f.name))
	}
	if dir, got, err := s.CopiedInOrder(ctx); err != nil || dir != s.OutputDir() || !slices.Equal(got, want) {
		t.Errorf("CopiedInOrder = %q, %v, %v; want %v", dir, got, err, want)
	}
}

// A file planned from a folder ignored since is no copy's to bring in, so
// PlannedAndCopied leaves it out; a copied one stays, its twin planned there
// or not. KnownFiles still says where every file is.
func TestPlannedAndCopiedLeavesOutIgnoredFolders(t *testing.T) {
	ctx := context.Background()
	s := testSession(t)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	d := s.DB()
	junk := t.TempDir()
	settings := s.Settings()
	rule, err := settings.IgnoreFolder(path.New(), junk)
	if err != nil {
		t.Fatal(err)
	}
	for id, dir := range map[int64]string{1: rule.Source, 2: rule.Source + "/deeper", 3: rule.Source + "-not"} {
		dbtest.SeedFile(t, d, id, dir, "a.jpg", 1)
		dbtest.SeedEntry(t, d, id, dir+"/a.jpg", fmt.Sprintf("2024/%d.jpg", id))
		dbtest.SeedHash(t, d, id, fmt.Sprint(id))
	}
	dbtest.SeedFile(t, d, 4, "2023", "twin.jpg", 1)
	dbtest.SeedPlaced(t, d, 4)
	dbtest.SeedHash(t, d, 4, "2")
	contents := func() (got []string) {
		t.Helper()
		_, files, err := s.PlannedAndCopied(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			got = append(got, f.Content+" "+filepath.Base(f.Path))
		}
		slices.Sort(got)
		return got
	}
	if got, want := contents(), []string{"md5-of-1 a.jpg", "md5-of-2 a.jpg", "md5-of-3 a.jpg"}; !slices.Equal(got, want) {
		t.Fatalf("before ignoring = %v, want %v", got, want)
	}
	if err := s.UpdateSettings(ctx, s.OutputDir(), ignoring(junk), noPlaces, false); err != nil {
		t.Fatal(err)
	}
	if got, want := contents(), []string{"md5-of-2 twin.jpg", "md5-of-3 a.jpg"}; !slices.Equal(got, want) {
		t.Errorf("after ignoring = %v, want %v", got, want)
	}
	if _, known, err := s.KnownFiles(ctx); err != nil || len(known) != 3 {
		t.Errorf("KnownFiles = %v, %v; want all 3 contents", known, err)
	}
}

// After a switch, KnownFiles names the library it read, and a review of the
// library left refuses to list files: its folder ids name others there.
func TestFilesAreOfTheLibraryTheyNameAfterASwitch(t *testing.T) {
	ctx := context.Background()
	s, day := reviewSession(t)
	dbtest.SeedHash(t, s.DB(), 1, "a")
	r, err := s.Review(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	node := vfs.Node{ID: day}
	if files, err := r.Files(ctx, node); err != nil || !slices.Equal(files, []string{filepath.FromSlash("/src/a.jpg")}) {
		t.Fatalf("files before the switch = %v, %v", files, err)
	}
	second := filepath.Join(t.TempDir(), "second")
	if err := s.Switch(ctx, second); err != nil {
		t.Fatal(err)
	}
	if dir, files, err := s.KnownFiles(ctx); err != nil || dir != second || len(files) != 0 {
		t.Errorf("KnownFiles after the switch = %q, %v, %v; want none, of %q", dir, files, err, second)
	}
	if files, err := r.Files(ctx, node); !errors.Is(err, ErrStaleReview) {
		t.Errorf("files of the review before the switch = %v, %v; want ErrStaleReview", files, err)
	}
}

// Each read of the library's files keeps it from being switched meanwhile, is
// refused while settings are saved, and ends with the session.
func TestFileReadsHoldTheLibrary(t *testing.T) {
	ctx := context.Background()
	for name, read := range map[string]func(*Session, *Review, vfs.Node) error{
		"Review.Files":     func(_ *Session, r *Review, n vfs.Node) error { _, err := r.Files(ctx, n); return err },
		"Review.Contents":  func(_ *Session, r *Review, _ vfs.Node) error { _, err := r.Contents(ctx); return err },
		"KnownFiles":       func(s *Session, _ *Review, _ vfs.Node) error { _, _, err := s.KnownFiles(ctx); return err },
		"PlannedAndCopied": func(s *Session, _ *Review, _ vfs.Node) error { _, _, err := s.PlannedAndCopied(ctx); return err },
		"CopiedLiveVideos": func(s *Session, _ *Review, _ vfs.Node) error { _, _, err := s.CopiedLiveVideos(ctx); return err },
		"CopiedInOrder":    func(s *Session, _ *Review, _ vfs.Node) error { _, _, err := s.CopiedInOrder(ctx); return err },
		"LibrarySize":      func(s *Session, _ *Review, _ vfs.Node) error { _, err := s.LibrarySize(ctx); return err },
	} {
		t.Run(name, func(t *testing.T) {
			s, day := reviewSession(t)
			// begin is the read under way, waiting for the one database connection until free
			begin := func() (result <-chan error, free func()) {
				t.Helper()
				r, err := s.Review(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				conn, err := s.DB().SQL.Conn(ctx)
				if err != nil {
					t.Fatal(err)
				}
				pool := s.DB().SQL
				waited := pool.Stats().WaitCount
				got := make(chan error, 1)
				go func() { got <- read(s, r, vfs.Node{ID: day}) }()
				for pool.Stats().WaitCount == waited {
					time.Sleep(time.Millisecond)
				}
				return got, func() { conn.Close() }
			}

			got, free := begin()
			held := make(chan struct{})
			go func() {
				defer close(held)
				if release, err := s.Work.HoldLibrary(JobSwitch); err == nil {
					release()
				}
			}()
			select {
			case <-held:
				t.Error("the library could be switched during the read")
			case <-time.After(50 * time.Millisecond):
			}
			free()
			if err := <-got; err != nil {
				t.Errorf("read with a switch waiting: %v", err)
			}
			<-held

			r, err := s.Review(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			enter, err := s.Work.StartRewrite()
			if err != nil {
				t.Fatal(err)
			}
			if err := read(s, r, vfs.Node{ID: day}); !errors.Is(err, ErrReplanning) {
				t.Errorf("read during a settings save = %v, want ErrReplanning", err)
			}
			done, err := enter()
			if err != nil {
				t.Fatal(err)
			}
			done()

			got, free = begin()
			shut := make(chan struct{})
			go func() { s.Shutdown(); close(shut) }()
			select {
			case err := <-got:
				if !errors.Is(err, context.Canceled) {
					t.Errorf("read as the session shut down = %v, want context.Canceled", err)
				}
			case <-time.After(5 * time.Second):
				t.Error("shutdown waited for the read")
			}
			free()
			<-shut
		})
	}
}

// A file's shape is the one it is shown in: turned as its orientation says, and
// unknown for a video read before a scan asked how it is turned, or a HEIC that
// lost its orientation: it may be turned all the same.
func TestContentsGivesTheShapeShown(t *testing.T) {
	ctx := context.Background()
	s := testSession(t)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	files := []struct {
		name, media                string
		width, height, orientation any
		want                       float64
	}{
		{"lying.jpg", classifier.MediaTypeImage, 4000, 3000, 1, 4.0 / 3},
		{"plain.png", classifier.MediaTypeImage, 1000, 500, nil, 2},
		{"upright.heic", classifier.MediaTypeImage, 4000, 3000, 6, 3.0 / 4},
		{"stripped.HEIC", classifier.MediaTypeImage, 4000, 3000, nil, 0},
		{"upright.dng", classifier.MediaTypeRaw, 4000, 3000, 8, 3.0 / 4},
		{"upright.mov", classifier.MediaTypeVideo, 1920, 1080, 6, 9.0 / 16},
		{"lying.mov", classifier.MediaTypeVideo, 1920, 1080, 1, 16.0 / 9},
		{"before.mov", classifier.MediaTypeVideo, 1920, 1080, nil, 0},
		{"nosize.jpg", classifier.MediaTypeImage, nil, nil, nil, 0},
	}
	for i, f := range files {
		id := int64(i + 1)
		dbtest.SeedFile(t, s.DB(), id, "/src", f.name, 1)
		dbtest.SeedHash(t, s.DB(), id, "md5:"+f.name)
		dbtest.SeedEntry(t, s.DB(), id, "/src/"+f.name, "2024/06_June/03/"+f.name)
		if _, err := s.DB().SQL.Exec(`UPDATE file_registry SET media_type = ? WHERE id = ?`, f.media, id); err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB().SQL.Exec(`UPDATE file_metadata SET exif_image_width = ?, exif_image_height = ?, exif_orientation = ? WHERE file_id = ?`,
			f.width, f.height, f.orientation, id); err != nil {
			t.Fatal(err)
		}
	}
	r, err := s.Review(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	contents, err := r.Contents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		got, ok := contents[filepath.Join(path.FromSourcePath("/src"), f.name)]
		if !ok || math.Abs(got.Ratio-f.want) > 1e-9 {
			t.Errorf("%s: shape %v (listed %v), want %v", f.name, got.Ratio, ok, f.want)
		}
	}
}
