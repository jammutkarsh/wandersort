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

	"github.com/jammutkarsh/wandersort/pkg/core/execute"
	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/path"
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
