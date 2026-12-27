package vfs

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/db/dbtest"
)

// names is the file names of paths, in their order.
func names(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = filepath.Base(p) // native from Files, with slashes as stored
	}
	return out
}

// Files are listed as they were shot, whichever folder, device or merged folder
// they come from: a shot's files together, the original first, an undated file last.
func TestFilesAreListedByTime(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	for _, s := range []source{
		{"a-phone/IMG_1.HEIC", "one", "2024:06:03 10:00:00", ""},
		{"a-phone/IMG_1.MOV", "one's video", "2024:06:03 09:59:57", ""},
		{"a-phone/IMG_1.AAE", "one's sidecar", "", ""},
		{"a-phone/IMG_E1.HEIC", "one's edit", "2024:06:03 10:00:00", ""},
		{"a-phone/IMG_2.HEIC", "two", "2024:06:03 10:00:00", ""},
		{"a-phone/IMG_3.HEIC", "three", "2024:06:03 12:00:00", ""},
		{"b-camera/A001.JPG", "between", "2024:06:03 11:00:00", ""},
		{"b-camera/A001.DNG", "between, raw", "2024:06:03 11:00:01", ""},
		{"c-camera/Z9.JPG", "first", "2024:06:03 08:00:00", ""},
		{"c-camera/A2.JPG", "the day after", "2024:06:04 08:00:00", ""},
		{"asis/a.JPG", "no date", "", ""},
		{"asis/b.JPG", "late", "2024:06:05 09:00:00", ""},
		{"asis/c.JPG", "early", "2024:06:05 08:00:00", ""},
	} {
		h.addSource(t, s)
	}
	if _, err := h.d.SQL.Exec(`UPDATE file_registry SET file_modified_at = '' WHERE file_name = 'a.JPG'`); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.Rules, cfg.MergeSameLocationDays = []string{RuleDate}, false
	cfg.SendTo = []config.FolderRule{{Source: "/src/asis", SendTo: "asis"}}
	h.build(t, cfg, nil)
	tree, err := BuildTree(ctx, h.d)
	if err != nil {
		t.Fatal(err)
	}
	ids := folderIDs(t, h.d)
	third := []string{"Z9.JPG", "IMG_1.HEIC", "IMG_E1.HEIC", "IMG_1.MOV", "IMG_1.AAE", "IMG_2.HEIC", "A001.DNG", "A001.JPG", "IMG_3.HEIC"}
	merged, err := BuildTree(ctx, h.d)
	if err != nil {
		t.Fatal(err)
	}
	merged, _, err = applyEdit(merged, Edit{Op: OpMerge, Nodes: []int64{ids["2024/06_June/03"], ids["2024/06_June/04"]}})
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		node *Node
		want []string
	}{
		"a day":              {FindNode(tree, ids["2024/06_June/03"]), third},
		"two days merged":    {FindNode(merged, ids["2024/06_June/03"]), append(slices.Clone(third), "A2.JPG")},
		"a folder as it was": {FindNode(tree, ids["asis"]), []string{"c.JPG", "b.JPG", "a.JPG"}},
	} {
		if tc.node == nil {
			t.Fatalf("no folder for %s in %v", name, ids)
		}
		files, err := NodeFiles(ctx, h.d, *tc.node)
		if err != nil || !slices.Equal(names(files), tc.want) {
			t.Errorf("%s: %v, %v; want %v", name, names(files), err, tc.want)
		}
		if got := names(FindNode(tree, tc.node.ID).Samples); name != "two days merged" && !slices.Equal(got, tc.want[:3]) {
			t.Errorf("%s: samples %v, want its first files", name, got)
		}
	}

	if _, err := LeaveOut(ctx, h.d, cfg.SendTo, []string{"three", "first", "one"}, "Blurry"); err != nil {
		t.Fatal(err)
	}
	row, err := LeftOutRow(ctx, h.d)
	if err != nil {
		t.Fatal(err)
	}
	files, err := NodeFiles(ctx, h.d, row)
	if want := []string{"Z9.JPG", "IMG_1.HEIC", "IMG_E1.HEIC", "IMG_1.MOV", "IMG_1.AAE", "IMG_3.HEIC"}; err != nil || !slices.Equal(names(files), want) || !slices.Equal(names(row.Samples), want[:3]) {
		t.Errorf("left out: %v, samples %v, %v; want %v", names(files), names(row.Samples), err, want)
	}
}

// Two cards mounted in turn at one path, their photos of one name and moment, are
// two photos to see, never one behind the other.
func TestPhotosOfTwoCardsAreTwoItems(t *testing.T) {
	h := newHarness(t)
	h.addSource(t, source{"DCIM/IMG_1.JPG", "one", shutter, "ONE"})
	h.addSource(t, source{"DCIM/IMG_1.JPG", "two", shutter, "TWO"})
	h.build(t, DefaultConfig(), nil)
	if got := h.items(t); got != 2 {
		t.Errorf("%d items, want 2", got)
	}
	tree, err := BuildTree(context.Background(), h.d)
	if err != nil {
		t.Fatal(err)
	}
	// a path opens one file, the one of the card that is in
	if files, err := NodeFiles(context.Background(), h.d, tree[0]); err != nil || len(files) != 1 {
		t.Errorf("Files gives %v, %v; want the path once", files, err)
	}
}

// planned is the names of the files planned, in the order they are listed and copied.
func (h *harness) planned(t *testing.T) []string {
	t.Helper()
	var paths []string
	if err := h.d.SQL.Select(&paths, `SELECT source_path FROM virtual_fs_entries ORDER BY id`); err != nil {
		t.Fatal(err)
	}
	return names(paths)
}

// A file whose copy failed takes its place in time among those found since.
func TestAFileThatFailedToCopyIsListedByTime(t *testing.T) {
	h := newHarness(t)
	h.addSource(t, source{"a/evening.JPG", "evening", "2024:06:03 20:00:00", ""})
	h.addSource(t, source{"a/morning.JPG", "morning", "2024:06:03 08:00:00", ""})
	h.build(t, DefaultConfig(), nil)
	dbtest.SeedTransferError(t, h.d, 1, "the drive was full")
	h.addSource(t, source{"a/noon.JPG", "noon", "2024:06:03 12:00:00", ""})
	h.build(t, DefaultConfig(), nil)
	if got, want := h.planned(t), []string{"morning.JPG", "noon.JPG", "evening.JPG"}; !slices.Equal(got, want) {
		t.Errorf("planned %v, want %v", got, want)
	}
}

// A Live Photo's video is listed with the photo it was paired with, also when
// another photo has its name.
func TestALiveVideoIsListedWithItsOwnPhoto(t *testing.T) {
	h := newHarness(t)
	h.addSource(t, source{"a/IMG_1.DNG", "another moment", "2024:06:03 10:00:00", ""})
	h.addSource(t, source{"a/IMG_7.JPG", "between", "2024:06:03 10:00:01", ""})
	h.addSource(t, source{"a/IMG_E1.HEIC", "edit", "2024:06:03 10:00:04", ""})
	h.addSource(t, source{"a/IMG_1.MOV", "edit's video", "2024:06:03 10:00:04", ""})
	h.build(t, DefaultConfig(), nil)
	if got, want := h.planned(t), []string{"IMG_1.DNG", "IMG_7.JPG", "IMG_E1.HEIC", "IMG_1.MOV"}; !slices.Equal(got, want) {
		t.Errorf("planned %v, want %v", got, want)
	}
}
