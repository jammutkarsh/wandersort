package vfs

import (
	"context"
	"reflect"
	"testing"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/install/installtest"
	"github.com/jammutkarsh/wandersort/pkg/logger"
)

// Preview shows the tree Propose would make from other settings, and writes
// nothing: the plan and settings on disk stay the ones last proposed.
func TestPreviewIsTheTreeProposeWouldMakeAndWritesNothing(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	h.addFile(t, "d/IMG_0001.HEIC", "IMAGE", metaWith("2024:06:03 14:00:00", 15.5439, 73.7553, 3024, 4032))
	h.addFile(t, "d/IMG_0002.HEIC", "IMAGE", metaWith("2024:06:04 09:00:00", 15.5439, 73.7553, 3024, 4032))
	h.addFile(t, "d/IMG_0003.HEIC", "IMAGE", metaWith("2024:08:11 18:30:00", 0, 0, 4032, 3024))
	geo := installtest.Resolver(t)
	settingsFor := func(rules ...string) *config.Configuration {
		appCfg := &config.Configuration{Settings: config.DefaultSettings()}
		appCfg.Rules = rules
		return appCfg
	}
	if _, err := Propose(ctx, h.d, geo, settingsFor(RuleDate), nil, logger.NewNoopLogger()); err != nil {
		t.Fatal(err)
	}
	before, err := BuildTree(ctx, h.d)
	if err != nil {
		t.Fatal(err)
	}
	folders := folderCount(t, h.d)

	preview, err := Preview(ctx, h.d, geo, settingsFor(RuleDate, RuleLocation), nil, logger.NewNoopLogger())
	if err != nil {
		t.Fatal(err)
	}
	after, err := BuildTree(ctx, h.d)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(shape(after), shape(before)) || folderCount(t, h.d) != folders {
		t.Fatal("Preview changed the plan on disk")
	}
	saved, err := config.LoadSettings(ctx, h.d)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(saved.Rules, []string{RuleDate}) {
		t.Fatalf("settings after Preview = %v, want the ones proposed", saved.Rules)
	}

	if _, err := Propose(ctx, h.d, geo, settingsFor(RuleDate, RuleLocation), nil, logger.NewNoopLogger()); err != nil {
		t.Fatal(err)
	}
	proposed, err := BuildTree(ctx, h.d)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := shape(preview), shape(proposed); !reflect.DeepEqual(got, want) {
		t.Fatalf("Preview = %v, want the tree Propose made: %v", got, want)
	}
	if reflect.DeepEqual(shape(preview), shape(before)) {
		t.Fatal("the preview's settings should plan a different tree than the saved ones")
	}
}

// shapeNode is a folder as Preview and BuildTree agree on it: what a person sees.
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

// LibraryPhotos takes copied photos only, one per folder, newest folders first.
func TestLibraryPhotosOnePerFolderNewestFirst(t *testing.T) {
	h := newHarness(t)
	levels := []string{LevelYear, LevelMonth, RuleLocation}
	bounds := make([]Bounds, 3)
	meta := metaWith("2024:06:03 14:00:00", 0, 0, 3024, 4032)
	for _, target := range []string{
		"2023/12_December/Pune/IMG_0001.HEIC",
		"2024/08_August/Kyoto/IMG_0002.HEIC",
		"2024/08_August/Kyoto/IMG_0003.HEIC",
		"2024/06_June/Goa/IMG_0004.HEIC",
	} {
		h.placeFile(t, meta, target, levels, bounds)
	}
	h.addFile(t, "d/IMG_0009.HEIC", "IMAGE", meta) // planned, not copied
	got, err := LibraryPhotos(context.Background(), h.d, 2)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"2024/08_August/Kyoto/IMG_0003.HEIC", "2024/06_June/Goa/IMG_0004.HEIC"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LibraryPhotos = %v, want %v", got, want)
	}
}
