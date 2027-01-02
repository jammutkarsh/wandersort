package vfs

import (
	"context"
	"errors"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/db"
	"github.com/jammutkarsh/wandersort/pkg/logger"
)

// source is one file of a leave-out case; content is its hash.
type source struct{ path, content, taken, volume string }

const shutter = "2024:06:03 10:00:00"

func (h *harness) addSource(t *testing.T, s source) {
	t.Helper()
	media := map[string]string{".MOV": classifier.MediaTypeVideo, ".MP4": classifier.MediaTypeVideo, ".AAE": classifier.MediaTypeSidecar, ".XMP": classifier.MediaTypeSidecar, ".DNG": classifier.MediaTypeRaw}[path.Ext(s.path)]
	if media == "" {
		media = classifier.MediaTypeImage
	}
	meta := classifier.CommonMetadata{}
	if media != classifier.MediaTypeSidecar {
		meta = metaWith(s.taken, 0, 0, 4000, 3000)
	}
	id := h.addFile(t, s.path, media, meta)
	if _, err := h.d.SQL.Exec(`UPDATE file_metadata SET file_hash = ? WHERE file_id = ?`, s.content, id); err != nil {
		t.Fatal(err)
	}
	if _, err := h.d.SQL.Exec(`UPDATE file_registry SET volume_uuid = ? WHERE id = ?`, s.volume, id); err != nil {
		t.Fatal(err)
	}
}

// toCopy is the content of every planned file a copy would bring in, sorted.
func (h *harness) toCopy(t *testing.T) []string {
	t.Helper()
	var got []string
	if err := h.d.SQL.Select(&got, `SELECT fm.file_hash FROM virtual_fs_entries ve JOIN file_metadata fm ON fm.file_id = ve.file_id
		WHERE NOT `+db.LeftOut("ve.file_id")+` ORDER BY fm.file_hash`); err != nil {
		t.Fatal(err)
	}
	return got
}

// What goes with a content left out, the same at once as in the next plan, and
// all of it back with it.
func TestLeaveOutTakesEveryCopyAndCompanion(t *testing.T) {
	live := []source{{"a/IMG_1.HEIC", "photo", shutter, ""}, {"a/IMG_1.MOV", "video", shutter, ""}, {"a/IMG_1.AAE", "sidecar", "", ""}}
	with := func(more ...source) []source { return append(slices.Clone(live), more...) }
	for _, tc := range []struct {
		name  string
		files []source
		leave []string
		want  []string // still copied
	}{
		{"every copy", []source{
			{"a/IMG_1.JPG", "photo", shutter, ""}, {"b/beach.JPG", "photo", shutter, ""}, {"c/IMG_1.JPG", "photo", shutter, ""}, {"b/hut.JPG", "other", shutter, ""},
		}, []string{"photo"}, []string{"other"}},
		{"a photo's video and sidecar", live, []string{"photo"}, nil},
		{"a photo's video begun three seconds before it", []source{{"a/IMG_1.HEIC", "photo", "2024:06:03 10:00:03", ""}, {"a/IMG_1.MOV", "video", shutter, ""}}, []string{"photo"}, nil},
		{"not while a photo of the capture stays, its time unknown", with(source{"a/IMG_E1.JPG", "edited", "", ""}), []string{"photo"}, []string{"edited", "sidecar", "video"}},
		{"beside a duplicate the plan didn't take", []source{
			{"trip/beach.HEIC", "photo", shutter, ""}, {"DCIM/IMG_1.HEIC", "photo", shutter, ""}, {"DCIM/IMG_1.MOV", "video", shutter, ""},
		}, []string{"photo"}, nil},
		{"not a video that is also elsewhere on its own", with(source{"b/holiday.MOV", "video", shutter, ""}), []string{"photo"}, []string{"video"}},
		{"a video and sidecar also elsewhere without a photo", with(source{"trip/IMG_1.MOV", "video", shutter, ""}, source{"trip/IMG_1.AAE", "sidecar", "", ""}), []string{"photo"}, nil},
		{"not a sidecar that is also elsewhere under another name", with(source{"b/holiday.AAE", "sidecar", "", ""}), []string{"photo"}, []string{"sidecar"}},
		{"not what is also beside a photo that stays", with(
			source{"trip/IMG_1.HEIC", "other", shutter, ""}, source{"trip/IMG_1.MOV", "video", shutter, ""}, source{"trip/IMG_1.AAE", "sidecar", "", ""},
			source{"c/IMG_1.MOV", "video", shutter, ""},
		), []string{"photo"}, []string{"other", "sidecar", "video"}},
		{"a sidecar goes alone", live, []string{"sidecar"}, []string{"photo", "video"}},
		{"a video goes alone", live, []string{"video"}, []string{"photo", "sidecar"}},
		{"another card's capture at the same path stays", []source{
			{"DCIM/IMG_1.HEIC", "photo", shutter, "ONE"},
			{"DCIM/IMG_1.MOV", "video", shutter, "ONE"},
			{"DCIM/IMG_1.HEIC", "photo 2", "2024:09:09 10:00:00", "TWO"},
			{"DCIM/IMG_1.MOV", "video 2", "2024:09:09 10:00:00", "TWO"},
		}, []string{"photo"}, []string{"photo 2", "video 2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := newHarness(t)
			for _, s := range tc.files {
				h.addSource(t, s)
			}
			cfg := DefaultConfig()
			h.build(t, cfg, nil)
			before := h.toCopy(t)

			answer, err := LeaveOut(ctx, h.d, nil, tc.leave, "why")
			if err != nil || len(answer.Added) != len(tc.leave) || len(answer.Unknown) != 0 || len(answer.AsIs) != 0 {
				t.Fatalf("LeaveOut = %+v, %v; want all of %v added", answer, err, tc.leave)
			}
			if got := h.toCopy(t); !slices.Equal(got, tc.want) {
				t.Errorf("at once a copy brings in %v, want %v", got, tc.want)
			}
			if row, err := LeftOutRow(ctx, h.d); err != nil || row.FileCount != len(before)-len(tc.want) {
				t.Errorf("Left out row = %+v, %v; want %d files", row, err, len(before)-len(tc.want))
			}
			h.build(t, cfg, nil)
			if got := h.toCopy(t); !slices.Equal(got, tc.want) {
				t.Errorf("after the next plan a copy brings in %v, want %v", got, tc.want)
			}
			var planned int
			if err := h.d.SQL.Get(&planned, `SELECT count(*) FROM virtual_fs_entries`); err != nil || planned != len(tc.want) {
				t.Errorf("the next plan holds %d files (%v), want %d: what is left out shapes no folder", planned, err, len(tc.want))
			}

			// that plan has no place for them: nothing changes until one is made with them
			if replan, err := PutBack(ctx, h.d, nil, tc.leave); err != nil || !replan {
				t.Fatalf("PutBack after a plan = %v, %v; want it to need a plan", replan, err)
			}
			if got := h.toCopy(t); !slices.Equal(got, tc.want) {
				t.Errorf("a put-back that needs a plan changed what is copied: %v, want %v", got, tc.want)
			}
			if _, err := Propose(ctx, h.d, nil, &config.Configuration{Settings: config.DefaultSettings()}, nil, logger.NewNoopLogger(), nil, tc.leave...); err != nil {
				t.Fatal(err)
			}
			h.build(t, cfg, nil) // off the list for good, not only for that plan
			if got := h.toCopy(t); !slices.Equal(got, before) {
				t.Errorf("put back, a copy brings in %v, want %v", got, before)
			}
		})
	}
}

// The photos of one shot go and come back together, whichever is asked for, with
// what belongs to them: at once, after a plan, and once their files are gone.
func TestLeaveOutTakesTheWholeShot(t *testing.T) {
	ctx := context.Background()
	companions := []source{{"a/IMG_1.MOV", "video", shutter, ""}, {"a/IMG_1.AAE", "sidecar", "", ""}}
	raw, jpg, edited := source{"a/IMG_1.DNG", "raw", shutter, ""}, source{"a/IMG_1.JPG", "jpg", shutter, ""}, source{"a/IMG_E1.JPG", "edited", shutter, ""}
	for _, photos := range [][]source{{raw, jpg}, {jpg, edited}, {raw, edited}, {raw, jpg, edited}} {
		var contents []string
		for _, p := range photos {
			contents = append(contents, p.content)
		}
		slices.Sort(contents)
		for _, asked := range contents {
			for _, back := range contents {
				t.Run(strings.Join(contents, "+")+", "+asked+" out, "+back+" back", func(t *testing.T) {
					h := newHarness(t)
					// a copy of the JPG alone elsewhere is of the shot too
					for _, s := range append(slices.Concat(photos, companions), source{"b/IMG_9.JPG", photos[1].content, shutter, ""}) {
						h.addSource(t, s)
					}
					h.build(t, DefaultConfig(), nil)
					before := h.toCopy(t)
					leaveOut := func() {
						t.Helper()
						answer, err := LeaveOut(ctx, h.d, nil, []string{asked}, "why")
						slices.Sort(answer.Added)
						if err != nil || !slices.Equal(answer.Added, contents) {
							t.Fatalf("LeaveOut = %+v, %v; want %v added", answer, err, contents)
						}
						if got := h.toCopy(t); len(got) != 0 {
							t.Fatalf("a copy brings in %v, want nothing", got)
						}
					}
					leaveOut()
					if replan, err := PutBack(ctx, h.d, nil, []string{back}); err != nil || replan || !slices.Equal(h.toCopy(t), before) {
						t.Errorf("put back at once: %v, %v, a copy brings in %v; want %v", replan, err, h.toCopy(t), before)
					}

					leaveOut()
					h.build(t, DefaultConfig(), nil)
					if got := h.toCopy(t); len(got) != 0 {
						t.Fatalf("after the next plan a copy brings in %v, want nothing", got)
					}
					if _, err := Propose(ctx, h.d, nil, &config.Configuration{Settings: config.DefaultSettings()}, nil, logger.NewNoopLogger(), nil, back); err != nil {
						t.Fatal(err)
					}
					if got := h.toCopy(t); !slices.Equal(got, before) {
						t.Errorf("put back by a plan, a copy brings in %v, want %v", got, before)
					}

					leaveOut()
					if _, err := h.d.SQL.Exec(`DELETE FROM file_registry`); err != nil {
						t.Fatal(err)
					}
					var left int
					if _, err := PutBack(ctx, h.d, nil, []string{back}); err != nil {
						t.Fatal(err)
					}
					if err := h.d.SQL.Get(&left, `SELECT count(*) FROM left_out`); err != nil || left != 0 {
						t.Errorf("put back with no file recorded, %d contents are still left out (%v)", left, err)
					}
				})
			}
		}
	}
}

// Photos of one shot on the list that nothing ties yet, as an earlier version
// left them, come back together all the same, and the next plan takes in the one
// that isn't on it.
func TestLeaveOutTiesAShotListedEarlier(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		listed []string
		back   string
	}{
		{"both listed", []string{"raw", "jpg"}, "raw"},
		{"one listed, the other put back", []string{"raw"}, "jpg"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.addSource(t, source{"a/IMG_1.DNG", "raw", shutter, ""})
			h.addSource(t, source{"a/IMG_1.JPG", "jpg", shutter, ""})
			h.addSource(t, source{"a/hut.JPG", "hut", shutter, ""})
			h.build(t, DefaultConfig(), nil)
			list := func() {
				t.Helper()
				for _, content := range append(tc.listed, "hut") {
					if _, err := h.d.SQL.Exec(`INSERT INTO left_out (file_hash, label, added_at) VALUES (?, 'why', 'd')`, content); err != nil {
						t.Fatal(err)
					}
				}
			}
			list()
			if replan, err := PutBack(ctx, h.d, nil, []string{tc.back}); err != nil || replan {
				t.Fatalf("PutBack = %v, %v; want no plan needed", replan, err)
			}
			if got := h.toCopy(t); !slices.Equal(got, []string{"jpg", "raw"}) {
				t.Errorf("put back, a copy brings in %v, want both", got)
			}
			if _, err := h.d.SQL.Exec(`DELETE FROM left_out`); err != nil {
				t.Fatal(err)
			}
			list()
			h.build(t, DefaultConfig(), nil)
			if got := h.toCopy(t); len(got) != 0 {
				t.Errorf("after the next plan a copy brings in %v, want nothing", got)
			}
			var shots int
			if err := h.d.SQL.Get(&shots, `SELECT count(*) FROM left_out WHERE shot = 'jpg'`); err != nil || shots != 2 {
				t.Errorf("%d photos are tied (%v), want both", shots, err)
			}
		})
	}
}

// An undo puts back what the call left out, not a shot an earlier version left
// out in part that the call only completed.
func TestLeaveOutAnswersForItsOwnShots(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	for _, s := range []source{{"a/IMG_1.DNG", "raw", shutter, ""}, {"a/IMG_1.JPG", "jpg", shutter, ""}, {"a/IMG_2.JPG", "hut", shutter, ""}, {"a/IMG_E2.JPG", "hut edited", shutter, ""}} {
		h.addSource(t, s)
	}
	h.build(t, DefaultConfig(), nil)
	if _, err := h.d.SQL.Exec(`INSERT INTO left_out (file_hash, label, added_at) VALUES ('raw', 'why', 'd')`); err != nil {
		t.Fatal(err)
	}
	answer, err := LeaveOut(ctx, h.d, nil, []string{"hut"}, "why")
	if err != nil || !slices.Equal(answer.Added, []string{"hut", "hut edited"}) {
		t.Errorf("LeaveOut = %+v, %v; want the hut and its edited version added", answer, err)
	}
	if got := h.toCopy(t); len(got) != 0 {
		t.Errorf("a copy brings in %v, want nothing", got)
	}
	if _, err := PutBack(ctx, h.d, nil, answer.Added); err != nil {
		t.Fatal(err)
	}
	if got := h.toCopy(t); !slices.Equal(got, []string{"hut", "hut edited"}) {
		t.Errorf("undone, a copy brings in %v, want the hut and its edited version", got)
	}
}

// A copy waits for no photo that comes all the same: from another folder copied
// as is, or that the library holds.
func TestAsIsWaitsForNoPhotoOnItsWay(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	h.addSource(t, source{"walls/one.JPG", "photo", shutter, ""})
	h.addSource(t, source{"walls/again/one.JPG", "photo", shutter, ""})
	h.addSource(t, source{"trip/one.JPG", "photo", shutter, ""})
	cfg := DefaultConfig()
	cfg.SendTo = []config.FolderRule{{Source: "/src/walls", SendTo: "walls"}}
	h.build(t, cfg, nil)
	if _, err := LeaveOut(ctx, h.d, cfg.SendTo, []string{"photo"}, "why"); err != nil {
		t.Fatal(err)
	}
	if waits, err := AsIsWaits(ctx, h.d); err != nil || waits {
		t.Errorf("AsIsWaits with one of two planned = %v, %v; want no wait", waits, err)
	}
	// what is worked out next names files still to copy only
	if _, err := h.d.SQL.Exec(`UPDATE file_registry SET placed = 1 WHERE id = (SELECT file_id FROM virtual_fs_entries);
		DELETE FROM left_out_as_is WHERE file_id IN (SELECT id FROM file_registry WHERE placed = 1)`); err != nil {
		t.Fatal(err)
	}
	if waits, err := AsIsWaits(ctx, h.d); err != nil || waits {
		t.Errorf("AsIsWaits with it in the library = %v, %v; want no wait", waits, err)
	}
	if _, err := h.d.SQL.Exec(`UPDATE file_registry SET placed = 0; DELETE FROM virtual_fs_entries`); err != nil {
		t.Fatal(err)
	}
	if waits, err := AsIsWaits(ctx, h.d); err != nil || !waits {
		t.Errorf("AsIsWaits with none planned = %v, %v; want a wait", waits, err)
	}
}

// Photos that only share a name are no shot, and neither the library's copy of
// one nor one copied as is takes another out.
func TestLeaveOutTakesNoOtherShot(t *testing.T) {
	raw := source{"a/IMG_1.DNG", "raw", shutter, ""}
	for _, tc := range []struct {
		name string
		jpg  source
		set  string // done to the files before the plan
	}{
		{"taken two seconds later", source{"a/IMG_1.JPG", "jpg", "2024:06:03 10:00:02", ""}, ""},
		{"its time unknown, its file's the same", source{"a/IMG_1.JPG", "jpg", "", ""}, `UPDATE file_registry SET file_modified_at = '2024-06-03T10:00:00.000000000' WHERE file_name = 'IMG_1.JPG'`},
		{"by another camera", source{"a/IMG_1.JPG", "jpg", shutter, ""}, `UPDATE file_metadata SET exif_model = 'Pixel' WHERE file_hash = 'jpg'`},
		{"its camera unknown", source{"a/IMG_1.JPG", "jpg", shutter, ""}, `UPDATE file_metadata SET exif_model = NULL, exif_make = NULL WHERE file_hash = 'jpg'`},
		{"in another folder", source{"b/IMG_1.JPG", "jpg", shutter, ""}, ""},
		{"of another name", source{"a/IMG_2.JPG", "jpg", shutter, ""}, ""},
		{"the RAW in the library", source{"a/IMG_1.JPG", "jpg", shutter, ""}, `INSERT INTO file_registry (id, file_dir, file_name, file_size, file_modified_at, file_extension, media_type, discovered_at, last_seen_at, placed)
			SELECT 900, '2024', file_name, file_size, file_modified_at, file_extension, media_type, 'd', 's', 1 FROM file_registry WHERE file_name = 'IMG_1.DNG';
			INSERT INTO file_metadata (file_id, file_hash, file_sha256) SELECT 900, file_hash, file_sha256 FROM file_metadata WHERE file_hash = 'raw'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := newHarness(t)
			h.addSource(t, raw)
			h.addSource(t, tc.jpg)
			if tc.set != "" {
				if _, err := h.d.SQL.Exec(tc.set); err != nil {
					t.Fatal(err)
				}
			}
			h.build(t, DefaultConfig(), nil)
			answer, err := LeaveOut(ctx, h.d, nil, []string{"raw"}, "why")
			if err != nil || !slices.Equal(answer.Added, []string{"raw"}) {
				t.Errorf("LeaveOut = %+v, %v; want the RAW alone", answer, err)
			}
			h.build(t, DefaultConfig(), nil)
			if got := h.toCopy(t); !slices.Equal(got, []string{"jpg"}) {
				t.Errorf("a copy brings in %v, want the JPG", got)
			}
		})
	}
}

// A photo of a shot left out is left out when a later scan finds it, and says
// the same reason.
func TestLeaveOutTakesTheRestOfAShotFoundLater(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	h.addSource(t, source{"a/IMG_1.JPG", "jpg", shutter, ""})
	h.build(t, DefaultConfig(), nil)
	if _, err := LeaveOut(ctx, h.d, nil, []string{"jpg"}, "Blurry"); err != nil {
		t.Fatal(err)
	}
	h.addSource(t, source{"a/IMG_1.DNG", "raw", shutter, ""})
	h.build(t, DefaultConfig(), nil)
	// the first is gone from its folder by then, and still of the shot
	if _, err := h.d.SQL.Exec(`DELETE FROM file_registry WHERE file_name = 'IMG_1.JPG'`); err != nil {
		t.Fatal(err)
	}
	h.addSource(t, source{"a/IMG_E1.JPG", "edited", shutter, ""})
	h.build(t, DefaultConfig(), nil)
	if got := h.toCopy(t); len(got) != 0 {
		t.Errorf("a copy brings in %v, want nothing", got)
	}
	var blurry int
	if err := h.d.SQL.Get(&blurry, `SELECT count(*) FROM left_out WHERE label = 'Blurry'`); err != nil || blurry != 3 {
		t.Errorf("%d photos are left out as blurry (%v), want 3", blurry, err)
	}
	if replan, err := PutBack(ctx, h.d, nil, []string{"edited"}); err != nil || !replan {
		t.Fatalf("PutBack = %v, %v; want it to need a plan", replan, err)
	}
	if _, err := Propose(ctx, h.d, nil, &config.Configuration{Settings: config.DefaultSettings()}, nil, logger.NewNoopLogger(), nil, "edited"); err != nil {
		t.Fatal(err)
	}
	if got := h.toCopy(t); !slices.Equal(got, []string{"edited", "raw"}) {
		t.Errorf("put back, a copy brings in %v, want both still there", got)
	}
	if err := h.d.SQL.Get(&blurry, `SELECT count(*) FROM left_out`); err != nil || blurry != 0 {
		t.Errorf("put back, %d contents are still left out (%v)", blurry, err)
	}
}

// A folder copied as is is copied whole, whatever is left out: the photo and
// what goes with it, and before a duplicate of it anywhere else.
func TestLeaveOutLeavesFoldersCopiedAsIsWhole(t *testing.T) {
	rules := []config.FolderRule{{Source: "/src/asis", SendTo: "asis"}, {Source: "/src/asis/junk"}}
	cfg := DefaultConfig()
	cfg.SendTo, cfg.Ignored = rules[:1], []string{"/src/asis/junk"}
	for _, tc := range []struct {
		name        string
		files       []source
		added, asIs []string
		want        []string // where a copy puts what
		row         int
	}{
		{
			"the photo and what goes with it",
			[]source{{"asis/IMG_1.HEIC", "photo", shutter, ""}, {"asis/IMG_1.MOV", "video", shutter, ""}, {"asis/IMG_1.AAE", "sidecar", "", ""}},
			nil,
			[]string{"photo"},
			[]string{"asis/IMG_1.AAE", "asis/IMG_1.HEIC", "asis/IMG_1.MOV"},
			0,
		},
		{
			"a better named duplicate elsewhere",
			[]source{{"asis/IMG_1.JPG", "photo", shutter, ""}, {"Goa trip/sunset.JPG", "photo", shutter, ""}},
			[]string{"photo"},
			[]string{"photo"},
			[]string{"asis/IMG_1.JPG"},
			0,
		},
		{
			"the video of a duplicate elsewhere",
			[]source{{"asis/IMG_1.JPG", "photo", shutter, ""}, {"a/IMG_1.JPG", "photo", shutter, ""}, {"a/IMG_1.MOV", "video", shutter, ""}},
			[]string{"photo"},
			[]string{"photo"},
			[]string{"2024/06_June/03/IMG_1.MOV", "asis/IMG_1.JPG"},
			0,
		},
		{
			"what goes with a photo left out elsewhere",
			[]source{
				{"asis/IMG_1.MOV", "video", shutter, ""},
				{"asis/IMG_1.AAE", "sidecar", "", ""},
				{"a/IMG_1.JPG", "photo", shutter, ""},
				{"a/IMG_1.MOV", "video", shutter, ""},
				{"a/IMG_1.AAE", "sidecar", "", ""},
			},
			[]string{"photo"},
			nil,
			[]string{"asis/IMG_1.AAE", "asis/IMG_1.MOV"},
			1,
		},
		{
			"the RAW of a JPG left out elsewhere",
			[]source{{"asis/IMG_1.DNG", "raw", shutter, ""}, {"a/IMG_1.DNG", "raw", shutter, ""}, {"a/IMG_1.JPG", "photo", shutter, ""}},
			[]string{"photo", "raw"},
			[]string{"raw"},
			[]string{"asis/IMG_1.DNG"},
			1,
		},
		{
			"a shot in it",
			[]source{{"asis/IMG_1.DNG", "raw", shutter, ""}, {"asis/IMG_1.JPG", "photo", shutter, ""}, {"b/IMG_9.JPG", "photo", shutter, ""}},
			[]string{"photo"},
			[]string{"photo"},
			[]string{"asis/IMG_1.DNG", "asis/IMG_1.JPG"},
			0,
		},
		{
			"not an ignored folder in it",
			[]source{{"asis/junk/IMG_1.JPG", "photo", shutter, ""}, {"a/IMG_1.JPG", "photo", shutter, ""}},
			[]string{"photo"},
			nil, nil, 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := newHarness(t)
			for _, s := range tc.files {
				h.addSource(t, s)
			}
			planned := cfg
			planned.Ignored = nil // the folder is ignored since: a plan forgets its files
			h.build(t, planned, nil)
			check := func(when string) {
				t.Helper()
				var got []string
				if err := h.d.SQL.Select(&got, `SELECT target_path FROM virtual_fs_entries WHERE NOT `+db.LeftOut("file_id")+` ORDER BY target_path`); err != nil {
					t.Fatal(err)
				}
				for i := range got {
					got[i] = strings.Replace(got[i], "/Videos/", "/", 1)
				}
				if !slices.Equal(got, tc.want) {
					t.Errorf("%s a copy brings in %v, want %v", when, got, tc.want)
				}
				if row, err := LeftOutRow(ctx, h.d); err != nil || row.FileCount != tc.row {
					t.Errorf("%s the Left out row = %+v, %v; want %d files", when, row, err, tc.row)
				}
			}
			answer, err := LeaveOut(ctx, h.d, rules, []string{"photo"}, "why")
			if err != nil || !slices.Equal(answer.Added, tc.added) || !slices.Equal(answer.AsIs, tc.asIs) || len(answer.Unknown) != 0 {
				t.Errorf("LeaveOut = %+v, %v; want %v added, %v as is", answer, err, tc.added, tc.asIs)
			}
			check("at once")
			h.build(t, cfg, nil)
			check("after the next plan")
		})
	}
}

// A photo in the library is told to be of the same capture by its name, time and
// device, and keeps the capture's video and sidecar from going with a photo left
// out; any other photo there doesn't.
func TestLeaveOutLooksForTheCaptureInTheLibrary(t *testing.T) {
	const otherDay = "2020:01:09 10:00:00"
	for _, tc := range []struct {
		name          string
		copied        string // its name in the library
		content       string
		taken         string
		device, video string // models of the copied photo and of the video
		want          []string
		ids           [2]string // of the copied photo and of the video
	}{
		{"same capture", "IMG_1.JPG", "kept", shutter, "", "", []string{"sidecar", "video"}, [2]string{}},
		{"under a number of the copy's", "IMG_1_2.jpg", "kept", shutter, "", "", []string{"sidecar", "video"}, [2]string{}},
		{"with no time of its own", "IMG_1.JPG", "kept", "", "", "", []string{"sidecar", "video"}, [2]string{}},
		{"the photo left out itself, under another name", "beach.JPG", "edited", shutter, "", "", []string{"sidecar", "video"}, [2]string{}},
		{"a counter used again", "IMG_1.JPG", "kept", otherDay, "", "", nil, [2]string{}},
		{"the next shot", "IMG_2.JPG", "kept", shutter, "", "", nil, [2]string{}},
		{"another camera's", "IMG_1.JPG", "kept", shutter, "Pixel", "", []string{"video"}, [2]string{}},
		{"another camera's, the video not", "IMG_1.JPG", "kept", shutter, "Pixel", "iPhone", nil, [2]string{}},
		{"the video's own by its id", "beach.JPG", "kept", otherDay, "", "", []string{"video"}, [2]string{"X", "X"}},
		{"another Live Photo by its id", "IMG_1.JPG", "kept", shutter, "Pixel", "", nil, [2]string{"Y", "X"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := newHarness(t)
			for _, s := range []source{
				{"a/IMG_E1.JPG", "edited", shutter, ""},
				{"a/IMG_1.MOV", "video", shutter, ""},
				{"a/IMG_1.AAE", "sidecar", "", ""},
				{"b/" + tc.copied, tc.content, tc.taken, ""},
			} {
				h.addSource(t, s)
			}
			for _, set := range [][2]string{{"IMG_E1.JPG", "iPhone"}, {"IMG_1.MOV", tc.video}, {tc.copied, tc.device}} {
				if _, err := h.d.SQL.Exec(`UPDATE file_metadata SET exif_make = NULL, exif_model = NULLIF(?, '')
					WHERE file_id = (SELECT id FROM file_registry WHERE file_name = ?)`, set[1], set[0]); err != nil {
					t.Fatal(err)
				}
			}
			h.giveIDs(t, map[string]string{tc.content: tc.ids[0], "video": tc.ids[1]})
			if _, err := h.d.SQL.Exec(`UPDATE file_registry SET placed = 1, file_dir = '2024' WHERE file_name = ?`, tc.copied); err != nil {
				t.Fatal(err)
			}
			if _, err := LeaveOut(ctx, h.d, nil, []string{"edited"}, "why"); err != nil {
				t.Fatal(err)
			}
			h.build(t, DefaultConfig(), nil)
			if got := h.toCopy(t); !slices.Equal(got, tc.want) {
				t.Errorf("a copy brings in %v, want %v", got, tc.want)
			}
		})
	}
}

// A video or sidecar found alone, too, stays while it is a copied photo's, though
// the plan would have it go with the photo left out.
func TestLeaveOutKeepsWhatIsAloneOfACopiedPhoto(t *testing.T) {
	for _, tc := range []struct {
		name          string
		copied        string
		listed, found []source // before and after the photo is left out
		want          string
	}{
		{
			"a sidecar", "IMG_1.JPG",
			[]source{{"b/IMG_1.HEIC", "photo", "2020:01:09 10:00:00", ""}, {"trip/IMG_1.AAE", "sidecar", "", ""}},
			[]source{{"a/IMG_1.HEIC", "photo", "2020:01:09 10:00:00", ""}, {"a/IMG_1.AAE", "sidecar", "", ""}},
			"sidecar",
		},
		{
			"a video", "beach.JPG",
			[]source{{"a/IMG_1.HEIC", "photo", shutter, ""}, {"a/IMG_1.MOV", "video", shutter, ""}, {"trip/beach.MOV", "video", shutter, ""}},
			nil, "video",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.addSource(t, source{"old/" + tc.copied, "copied", shutter, ""})
			h.build(t, DefaultConfig(), nil)
			if _, err := h.d.SQL.Exec(`UPDATE file_registry SET placed = 1, file_dir = '2024/06_June/03'`); err != nil {
				t.Fatal(err)
			}
			for _, s := range tc.listed {
				h.addSource(t, s)
			}
			h.giveIDs(t, map[string]string{"photo": "X", "video": "X"})
			h.build(t, DefaultConfig(), nil)
			if _, err := LeaveOut(context.Background(), h.d, nil, []string{"photo"}, "why"); err != nil {
				t.Fatal(err)
			}
			h.build(t, DefaultConfig(), nil)
			for _, s := range tc.found {
				h.addSource(t, s)
			}
			for range 2 {
				h.build(t, DefaultConfig(), nil)
				if got := h.toCopy(t); !slices.Equal(got, []string{"copied", tc.want}) {
					t.Errorf("the plan shows %v, want what is copied and the %s", got, tc.want)
				}
			}
		})
	}
}

// A photo left out takes its sidecar though the library holds another photo of
// that name, a counter used again: the plan never put the two together.
func TestLeaveOutTakesTheSidecarBesideAUsedCounter(t *testing.T) {
	const later = "2024:06:03 18:00:00" // the same folder, another capture
	for _, tc := range []struct {
		name  string
		files []source
	}{
		{"planned beside the copied one", []source{{"a/IMG_1.HEIC", "photo", later, ""}, {"a/IMG_1.AAE", "sidecar", "", ""}}},
		{"its photo planned from another folder", []source{
			{"DCIM/beach.HEIC", "photo", later, ""}, {"a/IMG_1.HEIC", "photo", later, ""}, {"a/IMG_1.AAE", "sidecar", "", ""},
		}},
		{"its photo planned from another folder under its name", []source{
			{"trip/IMG_1.HEIC", "photo", later, ""}, {"DCIM/IMG_1.HEIC", "photo", later, ""}, {"DCIM/IMG_1.AAE", "sidecar", "", ""},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := newHarness(t)
			h.addSource(t, source{"old/IMG_1.JPG", "copied", shutter, ""})
			h.build(t, DefaultConfig(), nil)
			if _, err := h.d.SQL.Exec(`UPDATE file_registry SET placed = 1, file_dir = '2024/06_June/03'`); err != nil {
				t.Fatal(err)
			}
			for _, s := range tc.files {
				h.addSource(t, s)
			}
			h.build(t, DefaultConfig(), nil)
			if _, err := LeaveOut(ctx, h.d, nil, []string{"photo"}, "why"); err != nil {
				t.Fatal(err)
			}
			if got := h.toCopy(t); !slices.Equal(got, []string{"copied"}) {
				t.Errorf("the plan shows %v, want only what is copied", got)
			}
		})
	}
}

// A sidecar found before its photo, and so planned on its own, goes with the
// photo once that turns up with a content left out earlier.
func TestLeaveOutTakesASidecarFoundFirst(t *testing.T) {
	h := newHarness(t)
	h.addSource(t, source{"b/beach.JPG", "photo", shutter, ""})
	h.addSource(t, source{"a/IMG_1.AAE", "sidecar", "", ""})
	if _, err := LeaveOut(context.Background(), h.d, nil, []string{"photo"}, "why"); err != nil {
		t.Fatal(err)
	}
	h.build(t, DefaultConfig(), nil)
	if got := h.toCopy(t); !slices.Equal(got, []string{"sidecar"}) {
		t.Fatalf("on its own, a copy brings in %v, want the sidecar", got)
	}
	h.addSource(t, source{"a/IMG_1.JPG", "photo", shutter, ""})
	h.build(t, DefaultConfig(), nil)
	if got := h.toCopy(t); len(got) != 0 {
		t.Errorf("beside its photo, a copy brings in %v, want nothing", got)
	}
}

// A sidecar whose content a photo that stays also has is planned beside that
// photo, not on its own where the photo left out was.
func TestLeaveOutPlansTheSidecarOfThePhotoThatStays(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	for _, s := range []source{
		{"a/IMG_1.JPG", "photo", shutter, ""},
		{"a/IMG_1.AAE", "same edit", "", ""},
		{"b/IMG_2.JPG", "stays", shutter, ""},
		{"b/IMG_2.AAE", "same edit", "", ""},
	} {
		h.addSource(t, s)
	}
	if _, err := LeaveOut(ctx, h.d, nil, []string{"photo"}, "why"); err != nil {
		t.Fatal(err)
	}
	var targets []string
	for _, r := range h.build(t, DefaultConfig(), nil) {
		targets = append(targets, r.TargetPath)
	}
	slices.Sort(targets)
	if want := []string{"2024/06_June/03/IMG_2.AAE", "2024/06_June/03/IMG_2.JPG"}; !slices.Equal(targets, want) {
		t.Errorf("planned %v, want %v", targets, want)
	}
}

// A plan that fails to put files back leaves them left out: half done, they
// would be in no plan and on no list.
func TestPutBackIsOneStepWithItsPlan(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	h.addSource(t, source{"a/IMG_1.JPG", "photo", shutter, ""})
	if _, err := LeaveOut(ctx, h.d, nil, []string{"photo"}, "why"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.d.SQL.Exec(`CREATE TRIGGER fail_plan BEFORE INSERT ON virtual_fs_entries
		BEGIN SELECT RAISE(ABORT, 'disk gone'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := Propose(ctx, h.d, nil, &config.Configuration{Settings: config.DefaultSettings()}, nil, logger.NewNoopLogger(), nil, "photo"); err == nil {
		t.Fatal("the plan was written")
	}
	if row, err := LeftOutRow(ctx, h.d); err != nil || row.FileCount != 1 {
		t.Errorf("Left out row = %+v, %v; want the photo still in it", row, err)
	}
}

// Cut short at any file, what goes with a photo is an error, never a guess:
// files not reached have no time, and strangers of one name would follow it.
func TestLeaveOutCancelledIsNoAnswer(t *testing.T) {
	h := newHarness(t)
	h.addSource(t, source{"a/IMG_1.JPG", "photo", shutter, ""})
	h.addSource(t, source{"a/IMG_1.MOV", "stranger", "2024:09:09 10:00:00", ""})
	if _, err := LeaveOut(context.Background(), h.d, nil, []string{"photo"}, "why"); err != nil {
		t.Fatal(err)
	}
	for n := range 2 {
		calls := n
		if left, err := workOutLeftOut(cancelledAfter{context.Background(), &calls}, h.d.SQL, nil, nil); !errors.Is(err, context.Canceled) {
			t.Errorf("cancelled at file %d: %+v, %v; want it refused", n, left, err)
		}
	}
	if left, err := workOutLeftOut(context.Background(), h.d.SQL, nil, nil); err != nil || len(left.companions) != 0 {
		t.Errorf("uncancelled: %+v, %v; want no companion", left, err)
	}
}

// Folder rules and the companions they decide are saved together or not at all.
func TestSaveFolderRulesIsOneStepWithTheCompanions(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	for _, s := range []source{{"a/IMG_1.JPG", "photo", shutter, ""}, {"a/IMG_1.MOV", "video", shutter, ""}, {"c/IMG_1.MOV", "video", shutter, ""}, {"junk/holiday.MOV", "video", shutter, ""}} {
		h.addSource(t, s)
	}
	if _, err := LeaveOut(ctx, h.d, nil, []string{"photo"}, "why"); err != nil {
		t.Fatal(err)
	}
	before := config.DefaultSettings()
	after := before
	after.FolderRules = []config.FolderRule{{Source: "/src/junk"}}
	saved := func() (rules, companions int) {
		t.Helper()
		if err := h.d.SQL.QueryRow(`SELECT (SELECT count(*) FROM library_settings), (SELECT count(*) FROM left_out_companions)`).Scan(&rules, &companions); err != nil {
			t.Fatal(err)
		}
		return rules, companions
	}
	for _, table := range []string{"library_settings", "left_out_companions"} {
		if _, err := h.d.SQL.Exec(`CREATE TRIGGER fail_save BEFORE INSERT ON ` + table + ` BEGIN SELECT RAISE(ABORT, 'disk gone'); END`); err != nil {
			t.Fatal(err)
		}
		if _, err := SaveFolderRules(ctx, h.d, before, after, func() []config.FolderRule { return after.FolderRules }); err == nil {
			t.Fatalf("saved without %s", table)
		}
		if rules, companions := saved(); rules != 0 || companions != 0 {
			t.Errorf("%s failed, yet %d settings and %d companions are saved", table, rules, companions)
		}
		if _, err := h.d.SQL.Exec(`DROP TRIGGER fail_save`); err != nil {
			t.Fatal(err)
		}
	}
	if changed, err := SaveFolderRules(ctx, h.d, before, after, func() []config.FolderRule { return after.FolderRules }); err != nil || !changed {
		t.Fatalf("SaveFolderRules = %v, %v; want the companions changed", changed, err)
	}
	if rules, companions := saved(); rules != 1 || companions != 2 {
		t.Errorf("%d settings and %d companions are saved, want one and both copies of the video", rules, companions)
	}
}

// Review edits outlive hiding files, left out or in a folder ignored since, those
// on a folder it empties too, and are all there when the files are back.
func TestHidingFilesKeepsEdits(t *testing.T) {
	for name, hide := range map[string]func(*testing.T, *harness, ...string){
		"left out": func(t *testing.T, h *harness, files ...string) {
			t.Helper()
			if replan, err := PutBack(context.Background(), h.d, nil, []string{"one", "two", "three"}); err != nil || replan {
				t.Fatalf("PutBack = %v, %v; want them back at once", replan, err)
			}
			if _, err := LeaveOut(context.Background(), h.d, nil, files, "why"); err != nil {
				t.Fatal(err)
			}
		},
		"ignored": func(t *testing.T, h *harness, files ...string) {
			t.Helper()
			var settings config.Settings
			for _, f := range files {
				settings.FolderRules = append(settings.FolderRules, config.FolderRule{Source: "/src/" + f})
			}
			if err := config.SaveSettings(context.Background(), h.d, settings); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) { hiddenFilesKeepEdits(t, hide) })
	}
}

// hiddenFilesKeepEdits runs with hide, which hides these files and no others.
func hiddenFilesKeepEdits(t *testing.T, hide func(*testing.T, *harness, ...string)) {
	ctx := context.Background()
	h := newHarness(t)
	h.addSource(t, source{"one/one.JPG", "one", "2024:06:03 10:00:00", ""})
	h.addSource(t, source{"two/two.JPG", "two", "2024:06:10 10:00:00", ""})
	h.addSource(t, source{"three/three.JPG", "three", "2024:06:20 10:00:00", ""})
	h.build(t, DefaultConfig(), nil)
	dir := t.TempDir()
	reopen := func() *Draft {
		t.Helper()
		tree, err := BuildTree(ctx, h.d)
		if err != nil {
			t.Fatal(err)
		}
		d, err := OpenDraft(dir, tree)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	days := folderIDs(t, h.d)
	third, tenth, twentieth := days["2024/06_June/03"], days["2024/06_June/10"], days["2024/06_June/20"]
	d := reopen()
	for _, e := range []Edit{
		{Op: OpMerge, Nodes: []int64{third, tenth}},
		{Op: OpRename, Node: third, To: "Lake"},
		{Op: OpRename, Node: twentieth, To: "Hills"},
	} {
		if _, err := d.Apply(e); err != nil {
			t.Fatal(err)
		}
	}
	edited := d.Tree()

	// "one" is all of the folder the merge is named by, "three" all of Hills
	hide(t, h, "one", "three")
	d = reopen()
	if len(d.Edits()) != 3 {
		t.Fatalf("edits after hiding files = %d, want 3", len(d.Edits()))
	}
	month := Shown(d.Tree())[0].Children[0]
	if month.FileCount != 1 || len(month.Children) != 1 || month.Children[0].Name != "Lake" || month.Children[0].FileCount != 1 {
		t.Errorf("the month shows %+v, want Lake alone with one file", month)
	}
	if files, err := NodeFiles(ctx, h.d, month); err != nil || len(files) != 1 {
		t.Errorf("the month's files = %v, %v; want the one not hidden", files, err)
	}

	// back before any new plan: at once, where the edits have them
	hide(t, h)
	if got := reopen().Tree(); !reflect.DeepEqual(got, edited) {
		t.Errorf("tree once they are back:\n got %+v\nwant %+v", got, edited)
	}

	// a copy applies edits made on folders whose files are all hidden
	hide(t, h, "three")
	if err := ApplyDraft(ctx, h.d, dir); err != nil {
		t.Fatal(err)
	}
	hide(t, h)
	if files, err := FilesUnder(ctx, twentieth, h.d); err != nil || len(files) != 1 {
		t.Errorf("files of Hills once back = %v, %v; want one", files, err)
	}
	var target string
	if err := h.d.SQL.Get(&target, `SELECT target_path FROM virtual_fs_entries WHERE source_path LIKE '%three.JPG'`); err != nil || target != "2024/06_June/Hills/three.JPG" {
		t.Errorf("the hidden file goes to %q, %v; want it moved with its folder", target, err)
	}
	if ids := folderIDs(t, h.d); ids["2024/06_June/Hills"] != twentieth || ids["2024/06_June/Lake"] != third {
		t.Errorf("folders after the edits were applied = %v, want Lake and Hills", ids)
	}
}

// The Left out row is no folder: every kind of edit on it is refused and
// changes nothing.
func TestLeftOutRowTakesNoEdit(t *testing.T) {
	d, err := OpenDraft(t.TempDir(), draftTree())
	if err != nil {
		t.Fatal(err)
	}
	folder := d.Tree()[0].Children[0].Children[0].ID
	for _, e := range []Edit{
		{Op: OpRename, Node: LeftOutID, To: "Trip"},
		{Op: OpMerge, Nodes: []int64{folder, LeftOutID}},
		{Op: OpDelete, Nodes: []int64{LeftOutID}},
		{Op: OpFlatten, Nodes: []int64{LeftOutID}},
	} {
		if _, err := d.Apply(e); !errors.Is(err, ErrLeftOutRow) || len(d.Edits()) != 0 {
			t.Errorf("%s = %v with %d edits kept, want ErrLeftOutRow and none", e.Op, err, len(d.Edits()))
		}
	}
}

// Folder rules saved since the plan don't hold a copy back over files it
// leaves out anyway.
func TestRulesWaitLooksPastFilesLeftOut(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	h.addSource(t, source{"walls/IMG_1.JPG", "wall", shutter, ""})
	h.addSource(t, source{"junk/IMG_2.JPG", "twin", shutter, ""})
	h.addSource(t, source{"photos (1)/x/IMG_2.JPG", "twin", shutter, ""})
	planned := config.Settings{FolderRules: []config.FolderRule{{Source: "/src/walls", SendTo: "walls"}}}
	cfg := DefaultConfig()
	cfg.SendTo = planned.FolderRules
	h.build(t, cfg, nil)
	now := config.Settings{FolderRules: []config.FolderRule{{Source: "/src/junk"}}}
	if waits, err := RulesWait(ctx, h.d, planned, now); err != nil || !waits {
		t.Fatalf("RulesWait = %v, %v; want the rules to wait", waits, err)
	}
	// left out once the rules are saved: the planned twin is in an ignored folder
	if _, err := LeaveOut(ctx, h.d, now.FolderRules, []string{"wall", "twin"}, "why"); err != nil {
		t.Fatal(err)
	}
	if waits, err := RulesWait(ctx, h.d, planned, now); err != nil || waits {
		t.Errorf("RulesWait with those files left out = %v, %v; want a copy free to go", waits, err)
	}
}

// A rule copying a folder as is waits for a scan while a file in it has no place
// in the plan: its duplicate elsewhere was taken, by a plan without the rule.
func TestRulesWaitForAFolderToBeWhole(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	h.addSource(t, source{"walls/IMG_1.JPG", "twin", shutter, ""})
	h.addSource(t, source{"Goa trip/sunset.JPG", "twin", shutter, ""})
	h.build(t, DefaultConfig(), nil)
	now := config.Settings{FolderRules: []config.FolderRule{{Source: "/src/walls", SendTo: "walls"}}}
	if waits, err := RulesWait(ctx, h.d, config.Settings{}, now); err != nil || !waits {
		t.Errorf("RulesWait = %v, %v; want the rules to wait", waits, err)
	}
	cfg := DefaultConfig()
	cfg.SendTo = now.FolderRules
	for _, r := range h.build(t, cfg, nil) {
		if r.TargetPath != "walls/IMG_1.JPG" {
			t.Errorf("planned at %s, want walls/IMG_1.JPG", r.TargetPath)
		}
	}
	// a second rule for a folder of duplicates only: one of them is in a folder copied as is
	now.FolderRules = append(now.FolderRules, config.FolderRule{Source: "/src/Goa trip", SendTo: "Goa-trip"})
	if waits, err := RulesWait(ctx, h.d, config.Settings{FolderRules: now.FolderRules[:1]}, now); err != nil || waits {
		t.Errorf("RulesWait with the content planned as is already = %v, %v; want a copy free to go", waits, err)
	}
	if _, err := h.d.SQL.Exec(`UPDATE file_registry SET placed = 1 WHERE file_name = 'IMG_1.JPG'`); err != nil {
		t.Fatal(err)
	}
	if waits, err := RulesWait(ctx, h.d, config.Settings{}, config.Settings{FolderRules: now.FolderRules[1:]}); err != nil || waits {
		t.Errorf("RulesWait with the content in the library = %v, %v; want a copy free to go", waits, err)
	}
}
