package vfs

import (
	"context"
	"errors"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/jmoiron/sqlx"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/db"
)

// bySourceMedia splits photos and videos into folders of their own.
func bySourceMedia() Config {
	cfg := DefaultConfig()
	cfg.Rules = []string{RuleDate, RuleMedia}
	cfg.CollapseLevels = false // also while there are photos only
	return cfg
}

// copyIn records planned files as copied where the plan puts them: all of them,
// or those of the given contents.
func (h *harness) copyIn(t *testing.T, contents ...string) {
	t.Helper()
	var rows []struct {
		ID      int64  `db:"id"`
		FileID  int64  `db:"file_id"`
		Target  string `db:"target_path"`
		Content string `db:"file_hash"`
	}
	if err := h.d.SQL.Select(&rows, `SELECT ve.id, ve.file_id, ve.target_path, fm.file_hash
		FROM virtual_fs_entries ve JOIN file_metadata fm ON fm.file_id = ve.file_id`); err != nil {
		t.Fatal(err)
	}
	if err := h.d.Writer.WriteSync(context.Background(), func(ctx context.Context, tx *sqlx.Tx) error {
		for _, r := range rows {
			if len(contents) > 0 && !slices.Contains(contents, r.Content) {
				continue
			}
			if err := db.MarkPlaced(ctx, tx, r.ID, r.FileID, r.Target); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func plannedPairs(ctx context.Context, d *db.DB) ([]LivePair, error) {
	items, err := PlannedItems(ctx, d)
	return items.Pairs, err
}

func copiedPairs(ctx context.Context, d *db.DB) ([]LivePair, error) {
	items, _, err := CopiedItems(ctx, d)
	return items.Pairs, err
}

// contents is pairs as photo content → video content.
func (h *harness) contents(t *testing.T, pairs []LivePair, err error) map[string]string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	contentOf := func(fileID int64) (content string) {
		t.Helper()
		if err := h.d.SQL.Get(&content, `SELECT file_hash FROM file_metadata WHERE file_id = ?`, fileID); err != nil {
			t.Fatal(err)
		}
		return content
	}
	out := map[string]string{}
	for _, p := range pairs {
		out[contentOf(p.photoID)] = contentOf(p.videoID)
	}
	if len(out) != len(pairs) {
		t.Errorf("a photo is in two pairs: %v", pairs)
	}
	return out
}

// A pair is the same before and after its files are copied, in one folder or
// two, and nothing else becomes one.
func TestLivePairs(t *testing.T) {
	const (
		oneLater = "2024:06:03 10:00:01"
		twoLater = "2024:06:03 10:00:02"
		autumn   = "2024:09:09 10:00:00"

		threeLater = "2024:06:03 10:00:03"
		fourLater  = "2024:06:03 10:00:04"
		fiveLater  = "2024:06:03 10:00:05"
		tenLater   = "2024:06:03 10:00:10"
	)
	for _, tc := range []struct {
		name  string
		files []source
		want  map[string]string // photo → video
	}{
		{"photo and video", []source{{"a/IMG_1.HEIC", "photo", shutter, ""}, {"a/IMG_1.MOV", "video", oneLater, ""}}, map[string]string{"photo": "video"}},
		{"each alone", []source{{"a/IMG_1.HEIC", "photo", shutter, ""}, {"a/IMG_2.MOV", "video", shutter, ""}}, nil},
		{"a video begun four seconds before the shutter", []source{{"a/IMG_1.HEIC", "photo", fourLater, ""}, {"a/IMG_1.MOV", "video", shutter, ""}}, map[string]string{"photo": "video"}},
		{"a video begun five seconds before it", []source{{"a/IMG_1.HEIC", "photo", fiveLater, ""}, {"a/IMG_1.MOV", "video", shutter, ""}}, nil},
		{"a video begun three seconds after it", []source{{"a/IMG_1.HEIC", "photo", shutter, ""}, {"a/IMG_1.MOV", "video", threeLater, ""}}, nil},
		{"a video begun ten seconds before it", []source{{"a/IMG_1.HEIC", "photo", tenLater, ""}, {"a/IMG_1.MOV", "video", shutter, ""}}, nil},
		{"an edit has its own video, both begun four seconds before", []source{
			{"a/IMG_1.JPG", "photo", fourLater, ""},
			{"a/IMG_1.MOV", "video", shutter, ""},
			{"a/IMG_E1.HEIC", "edit", fourLater, ""},
			{"a/IMG_E1.MOV", "edited video", shutter, ""},
		}, map[string]string{"photo": "video", "edit": "edited video"}},
		{"more than a second after", []source{{"a/IMG_1.HEIC", "photo", shutter, ""}, {"a/IMG_1.MOV", "video", twoLater, ""}}, nil},
		{"the original has it, not its edit", []source{
			{"a/IMG_E1.HEIC", "edit", shutter, ""}, {"a/IMG_1.JPG", "photo", shutter, ""}, {"a/IMG_1.MOV", "video", shutter, ""},
		}, map[string]string{"photo": "video"}},
		{"an edit has its own video", []source{
			{"a/IMG_1.JPG", "photo", shutter, ""},
			{"a/IMG_1.MOV", "video", shutter, ""},
			{"a/IMG_E1.HEIC", "edit", shutter, ""},
			{"a/IMG_E1.MOV", "edited video", shutter, ""},
		}, map[string]string{"photo": "video", "edit": "edited video"}},
		{"an edit has its own video beside a stranger of their name", []source{
			{"a/IMG_1.JPG", "photo", shutter, ""},
			{"a/IMG_1.MOV", "video", shutter, ""},
			{"a/IMG_E1.HEIC", "edit", shutter, ""},
			{"a/IMG_E1.MOV", "edited video", shutter, ""},
			{"a/IMG_1.PNG", "stranger", autumn, ""},
		}, map[string]string{"photo": "video", "edit": "edited video"}},
		{"an edit whose original is gone", []source{{"a/IMG_E1.JPG", "edit", shutter, ""}, {"a/IMG_1.MOV", "video", shutter, ""}}, map[string]string{"edit": "video"}},
		{"the first by name of two of one name", []source{
			{"a/IMG_1.JPG", "jpg", shutter, ""},
			{"a/IMG_1.DNG", "raw", shutter, ""},
			{"a/IMG_1.MOV", "video", shutter, ""},
			{"a/IMG_1.PNG", "stranger", autumn, ""},
		}, map[string]string{"raw": "video"}},
		{"the closest in time first", []source{
			{"a/IMG_1.HEIC", "photo", shutter, ""}, {"a/IMG_E1.JPG", "edit", oneLater, ""}, {"a/IMG_1.MOV", "video", oneLater, ""},
		}, map[string]string{"edit": "video"}},
		{"one video of two", []source{
			{"a/IMG_1.HEIC", "photo", shutter, ""}, {"a/IMG_1.MOV", "video", shutter, ""}, {"a/IMG_E1.MOV", "edited video", shutter, ""},
		}, map[string]string{"photo": "video"}},
		{"one name in two folders", []source{{"a/IMG_1.HEIC", "photo", shutter, ""}, {"b/IMG_1.MOV", "video", autumn, ""}}, nil},
		{"one name and moment in two folders", []source{
			{"a/IMG_1.HEIC", "photo", shutter, ""},
			{"a/IMG_1.MOV", "video", shutter, ""},
			{"b/IMG_1.HEIC", "photo 2", shutter, ""},
			{"b/IMG_1.MOV", "video 2", shutter, ""},
		}, map[string]string{"photo": "video", "photo 2": "video 2"}},
		{"one path on two cards", []source{
			{"DCIM/IMG_1.HEIC", "photo", shutter, "ONE"},
			{"DCIM/IMG_1.MOV", "video", shutter, "ONE"},
			{"DCIM/IMG_1.HEIC", "photo 2", autumn, "TWO"},
			{"DCIM/IMG_1.MOV", "video 2", autumn, "TWO"},
			{"DCIM/IMG_2.HEIC", "photo 3", shutter, "ONE"},
			{"DCIM/IMG_2.MOV", "video 4", autumn, "TWO"},
		}, map[string]string{"photo": "video", "photo 2": "video 2"}},
	} {
		for layout, cfg := range map[string]Config{"in one folder": DefaultConfig(), "in two folders": bySourceMedia()} {
			t.Run(tc.name+" "+layout, func(t *testing.T) {
				ctx := context.Background()
				h := newHarness(t)
				for _, s := range tc.files {
					h.addSource(t, s)
				}
				h.build(t, cfg, nil)
				pairs, err := plannedPairs(ctx, h.d)
				if got := h.contents(t, pairs, err); !maps.Equal(got, tc.want) {
					t.Errorf("planned: %v, want %v", got, tc.want)
				}
				h.copyIn(t)
				if pairs, err := plannedPairs(ctx, h.d); err != nil || len(pairs) != 0 {
					t.Errorf("once copied, still planned: %v, %v", pairs, err)
				}
				pairs, err = copiedPairs(ctx, h.d)
				if got := h.contents(t, pairs, err); !maps.Equal(got, tc.want) {
					t.Errorf("copied: %v, want %v", got, tc.want)
				}
			})
		}
	}
}

// What a scan reads of the camera keeps strangers apart, planned and copied.
func TestLivePairsNeedOneCameraAndARealTime(t *testing.T) {
	ctx := context.Background()
	live := []source{{"a/IMG_1.HEIC", "photo", shutter, ""}, {"a/IMG_1.MOV", "video", shutter, ""}}
	for _, tc := range []struct {
		name, change    string
		planned, copied int
	}{
		{"two cameras", `UPDATE file_metadata SET exif_model = '<device>' WHERE file_hash = 'video'`, 0, 0},
		{"a video that names no camera", `UPDATE file_metadata SET exif_model = NULL, exif_make = NULL WHERE file_hash = 'video'`, 1, 1},
		// side by side in a source folder a file date will do; in the library
		// nothing says they were
		{"no capture times", `UPDATE file_metadata SET exif_date_time_original = NULL`, 1, 0},
		{"a photo with a file date only", `UPDATE file_metadata SET exif_date_time_original = CASE file_hash WHEN 'video' THEN '2024:06:01 10:00:00' END`, 1, 1},
	} {
		h := newHarness(t)
		for _, s := range live {
			h.addSource(t, s)
		}
		if _, err := h.d.SQL.Exec(tc.change); err != nil {
			t.Fatal(err)
		}
		h.build(t, DefaultConfig(), nil)
		if pairs, err := plannedPairs(ctx, h.d); err != nil || len(pairs) != tc.planned {
			t.Errorf("%s: planned %v, %v; want %d", tc.name, pairs, err, tc.planned)
		}
		h.copyIn(t)
		if pairs, err := copiedPairs(ctx, h.d); err != nil || len(pairs) != tc.copied {
			t.Errorf("%s: copied %v, %v; want %d", tc.name, pairs, err, tc.copied)
		}
	}
}

// giveIDs sets the Live Photo id of contents.
func (h *harness) giveIDs(t *testing.T, ids map[string]string) {
	t.Helper()
	for content, id := range ids {
		if _, err := h.d.SQL.Exec(`UPDATE file_metadata SET live_photo_id = ? WHERE file_hash = ?`, id, content); err != nil {
			t.Fatal(err)
		}
	}
}

// The id Apple writes into both files of a Live Photo decides, whatever they are
// named and dated, before a copy and after; without one on both, name and time do.
func TestLivePairsByTheirID(t *testing.T) {
	ctx := context.Background()
	const autumn = "2024:09:09 10:00:00"
	live := []source{{"a/IMG_1.HEIC", "photo", shutter, ""}, {"a/IMG_1.MOV", "video", shutter, ""}}
	with := func(more ...source) []source { return append(slices.Clone(live), more...) }
	pair := map[string]string{"photo": "video"}
	for _, tc := range []struct {
		name  string
		files []source
		ids   map[string]string
		want  map[string]string
	}{
		{"other names and times", []source{{"a/beach.HEIC", "photo", autumn, ""}, {"a/IMG_1.MOV", "video", shutter, ""}}, map[string]string{"photo": "X", "video": "X"}, pair},
		{"a video that lost its time", []source{live[0], {"a/IMG_1.MOV", "video", "", ""}}, map[string]string{"photo": "X", "video": "X"}, pair},
		{"before a photo of the video's name", with(source{"a/beach.HEIC", "own photo", autumn, ""}), map[string]string{"own photo": "X", "video": "X"}, map[string]string{"own photo": "video"}},
		{"another id", live, map[string]string{"photo": "X", "video": "Y"}, nil},
		{"only the photo has one", live, map[string]string{"photo": "X", "video": ""}, pair},
		{"only the video has one", live, map[string]string{"photo": "", "video": "X"}, pair},
		{"neither was asked", live, nil, pair},
		{"none for two files that never had one", []source{{"a/beach.HEIC", "photo", autumn, ""}, live[1]}, map[string]string{"photo": "", "video": ""}, nil},
		{"an edit with its original's id", with(source{"a/IMG_E1.JPG", "edit", shutter, ""}), map[string]string{"photo": "X", "edit": "X", "video": "X"}, pair},
		{
			"an edit and a video of its own, all one id",
			with(source{"a/IMG_E1.JPG", "edit", shutter, ""}, source{"a/IMG_E1.MOV", "edited video", shutter, ""}),
			map[string]string{"photo": "X", "edit": "X", "video": "X", "edited video": "X"},
			map[string]string{"photo": "video", "edit": "edited video"},
		},
		{
			"the JPG's id speaks for its RAW",
			[]source{{"a/IMG_1.DNG", "raw", shutter, ""}, {"a/IMG_1.JPG", "photo", shutter, ""}, live[1]},
			map[string]string{"photo": "Y", "raw": "", "video": "X"},
			nil,
		},
		{
			"the JPG has it, not its RAW",
			[]source{{"a/IMG_1.DNG", "raw", shutter, ""}, {"a/IMG_1.JPG", "photo", shutter, ""}, live[1]},
			map[string]string{"photo": "X", "raw": "", "video": "X"},
			pair,
		},
		{
			"its own video before one of its name without an id",
			with(source{"a/clip.MOV", "own video", autumn, ""}),
			map[string]string{"photo": "X", "own video": "X", "video": ""},
			map[string]string{"photo": "own video"},
		},
	} {
		for layout, cfg := range map[string]Config{"in one folder": DefaultConfig(), "in two folders": bySourceMedia()} {
			h := newHarness(t)
			for _, s := range tc.files {
				h.addSource(t, s)
			}
			h.giveIDs(t, tc.ids)
			h.build(t, cfg, nil)
			pairs, err := plannedPairs(ctx, h.d)
			if got := h.contents(t, pairs, err); !maps.Equal(got, tc.want) {
				t.Errorf("%s %s, planned: %v, want %v", tc.name, layout, got, tc.want)
			}
			h.copyIn(t)
			pairs, err = copiedPairs(ctx, h.d)
			if got := h.contents(t, pairs, err); !maps.Equal(got, tc.want) {
				t.Errorf("%s %s, copied: %v, want %v", tc.name, layout, got, tc.want)
			}
		}
	}
}

// An id found in two source folders joins each folder's own files, and none
// across them until they are copied: the plan sorts a folder at a time.
func TestLivePairsByIDShareASourceFolder(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	h.addSource(t, source{"a/beach.HEIC", "photo", shutter, ""})
	h.addSource(t, source{"b/IMG_1.MOV", "video", shutter, ""})
	h.addSource(t, source{"c/lake.HEIC", "edit", shutter, ""})
	h.addSource(t, source{"c/IMG_9.MOV", "edited video", shutter, ""})
	h.giveIDs(t, map[string]string{"photo": "X", "video": "X", "edit": "X", "edited video": "X"})
	h.build(t, DefaultConfig(), nil)
	pairs, err := plannedPairs(ctx, h.d)
	if got, want := h.contents(t, pairs, err), map[string]string{"edit": "edited video"}; !maps.Equal(got, want) {
		t.Errorf("planned: %v, want %v", got, want)
	}
}

// Two phones' files of one name in one folder keep apart, though each video is
// nearer in time to the other phone's photo.
func TestLivePairsOfTwoPhonesInOneFolder(t *testing.T) {
	ctx := context.Background()
	phoneA := []source{{"a/IMG_1.HEIC", "photo", "2024:06:03 10:00:06", ""}, {"a/IMG_1.MOV", "video", "2024:06:03 10:00:03", ""}}
	phoneB := []source{{"a/IMG_1.JPG", "photo 2", "2024:06:03 10:00:03", ""}, {"a/IMG_1.MP4", "video 2", "2024:06:03 10:00:00", ""}}
	for _, tc := range []struct {
		name  string
		files []source
		want  map[string]string
	}{
		{"both pairs", slices.Concat(phoneA, phoneB), map[string]string{"photo": "video", "photo 2": "video 2"}},
		{"one's photo, the other's video", []source{phoneA[1], phoneB[0]}, nil},
	} {
		h := newHarness(t)
		for _, s := range tc.files {
			h.addSource(t, s)
		}
		if _, err := h.d.SQL.Exec(`UPDATE file_metadata SET exif_model = '<device>' WHERE file_hash IN ('photo 2', 'video 2')`); err != nil {
			t.Fatal(err)
		}
		h.build(t, DefaultConfig(), nil)
		pairs, err := plannedPairs(ctx, h.d)
		if got := h.contents(t, pairs, err); !maps.Equal(got, tc.want) {
			t.Errorf("%s, planned: %v, want %v", tc.name, got, tc.want)
		}
		h.copyIn(t)
		pairs, err = copiedPairs(ctx, h.d)
		if got := h.contents(t, pairs, err); !maps.Equal(got, tc.want) {
			t.Errorf("%s, copied: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Files of one name taken at the same second are strangers in two source
// folders, or on two cards mounted at one path.
func TestPlannedLivePairsShareASourceFolder(t *testing.T) {
	h := newHarness(t)
	for _, s := range []source{
		{"DCIM/IMG_1.HEIC", "photo", shutter, "ONE"},
		{"DCIM/IMG_1.MOV", "video", shutter, "TWO"},
		{"a/IMG_2.HEIC", "photo 2", shutter, ""},
		{"b/IMG_2.MOV", "video 2", shutter, ""},
	} {
		h.addSource(t, s)
	}
	h.build(t, DefaultConfig(), nil)
	if pairs, err := plannedPairs(context.Background(), h.d); err != nil || len(pairs) != 0 {
		t.Errorf("pairs = %v, %v; want none", pairs, err)
	}
}

// In the library a video's photo is the one beside it when another folder has
// one of the same name, moment and camera model.
func TestCopiedLivePairsLookInTheirOwnFolderFirst(t *testing.T) {
	h := newHarness(t)
	for _, s := range []source{
		{"a/IMG_1.HEIC", "photo", shutter, ""},
		{"b/IMG_1.HEIC", "photo 2", "2024:06:03 10:00:01", ""},
		{"b/IMG_1.MOV", "video 2", shutter, ""},
		{"c/IMG_1.MOV", "video 3", "2024:06:03 10:00:01", ""},
	} {
		h.addSource(t, s)
	}
	h.build(t, DefaultConfig(), nil)
	h.copyIn(t)
	for content, target := range map[string]string{"photo": "2024/Fair/IMG_1.HEIC", "photo 2": "2024/Lake/IMG_1.HEIC", "video 2": "2024/Lake/IMG_1.MOV", "video 3": "2024/Beach/IMG_1.MOV"} {
		if _, err := h.d.SQL.Exec(`UPDATE file_registry SET file_dir = ?, file_name = ? WHERE id = (SELECT file_id FROM file_metadata WHERE file_hash = ?)`,
			path.Dir(target), path.Base(target), content); err != nil {
			t.Fatal(err)
		}
	}
	pairs, err := copiedPairs(context.Background(), h.d)
	if got, want := h.contents(t, pairs, err), map[string]string{"photo 2": "video 2"}; !maps.Equal(got, want) {
		t.Errorf("pairs = %v, want %v", got, want)
	}
}

// With one file copied and the other still to copy there is no pair; once the
// second is copied, there is.
func TestLivePairsWaitForBothFiles(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	h.addSource(t, source{"a/IMG_1.HEIC", "photo", shutter, ""})
	h.addSource(t, source{"a/IMG_1.MOV", "video", shutter, ""})
	h.build(t, DefaultConfig(), nil)
	h.copyIn(t, "photo")
	planned, err := plannedPairs(ctx, h.d)
	if err != nil || len(planned) != 0 {
		t.Errorf("planned = %v, %v; want none", planned, err)
	}
	if copied, err := copiedPairs(ctx, h.d); err != nil || len(copied) != 0 {
		t.Errorf("copied = %v, %v; want none", copied, err)
	}
	// left out now, the photo stays in the library, and its video goes there too
	if _, err := LeaveOut(ctx, h.d, nil, []string{"photo"}, "why"); err != nil {
		t.Fatal(err)
	}
	if got := h.toCopy(t); !slices.Equal(got, []string{"video"}) {
		t.Errorf("a copy brings in %v, want the video", got)
	}
	h.copyIn(t, "video")
	pairs, err := copiedPairs(ctx, h.d)
	if got := h.contents(t, pairs, err); got["photo"] != "video" {
		t.Errorf("once both are copied: %v", got)
	}
}

// items is how many the whole tree counts.
func (h *harness) items(t *testing.T) (n int) {
	t.Helper()
	tree, err := BuildTree(context.Background(), h.d)
	if err != nil {
		t.Fatal(err)
	}
	sidecars, err := PlannedSidecars(context.Background(), h.d)
	if err != nil {
		t.Fatal(err)
	}
	items, err := PlannedItems(context.Background(), h.d)
	if err != nil {
		t.Fatal(err)
	}
	counts := ItemCounts(tree, items.Shots, sidecars)
	for _, top := range Shown(tree) {
		n += counts[top.ID]
	}
	return n
}

// A pair with a file left out is no pair, at once and in the next plan. An
// edited version goes with its original, and so do both their videos. A video goes
// with its own photo, unless another of the name stays that has none.
func TestLivePairsWithoutTheFilesLeftOut(t *testing.T) {
	ctx := context.Background()
	live := []source{{"a/IMG_1.HEIC", "photo", shutter, ""}, {"a/IMG_1.MOV", "video", shutter, ""}}
	with := func(more ...source) []source { return append(slices.Clone(live), more...) }
	edit, editVideo := source{"a/IMG_E1.HEIC", "edit", shutter, ""}, source{"a/IMG_E1.MOV", "edited video", shutter, ""}
	const later = "2024:06:03 10:00:03" // too late for the same shot
	other, otherVideo := source{"a/IMG_E1.HEIC", "other", later, ""}, source{"a/IMG_E1.MOV", "other video", later, ""}
	for _, tc := range []struct {
		name  string
		files []source
		leave string
		want  map[string]string
		stay  []string // still copied
		items int
		ids   map[string]string
	}{
		{"the photo", live, "photo", nil, nil, 0, nil},
		{"the photo, its video found elsewhere too", with(source{"b/holiday.MOV", "video", shutter, ""}), "photo", nil, []string{"video"}, 1, nil},
		{"the photo, its video elsewhere under its name too", with(source{"trip/IMG_1.MOV", "video", shutter, ""}), "photo", nil, nil, 0, nil},
		{"the photo, its video elsewhere by its id too", with(source{"b/holiday.MOV", "video", shutter, ""}), "photo", nil, nil, 0, map[string]string{"photo": "X", "video": "X"}},
		{"the video", live, "video", nil, []string{"photo"}, 1, nil},
		{"the original of an edit", with(edit), "photo", nil, nil, 0, nil},
		{"the edit", with(edit, editVideo), "edit", nil, nil, 0, nil},
		{"the edit's video", with(edit, editVideo), "edited video", map[string]string{"photo": "video"}, []string{"edit", "photo", "video"}, 1, nil},
		{"beside another photo", with(other), "photo", map[string]string{"other": "video"}, []string{"other", "video"}, 1, nil},
		{
			"beside another photo with its own video", with(other, otherVideo), "photo",
			map[string]string{"other": "other video"},
			[]string{"other", "other video"},
			1, nil,
		},
		{"the photo that has the other's video by its id", with(other), "photo", nil, []string{"other"}, 1, map[string]string{"photo": "X", "video": "X", "other": "Y"}},
		{"one named otherwise", []source{{"a/beach.HEIC", "photo", later, ""}, live[1]}, "photo", nil, nil, 0, map[string]string{"photo": "X", "video": "X"}},
	} {
		for layout, cfg := range map[string]Config{"in one folder": DefaultConfig(), "in two folders": bySourceMedia()} {
			h := newHarness(t)
			for _, s := range tc.files {
				h.addSource(t, s)
			}
			h.giveIDs(t, tc.ids)
			h.build(t, cfg, nil)
			if _, err := LeaveOut(ctx, h.d, nil, []string{tc.leave}, "why"); err != nil {
				t.Fatal(err)
			}
			for _, when := range []string{"at once", "after the next plan"} {
				pairs, err := plannedPairs(ctx, h.d)
				if got := h.contents(t, pairs, err); !maps.Equal(got, tc.want) {
					t.Errorf("%s left out %s, %s: %v, want %v", tc.name, layout, when, got, tc.want)
				}
				if got := h.toCopy(t); !slices.Equal(got, tc.stay) {
					t.Errorf("%s left out %s, %s: a copy brings in %v, want %v", tc.name, layout, when, got, tc.stay)
				}
				if got := h.items(t); got != tc.items {
					t.Errorf("%s left out %s, %s: %d items, want %d", tc.name, layout, when, got, tc.items)
				}
				h.build(t, cfg, nil)
			}
		}
	}
}

// A photo left out that stays, as its folder is copied as is, keeps its video,
// wherever the plan takes the two from. In two top folders each counts as an item.
func TestLivePairsOfAFolderCopiedAsIs(t *testing.T) {
	ctx := context.Background()
	rules := []config.FolderRule{{Source: "/src/asis", SendTo: "asis"}}
	cfg := DefaultConfig()
	cfg.SendTo = rules
	live := []source{{"a/IMG_1.HEIC", "photo", shutter, ""}, {"a/IMG_1.MOV", "video", shutter, ""}}
	with := func(more ...source) []source { return append(slices.Clone(live), more...) }
	asIsPhoto, asIsVideo := source{"asis/IMG_1.HEIC", "photo", shutter, ""}, source{"asis/IMG_1.MOV", "video", shutter, ""}
	pair := map[string]string{"photo": "video"}
	for _, tc := range []struct {
		name            string
		files           []source
		planned, copied map[string]string
		items           int
	}{
		{"the pair is in it", []source{asIsPhoto, asIsVideo}, pair, pair, 1},
		{"the pair is there too", with(asIsPhoto, asIsVideo), pair, pair, 1},
		{"its photo is", with(asIsPhoto), pair, pair, 2},
		{"its video is", with(asIsVideo), nil, nil, 1},
		{
			"the edit is", with(source{"a/IMG_E1.HEIC", "edit", shutter, ""}, source{"asis/IMG_E1.HEIC", "edit", shutter, ""}),
			map[string]string{"edit": "video"},
			map[string]string{"edit": "video"},
			2,
		},
	} {
		h := newHarness(t)
		for _, s := range tc.files {
			h.addSource(t, s)
		}
		h.build(t, cfg, nil)
		if _, err := LeaveOut(ctx, h.d, rules, []string{"photo"}, "why"); err != nil {
			t.Fatal(err)
		}
		for _, when := range []string{"at once", "after the next plan"} {
			pairs, err := plannedPairs(ctx, h.d)
			want := tc.planned
			if tc.name == "the edit is" && when == "at once" {
				want = nil // the plan has the video with the photo now left out
			}
			if got := h.contents(t, pairs, err); !maps.Equal(got, want) {
				t.Errorf("%s, %s: planned %v, want %v", tc.name, when, got, want)
			}
			if got := h.items(t); got != tc.items {
				t.Errorf("%s, %s: %d items, want %d", tc.name, when, got, tc.items)
			}
			h.build(t, cfg, nil)
		}
		h.copyIn(t, h.toCopy(t)...)
		pairs, err := copiedPairs(ctx, h.d)
		if got := h.contents(t, pairs, err); !maps.Equal(got, tc.copied) {
			t.Errorf("%s: copied %v, want %v", tc.name, got, tc.copied)
		}
	}
}

// The plan takes one copy of a photo, and what goes with the photo in another
// folder goes with the copy taken: one number, one pair, its sidecar beside it.
// A folder copied as is stays as it was, its names too: the other half may then
// have another number, and their id still tells them for a pair.
func TestAPhotoTakenFromAnotherFolderKeepsWhatGoesWithIt(t *testing.T) {
	ctx := context.Background()
	const autumn = "2024:09:09 10:00:00"
	june, asIs := "2024/06_June/03/", "asis/"
	first := source{"a/IMG_1.HEIC", "first", "2024:06:03 09:00:00", ""} // takes the name
	photo, video, sidecar := source{"DCIM/IMG_1.HEIC", "photo", shutter, ""}, source{"DCIM/IMG_1.MOV", "video", shutter, ""}, source{"DCIM/IMG_1.AAE", "sidecar", "", ""}
	pair := map[string]string{"photo": "video"}
	for _, tc := range []struct {
		name  string
		files []source
		ids   map[string]string
		want  map[string]string // content → where it goes, but for the first
		pairs map[string]string
	}{
		{
			"the photo alone in a named folder",
			[]source{first, {"trip/IMG_1.HEIC", "photo", shutter, ""}, photo, video, sidecar},
			nil,
			map[string]string{"photo": june + "IMG_1_2.HEIC", "video": june + "IMG_1_2.MOV", "sidecar": june + "IMG_1_2.AAE"},
			pair,
		},
		{
			"on another drive",
			[]source{first, {"trip/IMG_1.HEIC", "photo", shutter, "TWO"}, {photo.path, photo.content, shutter, "ONE"}, {video.path, video.content, shutter, "ONE"}, {sidecar.path, sidecar.content, "", "ONE"}},
			nil,
			map[string]string{"photo": june + "IMG_1_2.HEIC", "video": june + "IMG_1_2.MOV", "sidecar": june + "IMG_1_2.AAE"},
			pair,
		},
		{
			"the video alone in a named folder",
			[]source{first, {"trip/IMG_1.MOV", "video", shutter, ""}, photo, video, sidecar},
			nil,
			map[string]string{"photo": june + "IMG_1_2.HEIC", "video": june + "IMG_1_2.MOV", "sidecar": june + "IMG_1_2.AAE"},
			pair,
		},
		{
			"the photo in a folder copied as is",
			[]source{first, {"a/IMG_1.MOV", "first video", first.taken, ""}, {"asis/IMG_1.HEIC", "photo", shutter, ""}, photo, video, sidecar},
			map[string]string{"photo": "X", "video": "X"},
			map[string]string{"photo": asIs + "IMG_1.HEIC", "video": june + "IMG_1_2.MOV", "sidecar": asIs + "IMG_1.AAE"},
			pair,
		},
		{
			"the video in a folder copied as is",
			[]source{first, {"asis/IMG_1.MOV", "video", shutter, ""}, photo, video},
			map[string]string{"photo": "X", "video": "X"},
			map[string]string{"photo": june + "IMG_1_2.HEIC", "video": asIs + "IMG_1.MOV"},
			pair,
		},
		{
			"the sidecar in a folder copied as is",
			[]source{first, {"asis/IMG_1.AAE", "sidecar", "", ""}, photo, video, sidecar},
			nil,
			map[string]string{"photo": june + "IMG_1_2.HEIC", "video": june + "IMG_1_2.MOV", "sidecar": asIs + "IMG_1.AAE"},
			pair,
		},
		{
			"under another name, by the id",
			[]source{first, {"trip/IMG_9.HEIC", "photo", shutter, ""}, photo, video},
			map[string]string{"photo": "X", "video": "X"},
			map[string]string{"photo": june + "IMG_9.HEIC", "video": june + "IMG_1.MOV"},
			pair,
		},
		{ // once copied nothing would tell them for a pair
			"under another name, no id",
			[]source{first, {"trip/IMG_9.HEIC", "photo", shutter, ""}, photo, video},
			nil,
			map[string]string{"photo": june + "IMG_9.HEIC", "video": june + "IMG_1.MOV"},
			nil,
		},
		{
			"beside another sidecar of the name",
			[]source{first, {"trip/IMG_1.HEIC", "photo", shutter, ""}, {"trip/IMG_1.AAE", "its own", "", ""}, photo, video, sidecar},
			nil,
			map[string]string{"photo": june + "IMG_1_2.HEIC", "its own": june + "IMG_1_2.AAE", "video": june + "IMG_1_2.MOV", "sidecar": "orphan/IMG_1.AAE"},
			pair,
		},
		{
			"beside another video of the name",
			[]source{first, {"trip/IMG_1.HEIC", "photo", shutter, ""}, {"trip/IMG_1.MOV", "stranger", autumn, ""}, photo, video},
			nil,
			map[string]string{"photo": june + "IMG_1_2.HEIC", "stranger": "2024/09_September/09/IMG_1.MOV", "video": june + "IMG_1.MOV"},
			nil,
		},
		{
			"beside another video of the name, by the id",
			[]source{first, {"trip/IMG_1.HEIC", "photo", shutter, ""}, {"trip/IMG_1.MOV", "stranger", autumn, ""}, photo, video},
			map[string]string{"photo": "X", "video": "X", "stranger": "Y"},
			map[string]string{"photo": june + "IMG_1_2.HEIC", "stranger": "2024/09_September/09/IMG_1.MOV", "video": june + "IMG_1_2.MOV"},
			pair,
		},
		{
			"beside another video of the name and time, by the id",
			[]source{first, {"trip/IMG_1.HEIC", "photo", shutter, ""}, {"trip/IMG_1.MOV", "stranger", shutter, ""}, photo, video},
			map[string]string{"photo": "X", "video": "X"},
			map[string]string{"photo": june + "IMG_1_2.HEIC", "stranger": june + "IMG_1.MOV", "video": june + "IMG_1_2.MOV"},
			pair,
		},
		{
			"an edit stays with its sidecar",
			[]source{first, {"trip/IMG_1.HEIC", "photo", shutter, ""}, photo, {"DCIM/IMG_E1.HEIC", "edit", shutter, ""}, sidecar},
			nil,
			map[string]string{"photo": june + "IMG_1_2.HEIC", "edit": june + "IMG_E1.HEIC", "sidecar": june + "IMG_1.AAE"},
			nil,
		},
		{
			"under another name, no id, an edit beside the video",
			[]source{first, {"trip/IMG_9.HEIC", "photo", shutter, ""}, photo, {"DCIM/IMG_E1.HEIC", "edit", shutter, ""}, video},
			nil,
			map[string]string{"photo": june + "IMG_9.HEIC", "edit": june + "IMG_E1.HEIC", "video": june + "IMG_1.MOV"},
			map[string]string{"edit": "video"},
		},
		{
			"an edit's own video, both photos taken from elsewhere",
			[]source{first, {"trip/IMG_1.HEIC", "photo", shutter, ""}, {"zoo/IMG_E1.HEIC", "edit", shutter, ""}, photo, {"DCIM/IMG_E1.HEIC", "edit", shutter, ""}, {"DCIM/IMG_E1.MOV", "video", shutter, ""}},
			nil,
			map[string]string{"photo": june + "IMG_1_2.HEIC", "edit": june + "IMG_E1.HEIC", "video": june + "IMG_E1.MOV"},
			map[string]string{"edit": "video"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			for _, s := range tc.files {
				h.addSource(t, s)
			}
			h.giveIDs(t, tc.ids)
			cfg := DefaultConfig()
			cfg.SendTo = []config.FolderRule{{Source: "/src/asis", SendTo: "asis"}}
			h.build(t, cfg, nil)
			got := h.targets(t)
			delete(got, "first")
			delete(got, "first video")
			if !maps.Equal(got, tc.want) {
				t.Errorf("the plan puts them at %v, want %v", got, tc.want)
			}
			pairs, err := plannedPairs(ctx, h.d)
			got = h.contents(t, pairs, err)
			delete(got, "first")
			if !maps.Equal(got, tc.pairs) {
				t.Errorf("planned %v, want %v", got, tc.pairs)
			}
			h.copyIn(t)
			pairs, err = copiedPairs(ctx, h.d)
			got = h.contents(t, pairs, err)
			delete(got, "first")
			if !maps.Equal(got, tc.pairs) {
				t.Errorf("copied %v, want %v", got, tc.pairs)
			}
		})
	}
}

// A sidecar put beside its photo in a folder copied as is takes no name from the
// files there, copied or waiting, nor the name of another photo's sidecar.
func TestASidecarFromElsewhereLeavesAFolderCopiedAsIsItsNames(t *testing.T) {
	cfg := DefaultConfig()
	cfg.SendTo = []config.FolderRule{{Source: "/src/asis", SendTo: "asis"}}
	const early = "2024:06:03 09:00:00"
	for _, tc := range []struct {
		name            string
		copied, waiting []source
		want            map[string]string // content → where it goes
	}{
		{
			"the photo's own sidecar is copied",
			[]source{{"asis/IMG_1.AAE", "its own", "", ""}},
			[]source{{"asis/IMG_1_2.AAE", "a name with a number", "", ""}},
			map[string]string{"its own": "asis/IMG_1.AAE", "a name with a number": "asis/IMG_1_2.AAE", "photo": "asis/IMG_1.HEIC", "sidecar": "asis/IMG_1_3.AAE"},
		},
		{
			"another photo of the name is copied",
			[]source{{"asis/IMG_1.HEIC", "older", early, ""}},
			nil,
			map[string]string{"older": "asis/IMG_1.HEIC", "photo": "asis/IMG_1_2.HEIC", "sidecar": "asis/IMG_1_2.AAE"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			for _, s := range tc.copied {
				h.addSource(t, s)
			}
			h.build(t, cfg, nil)
			h.copyIn(t)
			for _, s := range append(tc.waiting, source{"asis/IMG_1.HEIC", "photo", shutter, ""}, source{"DCIM/IMG_1.HEIC", "photo", shutter, ""}, source{"DCIM/IMG_1.AAE", "sidecar", "", ""}) {
				h.addSource(t, s)
			}
			h.build(t, cfg, nil)
			if got := h.targets(t); !maps.Equal(got, tc.want) {
				t.Errorf("the plan puts them at %v, want %v", got, tc.want)
			}
		})
	}
}

// A merge that gives a video a new number leaves its photo's name in a folder
// copied as is.
func TestMergeKeepsTheNamesOfAFolderCopiedAsIs(t *testing.T) {
	ctx := context.Background()
	const june10 = "2024:06:10 10:00:00"
	h := newHarness(t)
	for _, s := range []source{
		{"a/IMG_1.MOV", "first video", shutter, ""},
		{"asis/IMG_1.HEIC", "photo", june10, ""},
		{"DCIM/IMG_1.HEIC", "photo", june10, ""},
		{"DCIM/IMG_1.MOV", "video", june10, ""},
		{"DCIM/IMG_1.AAE", "sidecar", "", ""},
	} {
		h.addSource(t, s)
	}
	cfg := DefaultConfig()
	cfg.SendTo = []config.FolderRule{{Source: "/src/asis", SendTo: "asis"}}
	h.build(t, cfg, nil)
	tree, err := BuildTree(ctx, h.d)
	if err != nil {
		t.Fatal(err)
	}
	ids := folderIDs(t, h.d)
	if tree, _, err = applyEdit(tree, Edit{Op: OpMerge, Nodes: []int64{ids["2024/06_June/03"], ids["2024/06_June/10"]}}); err != nil {
		t.Fatal(err)
	}
	if err := Confirm(ctx, h.d, tree); err != nil {
		t.Fatal(err)
	}
	got := h.targets(t)
	if path.Base(got["video"]) != "IMG_1_2.MOV" || got["photo"] != "asis/IMG_1.HEIC" || got["sidecar"] != "asis/IMG_1.AAE" {
		t.Errorf("after the merge: %v; want the video numbered, and the names in asis as they were", got)
	}
}

// Whatever is edited, a folder counts what a reader of its files would show: one
// of the files of a shot that are there, and no sidecar. The copy keeps every pair.
func TestItemCountsFollowEdits(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	for _, s := range []source{
		{"a/IMG_1.HEIC", "one", "2024:06:03 10:00:00", ""},
		{"a/IMG_1.MOV", "one video", "2024:06:03 10:00:00", ""},
		{"a/IMG_2.HEIC", "two", "2024:06:10 10:00:00", ""},
		{"a/IMG_2.MOV", "two video", "2024:06:10 10:00:01", ""},
		{"a/IMG_1.DNG", "one, raw", "2024:06:03 10:00:00", ""},
		{"a/IMG_E1.HEIC", "one's edit", "2024:06:03 10:00:00", ""},
		{"a/IMG_3.HEIC", "three", "2024:06:20 10:00:00", ""},
		{"a/IMG_4.MOV", "four", "2024:06:20 10:00:00", ""},
		{"a/IMG_1.AAE", "one's sidecar", "", ""},
		{"a/IMG_9.AAE", "orphan", "", ""},
		{"asis/five.JPG", "five", "2024:06:20 10:00:00", ""},
		{"asis/edits/IMG_8.AAE", "sidecar in a folder of its own", "", ""},
	} {
		h.addSource(t, s)
	}
	cfg := bySourceMedia()
	cfg.SendTo = []config.FolderRule{{Source: "/src/asis", SendTo: "asis"}}
	h.build(t, cfg, nil)
	planned, err := PlannedItems(ctx, h.d)
	pairs := planned.Pairs
	want := h.contents(t, pairs, err)
	if len(want) != 2 {
		t.Fatalf("pairs = %v, want two", want)
	}
	sidecars, err := PlannedSidecars(ctx, h.d)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := BuildTree(ctx, h.d)
	if err != nil {
		t.Fatal(err)
	}
	ids := folderIDs(t, h.d)
	day3, day10 := ids["2024/06_June/03"], ids["2024/06_June/10"]
	photos3, videos3 := ids["2024/06_June/03/Photos"], ids["2024/06_June/03/Videos"]
	// check answers the count of each of ids, once every folder's is right
	check := func(when string, ids ...int64) (got []int) {
		t.Helper()
		counts := ItemCounts(tree, planned.Shots, sidecars)
		shotOf := map[string][]string{}
		for _, shot := range planned.Shots {
			for _, f := range shot.Files {
				shotOf[f] = shot.Files
			}
		}
		var walk func(nodes []Node)
		walk = func(nodes []Node) {
			for _, n := range nodes {
				files, err := NodeFiles(ctx, h.d, n)
				if err != nil {
					t.Fatal(err)
				}
				items := 0
				for _, f := range files {
					first := slices.IndexFunc(shotOf[f], func(o string) bool { return slices.Contains(files, o) })
					if path.Ext(f) != ".AAE" && (first < 0 || shotOf[f][first] == f) {
						items++
					}
				}
				if count, ok := counts[n.ID]; !ok || count != items {
					t.Errorf("%s: %s counts %d items (%v), holds %d", when, n.Name, count, ok, items)
				}
				walk(n.Children)
			}
		}
		walk(tree)
		for _, id := range ids {
			got = append(got, counts[id])
		}
		return got
	}
	if got := check("as planned", ids["2024"], day3, photos3, videos3, ids["asis"], ids["asis/edits"]); !slices.Equal(got, []int{4, 1, 1, 1, 1, 0}) {
		t.Errorf("as planned year, day, Photos, Videos, asis, edits = %v, want 4 1 1 1 1 0", got)
	}
	for _, step := range []struct {
		edit Edit
		at   int64
		want int
	}{
		{Edit{Op: OpRename, Node: photos3, To: "Stills"}, photos3, 1},
		{Edit{Op: OpMerge, Nodes: []int64{photos3, videos3}}, photos3, 1},
		{Edit{Op: OpFlatten, Nodes: []int64{day10}}, day10, 1},
		{Edit{Op: OpDelete, Nodes: []int64{photos3}}, day3, 1},
		{Edit{Op: OpMerge, Nodes: []int64{day3, day10}}, day3, 2},
	} {
		if tree, _, err = applyEdit(tree, step.edit); err != nil {
			t.Fatalf("%s: %v", step.edit.Op, err)
		}
		if got := check(string(step.edit.Op), step.at); got[0] != step.want {
			t.Errorf("after %s: %d items in the folder, want %d", step.edit.Op, got[0], step.want)
		}
	}
	if err := Confirm(ctx, h.d, tree); err != nil {
		t.Fatal(err)
	}
	h.copyIn(t)
	copied, err := copiedPairs(ctx, h.d)
	if got := h.contents(t, copied, err); !maps.Equal(got, want) {
		t.Errorf("copied as edited: %v, want %v", got, want)
	}
}

// targets is each planned file's path in the library, by content.
func (h *harness) targets(t *testing.T) map[string]string {
	t.Helper()
	var rows []struct {
		Content string `db:"file_hash"`
		Target  string `db:"target_path"`
	}
	if err := h.d.SQL.Select(&rows, `SELECT fm.file_hash, ve.target_path
		FROM virtual_fs_entries ve JOIN file_metadata fm ON fm.file_id = ve.file_id`); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, r := range rows {
		out[r.Content] = r.Target
	}
	return out
}

// A merge that lands files on taken names renames them, and of the files in
// other folders only the rest of a renamed file's own capture: a copied pair is
// known by its one name, and a stranger of that name is nobody's business.
func TestMergeRenamesOnlyWhatMovedAndItsCapture(t *testing.T) {
	const june3, june10, sept = "2024:06:03 10:00:00", "2024:06:10 10:00:00", "2024:09:09 10:00:00"
	photos, videos := []string{"03/Photos", "10/Photos"}, []string{"03/Videos", "10/Videos"}
	for _, tc := range []struct {
		name    string
		files   []source
		cfg     Config
		merge   []string          // under 2024/06_June
		renamed map[string]string // outside the merged folder: content → its name now
	}{
		{"another card's photo at the same path", []source{
			{"a/IMG_1.JPG", "first", june3, ""}, {"DCIM/IMG_1.JPG", "second", june10, "ONE"}, {"DCIM/IMG_1.JPG", "stranger", sept, "TWO"},
		}, DefaultConfig(), []string{"03", "10"}, nil},
		{"a video of the same name months later", []source{
			{"a/IMG_1.HEIC", "first", june3, ""}, {"b/IMG_1.HEIC", "second", june10, ""}, {"b/IMG_1.MOV", "stranger", sept, ""},
		}, DefaultConfig(), []string{"03", "10"}, nil},
		{"a stranger with a number already", []source{
			{"a/IMG_1.HEIC", "first", june3, ""},
			{"b/IMG_1.HEIC", "second", june10, ""},
			{"c/IMG_1.MOV", "third", "2024:09:09 09:00:00", ""},
			{"b/IMG_1.MOV", "stranger", sept, ""},
		}, DefaultConfig(), []string{"03", "10"}, nil},
		{"the photo's video", []source{
			{"a/IMG_1.HEIC", "first", june3, ""},
			{"a/IMG_1.MOV", "first video", june3, ""},
			{"b/IMG_1.HEIC", "second", june10, ""},
			{"b/IMG_1.MOV", "second video", june10, ""},
		}, bySourceMedia(), photos, map[string]string{"second video": "IMG_1_2.MOV"}},
		{"the video's photo and its sidecar", []source{
			{"a/IMG_1.HEIC", "first", june3, ""},
			{"a/IMG_1.MOV", "first video", june3, ""},
			{"b/IMG_1.HEIC", "second", june10, ""},
			{"b/IMG_1.MOV", "second video", june10, ""},
			{"b/IMG_1.AAE", "sidecar", "", ""},
		}, bySourceMedia(), videos, map[string]string{"second": "IMG_1_2.HEIC", "sidecar": "IMG_1_2.AAE"}},
		{"the video of a photo taken from another folder", []source{
			{"a/IMG_1.HEIC", "first", june3, ""},
			{"trip/IMG_1.HEIC", "second", june10, ""},
			{"DCIM/IMG_1.HEIC", "second", june10, ""},
			{"DCIM/IMG_1.MOV", "second video", june10, ""},
		}, bySourceMedia(), photos, map[string]string{"second video": "IMG_1_2.MOV"}},
		{"the photo's video, not another card's", []source{
			{"a/IMG_1.HEIC", "first", june3, ""},
			{"DCIM/IMG_1.HEIC", "second", june10, "ONE"},
			{"DCIM/IMG_1.MOV", "second video", june10, "ONE"},
			{"DCIM/IMG_1.HEIC", "stranger", sept, "TWO"},
			{"DCIM/IMG_1.MOV", "stranger's video", sept, "TWO"},
		}, bySourceMedia(), photos, map[string]string{"second video": "IMG_1_2.MOV"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := newHarness(t)
			for _, s := range tc.files {
				h.addSource(t, s)
			}
			h.build(t, tc.cfg, nil)
			before := h.targets(t)
			tree, err := BuildTree(ctx, h.d)
			if err != nil {
				t.Fatal(err)
			}
			ids := folderIDs(t, h.d)
			tree, _, err = applyEdit(tree, Edit{Op: OpMerge, Nodes: []int64{ids["2024/06_June/"+tc.merge[0]], ids["2024/06_June/"+tc.merge[1]]}})
			if err != nil {
				t.Fatal(err)
			}
			planned, err := plannedPairs(ctx, h.d)
			pairs := h.contents(t, planned, err)
			if err := Confirm(ctx, h.d, tree); err != nil {
				t.Fatal(err)
			}
			after := h.targets(t)
			for content, was := range before {
				if slices.Contains(tc.merge, strings.TrimPrefix(path.Dir(was), "2024/06_June/")) {
					continue // in a merged folder
				}
				want := was
				if name := tc.renamed[content]; name != "" {
					want = path.Dir(was) + "/" + name
				}
				if after[content] != want {
					t.Errorf("%s was %s, is %s, want %s", content, was, after[content], want)
				}
			}
			h.copyIn(t)
			copied, err := copiedPairs(ctx, h.d)
			if got := h.contents(t, copied, err); !maps.Equal(got, pairs) {
				t.Errorf("copied pairs = %v, want those planned, %v", got, pairs)
			}
		})
	}
}

// cancelledAfter is a context that is cancelled once Err was asked so many times.
type cancelledAfter struct {
	context.Context
	calls *int
}

func (c cancelledAfter) Err() error {
	if *c.calls == 0 {
		return context.Canceled
	}
	*c.calls--
	return nil
}

// Cut short at any file, the pairs are an error, never a wrong answer: files
// not reached have no time or device, and strangers of one name would pair.
func TestLivePairsCancelledAreNoAnswer(t *testing.T) {
	h := newHarness(t)
	files := []source{
		{"a/IMG_1.HEIC", "photo", shutter, ""},
		{"a/IMG_1.MOV", "video", shutter, ""},
		{"a/IMG_2.HEIC", "stranger", shutter, ""},
		{"a/IMG_2.MOV", "stranger's video", "2024:09:09 10:00:00", ""},
	}
	for _, s := range files {
		h.addSource(t, s)
	}
	h.build(t, DefaultConfig(), nil)
	want := map[string]string{"photo": "video"}
	for _, read := range []func(context.Context, *db.DB) ([]LivePair, error){plannedPairs, copiedPairs} {
		for n := range len(files) + 1 {
			calls := n
			pairs, err := read(cancelledAfter{context.Background(), &calls}, h.d)
			if n < len(files) && !errors.Is(err, context.Canceled) {
				t.Errorf("cancelled at file %d: %v, %v; want it refused", n, pairs, err)
			}
		}
		pairs, err := read(context.Background(), h.d)
		if got := h.contents(t, pairs, err); !maps.Equal(got, want) {
			t.Errorf("pairs = %v, want %v", got, want)
		}
		h.copyIn(t)
	}
}

// A sidecar that waits for a copied photo keeps its name when a merge renumbers
// a video: the copied photo keeps its own, and the plan had the sidecar go with
// that photo, not with the one left out beside it.
func TestMergeKeepsTheSidecarOfACopiedPhoto(t *testing.T) {
	const june3, june10 = "2024:06:03 10:00:00", "2024:06:10 10:00:00"
	for _, tc := range []struct {
		name, other string // another photo of the capture, or of its name
		otherDay    string // the day it was taken
		waits       bool   // not left out
		sidecar     string
	}{
		{"planned beside it", "IMG_E1.JPG", "10", false, "2024/06_June/10/Photos/IMG_1.AAE"},
		{"planned beside it, the edit waiting", "IMG_E1.JPG", "10", true, "2024/06_June/10/Photos/IMG_1.AAE"},
		{"planned beside it, the photo left out of the same name", "IMG_1.JPG", "10", false, "2024/06_June/10/Photos/IMG_1.AAE"},
		{"planned with neither photo", "IMG_E1.JPG", "12", false, "orphan/IMG_1.AAE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := newHarness(t)
			otherTaken := "2024:06:" + tc.otherDay + " 10:00:00"
			for _, s := range []source{
				{"a/IMG_1.HEIC", "first", june3, ""},
				{"a/IMG_1.MOV", "first video", june3, ""},
				{"b/IMG_1.HEIC", "kept", june10, ""},
				{"b/IMG_1.AAE", "sidecar", "", ""},
				{"b/" + tc.other, "other", otherTaken, ""},
				{"b/IMG_1.MOV", "video", otherTaken, ""},
			} {
				h.addSource(t, s)
			}
			h.build(t, bySourceMedia(), nil)
			ids := folderIDs(t, h.d)
			tree, err := BuildTree(ctx, h.d)
			if err != nil {
				t.Fatal(err)
			}
			tree, _, err = applyEdit(tree, Edit{Op: OpMerge, Nodes: []int64{ids["2024/06_June/03/Videos"], ids["2024/06_June/"+tc.otherDay+"/Videos"]}})
			if err != nil {
				t.Fatal(err)
			}
			h.copyIn(t, "kept")
			if !tc.waits {
				if _, err := LeaveOut(ctx, h.d, nil, []string{"other"}, "why"); err != nil {
					t.Fatal(err)
				}
			}
			if err := Confirm(ctx, h.d, tree); err != nil {
				t.Fatal(err)
			}
			if got := h.targets(t); got["sidecar"] != tc.sidecar || path.Base(got["video"]) != "IMG_1_2.MOV" {
				t.Errorf("sidecar is %s, video %s; want %s and a new number", got["sidecar"], got["video"], tc.sidecar)
			}
			// worked out again from the plan as it is named now
			if _, err := LeaveOut(ctx, h.d, nil, []string{"first video"}, "why"); err != nil {
				t.Fatal(err)
			}
			if got := h.toCopy(t); !slices.Contains(got, "sidecar") || slices.Contains(got, "other") != tc.waits {
				t.Errorf("a copy brings in %v, want the sidecar and no photo left out", got)
			}
		})
	}
}

// A photo and its video that both wait keep one name through a merge of the
// videos, whatever photo of that name was copied before, and a sidecar goes with
// its own photo.
func TestMergeKeepsAWaitingPairBesideACopiedPhoto(t *testing.T) {
	const june3, june10 = "2024:06:03 10:00:00", "2024:06:10 10:00:00"
	first := []source{{"a/IMG_1.HEIC", "first", june3, ""}, {"a/IMG_1.MOV", "first video", june3, ""}}
	for _, tc := range []struct {
		name         string
		copied, wait []source
		photo, video string
		names        map[string]string
	}{
		{
			"an older import's",
			[]source{{"old/IMG_1.JPG", "copied", "2024:06:10 08:00:00", ""}},
			[]source{{"b/IMG_1.HEIC", "photo", june10, ""}, {"b/IMG_1.MOV", "video", june10, ""}, {"b/IMG_1.AAE", "sidecar", "", ""}},
			"photo", "video",
			map[string]string{"photo": "IMG_1_2.HEIC", "video": "IMG_1_2.MOV", "sidecar": "IMG_1_2.AAE"},
		},
		{
			"the original of its edit",
			[]source{{"b/IMG_1.HEIC", "copied", june10, ""}},
			[]source{{"b/IMG_1.MOV", "video", june10, ""}, {"b/IMG_E1.HEIC", "edit", june10, ""}, {"b/IMG_E1.MOV", "edited video", june10, ""}},
			"edit", "edited video",
			map[string]string{"edit": "IMG_E1_2.HEIC", "edited video": "IMG_E1_2.MOV"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := newHarness(t)
			for _, s := range tc.copied {
				h.addSource(t, s)
			}
			h.build(t, bySourceMedia(), nil)
			h.copyIn(t)
			for _, s := range slices.Concat(first, tc.wait) {
				h.addSource(t, s)
			}
			h.build(t, bySourceMedia(), nil)
			tree, err := BuildTree(ctx, h.d)
			if err != nil {
				t.Fatal(err)
			}
			ids := folderIDs(t, h.d)
			tree, _, err = applyEdit(tree, Edit{Op: OpMerge, Nodes: []int64{ids["2024/06_June/03/Videos"], ids["2024/06_June/10/Videos"]}})
			if err != nil {
				t.Fatal(err)
			}
			if err := Confirm(ctx, h.d, tree); err != nil {
				t.Fatal(err)
			}
			got := h.targets(t)
			for content, want := range tc.names {
				if path.Base(got[content]) != want {
					t.Errorf("%s is %s, want %s", content, got[content], want)
				}
			}
			h.copyIn(t)
			pairs, err := copiedPairs(ctx, h.d)
			if got := h.contents(t, pairs, err); got[tc.photo] != tc.video {
				t.Errorf("copied pairs = %v, want %s with its %s", got, tc.photo, tc.video)
			}
		})
	}
}
