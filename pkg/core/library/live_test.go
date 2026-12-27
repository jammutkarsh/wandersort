package library

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/jammutkarsh/wandersort/pkg/core/execute"
	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/path"
	"github.com/jammutkarsh/wandersort/pkg/volume"
)

// A folder's Live Photo is found by the paths Files gives and counted once,
// with no sidecar; copied, it is found where the library's files are now.
// A review answers for its own plan only.
func TestLiveVideosFromReviewToLibrary(t *testing.T) {
	ctx := context.Background()
	base, err := path.New().RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, scan := scanned(t, base, "trip/IMG_1.jpg", "trip/IMG_1.mov", "trip/IMG_1.aae", "trip/lake.jpg", "trip/IMG_2.jpg", "trip/IMG_2.mov")
	if _, err := s.DB().SQL.Exec(`UPDATE file_metadata SET exif_date_time_original = '2024:06:03 12:00:00'
		WHERE file_id IN (SELECT id FROM file_registry WHERE media_type != 'SIDECAR')`); err != nil {
		t.Fatal(err)
	}
	scan() // plans by those times, the sidecar beside its photo
	photo, video := filepath.Join(base, "trip", "IMG_1.jpg"), filepath.Join(base, "trip", "IMG_1.mov")
	// the content LeaveOut and a scan know the video by, before a copy and after
	want := LiveVideo{video, contentOf(t, s, "IMG_1.mov")}
	stale := openReview(t, s)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := stale.LiveVideos(cancelled); !errors.Is(err, context.Canceled) {
		t.Errorf("LiveVideos cancelled = %v, want context.Canceled", err)
	}
	// the review keeps nothing of a call that was cut short
	if videos, err := stale.LiveVideos(ctx); err != nil || len(videos) != 2 || videos[photo] != want {
		t.Fatalf("LiveVideos = %v, %v; want both pairs", videos, err)
	}

	if _, err := s.LeaveOut(ctx, s.OutputDir(), []string{contentOf(t, s, "IMG_2.jpg")}, "Blurry"); err != nil {
		t.Fatal(err)
	}
	if _, err := stale.LiveVideos(ctx); !errors.Is(err, ErrStaleReview) {
		t.Errorf("LiveVideos of the plan before = %v, want ErrStaleReview", err)
	}
	if _, err := stale.ItemCounts(ctx, stale.Tree()); !errors.Is(err, ErrStaleReview) {
		t.Errorf("ItemCounts of the plan before = %v, want ErrStaleReview", err)
	}
	r := openReview(t, s)
	videos, err := r.LiveVideos(ctx)
	if err != nil || !maps.Equal(videos, map[string]LiveVideo{photo: want}) {
		t.Errorf("LiveVideos with a pair left out = %v, %v; want the other", videos, err)
	}
	tree := r.Tree()
	counts, err := r.ItemCounts(ctx, tree)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []vfs.Node{tree[0], tree[0].Children[0]} {
		if n.FileCount != 4 || counts[n.ID] != 2 {
			t.Errorf("%s: %d files, %d items; want 4 files, the pair and the lake", n.Name, n.FileCount, counts[n.ID])
		}
	}
	enter, err := s.Work.StartRewrite()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.LiveVideos(ctx); !errors.Is(err, ErrReplanning) {
		t.Errorf("LiveVideos during a settings save = %v, want ErrReplanning", err)
	}
	done, err := enter()
	if err != nil {
		t.Fatal(err)
	}
	done()

	if _, err := s.Copy(ctx, execute.Options{}); err != nil {
		t.Fatal(err)
	}
	dir, copied, err := s.CopiedLiveVideos(ctx)
	if err != nil || dir != s.OutputDir() || len(copied) != 1 {
		t.Fatalf("CopiedLiveVideos = %q, %v, %v; want one pair in %q", dir, copied, err, s.OutputDir())
	}
	for p, v := range copied {
		if v.Content != want.Content {
			t.Errorf("content of the copied video = %q, want %q", v.Content, want.Content)
		}
		for file, bytes := range map[string]string{p: "bytes of trip/IMG_1.jpg", v.Path: "bytes of trip/IMG_1.mov"} {
			if got, err := os.ReadFile(file); err != nil || string(got) != bytes {
				t.Errorf("%s holds %q, %v; want %q", file, got, err, bytes)
			}
		}
	}
}

// The files of one shot are one item, before a copy and after: the edit on show,
// else the JPG or HEIC, else the RAW, with the video that is the edit's if it has
// one. A photo of another moment under the same name is an item of its own.
func TestShotsFromReviewToLibrary(t *testing.T) {
	ctx := context.Background()
	base, err := path.New().RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, scan := scanned(t, base,
		"trip/IMG_1.dng", "trip/IMG_1.heic", "trip/IMG_1.mov", "trip/IMG_E1.heic",
		"trip/IMG_2.heic", "trip/IMG_2.mov", "trip/IMG_E2.heic", "trip/IMG_E2.mov",
		"trip/IMG_3.dng", "trip/IMG_3.jpg", "trip/IMG_3.aae",
		"trip/IMG_4.heic", "trip/IMG_E4.heic", "trip/lake.jpg")
	if _, err := s.DB().SQL.Exec(`UPDATE file_metadata SET exif_date_time_original = (SELECT '2024:06:03 12:0' || CASE file_name
			WHEN 'IMG_E4.heic' THEN '9' WHEN 'lake.jpg' THEN '0' ELSE replace(substr(file_name, 5, 1), 'E', substr(file_name, 6, 1)) END || ':00'
			FROM file_registry WHERE id = file_id)
		WHERE file_id IN (SELECT id FROM file_registry WHERE media_type != 'SIDECAR')`); err != nil {
		t.Fatal(err)
	}
	scan() // plans by those times
	shots := [][]string{
		{"IMG_E1.heic", "IMG_1.heic", "IMG_1.dng", "IMG_1.mov"},
		{"IMG_E2.heic", "IMG_2.heic", "IMG_E2.mov", "IMG_2.mov"},
		{"IMG_3.jpg", "IMG_3.dng"},
	}
	plays := map[string]string{
		"IMG_E1.heic": "IMG_1.mov", "IMG_1.heic": "IMG_1.mov", "IMG_1.dng": "IMG_1.mov",
		"IMG_E2.heic": "IMG_E2.mov", "IMG_2.heic": "IMG_2.mov",
	}
	check := func(when string, got map[string][]string, videos map[string]LiveVideo) {
		t.Helper()
		found := map[string][]string{}
		for f, files := range got {
			var names []string
			for _, o := range files {
				names = append(names, filepath.Base(o))
				if _, err := os.Stat(o); err != nil {
					t.Errorf("%s: %v", when, err)
				}
			}
			found[filepath.Base(f)] = names
		}
		want := map[string][]string{}
		for _, files := range shots {
			for _, f := range files {
				want[f] = files
			}
		}
		if !maps.EqualFunc(found, want, slices.Equal) {
			t.Errorf("%s: shots %v, want %v", when, found, want)
		}
		playing := map[string]string{}
		for photo, v := range videos {
			playing[filepath.Base(photo)] = filepath.Base(v.Path)
			if v.Content != contentOf(t, s, filepath.Base(v.Path)) {
				t.Errorf("%s: %s plays the content %s", when, photo, v.Content)
			}
		}
		if !maps.Equal(playing, plays) {
			t.Errorf("%s: photos play %v, want %v", when, playing, plays)
		}
	}
	r := openReview(t, s)
	planned, err := r.Shots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	videos, err := r.LiveVideos(ctx)
	if err != nil {
		t.Fatal(err)
	}
	check("planned", planned, videos)
	tree := r.Tree()
	counts, err := r.ItemCounts(ctx, tree)
	if err != nil || tree[0].FileCount != 14 || counts[tree[0].ID] != 6 {
		t.Errorf("%d files, %d items, %v; want 14 files, three shots and three photos", tree[0].FileCount, counts[tree[0].ID], err)
	}

	listed, err := r.Files(ctx, tree[0])
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.Copy(ctx, execute.Options{}); err != nil {
		t.Fatal(err)
	}
	at, inOrder, err := s.CopiedInOrder(ctx)
	if err != nil || at != s.OutputDir() || len(inOrder) != len(listed) {
		t.Fatalf("CopiedInOrder of %q = %d files, %v; want the %d planned", at, len(inOrder), err, len(listed))
	}
	for i, f := range inOrder {
		if filepath.Base(f) != filepath.Base(listed[i]) || !strings.HasPrefix(f, at) {
			t.Errorf("CopiedInOrder[%d] = %s, want %s as planned", i, f, filepath.Base(listed[i]))
		}
	}
	dir, copied, videos, err := s.CopiedShots(ctx)
	if err != nil || dir != s.OutputDir() {
		t.Fatalf("CopiedShots of %q: %v", dir, err)
	}
	check("copied", copied, videos)
	_, files, err := s.PlannedAndCopied(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if minute := strings.TrimPrefix(f.Taken.Format(time.DateTime), "2024-06-03 12:0"); filepath.Base(f.Path) == "IMG_E4.heic" && minute != "9:00" || len(minute) != 4 {
			t.Errorf("%s was taken %s", f.Path, f.Taken)
		}
	}
}

// A Live Photo with one file deleted from the source copies the other, and is a
// pair again once the deleted one, or another copy of it, is copied too.
func TestALivePhotoWithADeletedFile(t *testing.T) {
	const video = "DCIM/IMG_1.mov"
	for _, tc := range []struct {
		name    string
		twin    bool // the photo is in trip/ too, which the plan takes
		deleted string
		again   int // planned after the next scan
	}{
		{"the photo", false, "DCIM/IMG_1.jpg", 0},
		{"the video", false, video, 0},
		{"the photo the plan took, another copy left", true, "trip/IMG_1.jpg", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			base, err := path.New().RealPath(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if volume.Proven(base) == "" {
				t.Skip("this disk's id proves nothing")
			}
			s, scan := scanned(t, base, "DCIM/IMG_1.jpg", video, "DCIM/lake.jpg")
			at := func(rel string) string { return filepath.Join(base, filepath.FromSlash(rel)) }
			if tc.twin {
				if err := os.MkdirAll(at("trip"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(at("DCIM/IMG_1.jpg"), at("trip/IMG_1.jpg")); err != nil {
					t.Fatal(err)
				}
				scan()
			}
			plan := func() (pairs map[string]LiveVideo) {
				t.Helper()
				if _, err := s.DB().SQL.Exec(`UPDATE file_metadata SET exif_date_time_original = '2024:06:03 12:00:00', live_photo_id = 'X'
					WHERE file_id IN (SELECT id FROM file_registry WHERE file_name LIKE 'IMG_1.%')`); err != nil {
					t.Fatal(err)
				}
				scan()
				pairs, err := openReview(t, s).LiveVideos(ctx)
				if err != nil {
					t.Fatal(err)
				}
				return pairs
			}
			if pairs := plan(); len(pairs) != 1 {
				t.Fatalf("planned %v, want the pair", pairs)
			}

			if err := os.Remove(at(tc.deleted)); err != nil {
				t.Fatal(err)
			}
			res, err := s.Copy(ctx, execute.Options{})
			if err != nil || res.Done != 2 || res.Gone != 1-tc.again || res.Failed != tc.again {
				t.Fatalf("Copy = %+v, %v; want the other file and the lake copied", res, err)
			}
			if _, copied, err := s.CopiedLiveVideos(ctx); err != nil || len(copied) != 0 {
				t.Errorf("with one file copied: %v, %v; want no pair", copied, err)
			}
			scan()
			var planned int
			if err := s.DB().SQL.Get(&planned, `SELECT count(*) FROM virtual_fs_entries WHERE file_id IN (SELECT id FROM file_registry WHERE placed = 0)`); err != nil || planned != tc.again {
				t.Errorf("after a scan %d files are planned (%v), want %d", planned, err, tc.again)
			}

			if !tc.twin { // it is back
				if err := os.WriteFile(at(tc.deleted), []byte("bytes of "+tc.deleted), 0o644); err != nil {
					t.Fatal(err)
				}
				when := time.Date(2024, 6, 3, 12, 0, 0, 0, time.UTC)
				if err := os.Chtimes(at(tc.deleted), when, when); err != nil {
					t.Fatal(err)
				}
				scan()
			}
			plan()
			if res, err := s.Copy(ctx, execute.Options{}); err != nil || res.Done != 1 || res.Failed != 0 {
				t.Fatalf("Copy = %+v, %v; want the file that was missing", res, err)
			}
			_, copied, err := s.CopiedLiveVideos(ctx)
			if err != nil || len(copied) != 1 {
				t.Errorf("once both are copied: %v, %v; want the pair", copied, err)
			}
			for photo, v := range copied {
				if filepath.Base(photo) != "IMG_1.jpg" || filepath.Base(v.Path) != "IMG_1.mov" {
					t.Errorf("copied as %s and %s, want one name", photo, v.Path)
				}
			}
		})
	}
}

// What a review lists is known by the paths it lists, as the scan recorded it:
// photos, RAW and videos, planned or left out, but no sidecar and nothing the library
// holds. A path two cards share with other files is not.
func TestContentsOfAReviewsFiles(t *testing.T) {
	ctx := context.Background()
	base, err := path.New().RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, scan := scanned(t, base, "trip/copied.jpg")
	if _, err := s.Copy(ctx, execute.Options{}); err != nil {
		t.Fatal(err)
	}
	rels := []string{"trip/a.jpg", "trip/a.mov", "trip/a.aae", "trip/b.dng", "trip/out.jpg", "trip/shared.jpg"}
	writeSources(t, base, time.Date(2024, 6, 3, 12, 0, 0, 0, time.UTC), rels...)
	scan()
	if _, err := s.LeaveOut(ctx, s.OutputDir(), []string{contentOf(t, s, "out.jpg")}, "Blurry"); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, name := range []string{"a.jpg", "a.mov", "b.dng", "out.jpg"} {
		want[filepath.Join(base, "trip", name)] = contentOf(t, s, name)
	}
	if err := s.DB().Writer.WriteSync(ctx, func(ctx context.Context, tx *sqlx.Tx) error {
		for _, q := range []string{
			`INSERT INTO file_registry (id, volume_uuid, file_dir, file_name, file_size, file_modified_at, file_extension, media_type, discovered_at, last_seen_at)
				SELECT 900, 'other card', file_dir, file_name, file_size, file_modified_at, file_extension, media_type, discovered_at, last_seen_at
				FROM file_registry WHERE file_name = 'shared.jpg'`,
			`INSERT INTO file_metadata (file_id, file_hash) VALUES (900, 'another photo')`,
			`INSERT INTO virtual_fs_entries (file_id, node_id, source_path, target_path)
				SELECT 900, node_id, source_path, target_path || '_2' FROM virtual_fs_entries
				WHERE file_id = (SELECT id FROM file_registry WHERE file_name = 'shared.jpg' AND id != 900)`,
		} {
			if _, err := tx.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r := openReview(t, s)
	files, err := r.Contents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for p, f := range files {
		got[p] = f.Content
		info, err := os.Stat(p)
		if err != nil || f.Path != p || !f.IsAt(info) {
			t.Errorf("%s is recorded as %+v, %v; want the file that is there", p, f, err)
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("Contents = %v, want %v", got, want)
	}
	listed, err := r.Files(ctx, r.LeftOut)
	if err != nil {
		t.Fatal(err)
	}
	for _, top := range r.Tree() {
		under, err := r.Files(ctx, top)
		if err != nil {
			t.Fatal(err)
		}
		listed = append(listed, under...)
	}
	changed := filepath.Join(base, "trip", "a.jpg")
	for p := range got {
		if !slices.Contains(listed, p) {
			t.Errorf("%s has a content but is in no list", p)
		}
	}
	if err := os.WriteFile(changed, []byte("edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(changed); err != nil || files[changed].IsAt(info) {
		t.Errorf("a file written again is still the one recorded, %v", err)
	}
	scan()
	if _, err := r.Contents(ctx); !errors.Is(err, ErrStaleReview) {
		t.Errorf("Contents of the plan before = %v, want ErrStaleReview", err)
	}
}
