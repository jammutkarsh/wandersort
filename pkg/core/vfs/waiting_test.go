package vfs

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/db/dbtest"
)

// An ignored folder is itself and what is inside it, whatever its name holds,
// and no other folder whose name begins, reads or sorts like it.
func TestWaitingMatchesTheIgnoredFolderAlone(t *testing.T) {
	d := dbtest.New(t)
	for i, dir := range []string{
		"/src/100%_Junk (1)", "/src/100%_Junk (1)/deeper", // ignored
		"/src/100%_Junk (1)-not", "/src/100%_Junk (1) too", "/src/100%_junk (1)", "/src/100 xJunk (1)", "/src",
	} {
		dbtest.SeedFile(t, d, int64(i+1), dir, "a.jpg", 1)
	}
	for source, want := range map[string][]int64{
		"/src/100%_Junk (1)": {3, 4, 5, 6, 7},
		"/":                  nil,
		"":                   {1, 2, 3, 4, 5, 6, 7}, // no rule
	} {
		var settings config.Settings
		if source != "" {
			settings.FolderRules = []config.FolderRule{{Source: source}, {Source: "/src", SendTo: "src"}}
		}
		waits, args := WaitingUnder(settings).Files("fr")
		var got []int64
		if err := d.SQL.Select(&got, `SELECT fr.id FROM file_registry fr WHERE `+waits+` ORDER BY fr.id`, args...); err != nil || !slices.Equal(got, want) {
			t.Errorf("ignoring %q leaves %v waiting, %v; want %v", source, got, err, want)
		}
	}
}

// A Live Photo whose photo was taken from another folder than its video (a
// duplicate) is no pair once one of the two is ignored: what is left of it is an
// item of its own, and the one the review shows.
func TestLivePairsWithAFileInAnIgnoredFolder(t *testing.T) {
	for ignored, want := range map[string]struct {
		pairs map[string]string
		shown string
	}{
		"":  {map[string]string{"photo": "video"}, ""},
		"a": {nil, "IMG_1.MOV"},
		"b": {nil, "IMG_1.HEIC"},
	} {
		h := newHarness(t)
		h.addSource(t, source{"a/IMG_1.HEIC", "photo", shutter, ""})
		h.addSource(t, source{"b/IMG_1.HEIC", "photo", shutter, ""})
		h.addSource(t, source{"b/IMG_1.MOV", "video", shutter, ""})
		h.build(t, DefaultConfig(), nil)
		if ignored != "" {
			if err := config.SaveSettings(context.Background(), h.d, config.Settings{FolderRules: []config.FolderRule{{Source: "/src/" + ignored}}}); err != nil {
				t.Fatal(err)
			}
		}
		pairs, err := plannedPairs(context.Background(), h.d)
		if got := h.contents(t, pairs, err); !maps.Equal(got, want.pairs) {
			t.Errorf("ignoring %q: pairs %v, want %v", ignored, got, want.pairs)
		}
		if got := h.items(t); got != 1 {
			t.Errorf("ignoring %q: %d items, want 1", ignored, got)
		}
		tree, err := BuildTree(context.Background(), h.d)
		if err != nil {
			t.Fatal(err)
		}
		files, err := NodeFiles(context.Background(), h.d, tree[0])
		if got := names(files); err != nil || want.shown != "" && !slices.Equal(got, []string{want.shown}) {
			t.Errorf("ignoring %q: the review shows %v, %v; want %s", ignored, got, err, want.shown)
		}
	}
}
