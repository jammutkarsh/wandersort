package vfs

import "testing"

// The example is the real layout: every sample lands in it, under its year,
// and a trip gets its place folder.
func TestExampleTreePlacesEverySampleByTheLayout(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Rules = []string{RuleDate, RuleLocation}
	tree := ExampleTree(cfg, "Bhopal")

	total := 0
	for _, n := range tree {
		total += n.FileCount
	}
	if want := len(ExampleSamples("Bhopal")); total != want {
		t.Fatalf("files in the example tree = %d, want %d", total, want)
	}
	if len(tree) != 1 || tree[0].Name != "2024" || tree[0].Level != LevelYear {
		t.Fatalf("top of the example = %+v, want one 2024 year folder", tree)
	}
	if !hasFolder(tree, "Goa") {
		t.Fatalf("example tree has no Goa folder: %+v", tree)
	}
	cfg.Rules = []string{RuleDate}
	if hasFolder(ExampleTree(cfg, "Bhopal"), "Goa") {
		t.Fatal("a layout without places still made a Goa folder")
	}
}

func hasFolder(nodes []Node, name string) bool {
	for _, n := range nodes {
		if n.Name == name || hasFolder(n.Children, name) {
			return true
		}
	}
	return false
}
