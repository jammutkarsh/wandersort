package library

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"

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

	if _, _, err := s.LeaveOut(ctx, s.OutputDir(), []string{contentOf(t, s, "IMG_2.jpg")}, "Blurry"); err != nil {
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
