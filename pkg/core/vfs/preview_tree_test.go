package vfs

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/db/dbtest"
	"github.com/jammutkarsh/wandersort/pkg/install/installtest"
	"github.com/jammutkarsh/wandersort/pkg/logger"
	wspath "github.com/jammutkarsh/wandersort/pkg/path"
)

// PreviewTree shows the tree Propose would make from other settings, and
// writes nothing: the plan and settings on disk stay the ones last proposed. A
// file whose copy failed stays where it was in both.
func TestPreviewTreeIsTheTreeProposeWouldMakeAndWritesNothing(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	h.addFile(t, "d/IMG_0001.HEIC", "IMAGE", metaWith("2024:06:03 14:00:00", 15.5439, 73.7553, 3024, 4032))
	h.addFile(t, "d/IMG_0002.HEIC", "IMAGE", metaWith("2024:06:04 09:00:00", 15.5439, 73.7553, 3024, 4032))
	h.addFile(t, "d/IMG_0003.HEIC", "IMAGE", metaWith("2024:08:11 18:30:00", 0, 0, 4032, 3024))
	failed := h.addFile(t, "d/IMG_0004.HEIC", "IMAGE", metaWith("2024:09:20 11:00:00", 15.5439, 73.7553, 3024, 4032))
	geo := installtest.Resolver(t)
	settingsFor := func(rules ...string) *config.Configuration {
		appCfg := &config.Configuration{Settings: config.DefaultSettings()}
		appCfg.Rules = rules
		return appCfg
	}
	if _, err := Propose(ctx, h.d, geo, settingsFor(RuleDate), nil, logger.NewNoopLogger()); err != nil {
		t.Fatal(err)
	}
	dbtest.SeedTransferError(t, h.d, failed, "disk full")
	before, err := BuildTree(ctx, h.d)
	if err != nil {
		t.Fatal(err)
	}
	folders := folderCount(t, h.d)

	preview, err := PreviewTree(ctx, h.d, geo, settingsFor(RuleDate, RuleLocation), nil)
	if err != nil {
		t.Fatal(err)
	}
	after, err := BuildTree(ctx, h.d)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(shape(after), shape(before)) || folderCount(t, h.d) != folders {
		t.Fatal("PreviewTree changed the plan on disk")
	}
	saved, err := config.LoadSettings(ctx, h.d)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(saved.Rules, []string{RuleDate}) {
		t.Fatalf("settings after PreviewTree = %v, want the ones proposed", saved.Rules)
	}

	if _, err := Propose(ctx, h.d, geo, settingsFor(RuleDate, RuleLocation), nil, logger.NewNoopLogger()); err != nil {
		t.Fatal(err)
	}
	proposed, err := BuildTree(ctx, h.d)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := shape(preview), shape(proposed); !reflect.DeepEqual(got, want) {
		t.Fatalf("PreviewTree = %v, want the tree Propose made: %v", got, want)
	}
	if reflect.DeepEqual(shape(preview), shape(before)) {
		t.Fatal("the preview's settings should plan a different tree than the saved ones")
	}

	// a rule Propose refuses previews no folder the save would never make
	unclean := settingsFor(RuleDate)
	unclean.FolderRules = []config.FolderRule{{Source: wspath.ToSourcePath("/src/d"), SendTo: "my scans"}}
	var ruleErr *config.FolderRuleError
	if _, err := PreviewTree(ctx, h.d, geo, unclean, unclean.FolderRules); !errors.As(err, &ruleErr) {
		t.Fatalf("PreviewTree with an unclean copy-as-is folder = %v, want a FolderRuleError", err)
	}
}

// shapeNode is a folder as PreviewTree and BuildTree agree on it: what a person sees.
type shapeNode struct {
	Name, Level string
	Files       int
	Children    []shapeNode
}

func shape(nodes []Node) []shapeNode {
	out := make([]shapeNode, len(nodes))
	for i, n := range nodes {
		out[i] = shapeNode{Name: n.Name, Level: n.Level, Files: n.FileCount, Children: shape(n.Children)}
	}
	return out
}

// LibraryPhotos takes copied photos only, one per folder, newest year folders
// first, the undated top folders after them.
func TestLibraryPhotosOnePerFolderNewestFirst(t *testing.T) {
	h := newHarness(t)
	bounds := make([]Bounds, 3)
	meta := metaWith("2024:06:03 14:00:00", 0, 0, 3024, 4032)
	for _, p := range []struct {
		target string
		levels []string
	}{
		{"2023/12_December/<city>/IMG_0001.HEIC", []string{LevelYear, LevelMonth, RuleLocation}},
		{"2024/08_August/<city>/IMG_0002.HEIC", []string{LevelYear, LevelMonth, RuleLocation}},
		{"2024/08_August/<city>/IMG_0003.HEIC", []string{LevelYear, LevelMonth, RuleLocation}},
		{"2024/06_June/<town>/IMG_0004.HEIC", []string{LevelYear, LevelMonth, RuleLocation}},
		{"Unsorted/IMG_0005.HEIC", []string{LevelFallback}},
		{"Scans/IMG_0006.HEIC", []string{LevelSendTo}},
	} {
		h.placeFile(t, meta, p.target, p.levels, bounds)
	}
	h.addFile(t, "d/IMG_0009.HEIC", "IMAGE", meta) // planned, not copied
	got, err := LibraryPhotos(context.Background(), h.d, 4)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"2024/08_August/<city>/IMG_0003.HEIC",
		"2024/06_June/<town>/IMG_0004.HEIC",
		"2023/12_December/<city>/IMG_0001.HEIC",
		"Unsorted/IMG_0005.HEIC",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LibraryPhotos = %v, want %v", got, want)
	}
}
