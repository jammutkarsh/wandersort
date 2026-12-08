package vfs

import (
	"errors"
	"hash/fnv"
	"reflect"
	"testing"

	"github.com/jammutkarsh/wandersort/pkg/config"
)

// pid gives every folder path a test states a stable positive ID (a hash of
// the path), so a hand-built tree still reads as paths.
func pid(path string) int64 {
	h := fnv.New64a()
	h.Write([]byte(path))
	return int64(h.Sum64() >> 1)
}

func pids(paths ...string) []int64 {
	ids := make([]int64, len(paths))
	for i, p := range paths {
		ids[i] = pid(p)
	}
	return ids
}

// siblingTree has two true siblings ("03", "09") under the same parent
// ("June") — the shape a real merge (two date-fallback clusters that turn out
// to be the same place) actually happens on.
func siblingTree() []Node {
	return []Node{{ID: pid("2024"), Name: "2024", Children: []Node{
		{ID: pid("2024/June"), Name: "June", Children: []Node{
			{ID: pid("2024/June/03"), Name: "03", FileCount: 1},
			{ID: pid("2024/June/09"), Name: "09", FileCount: 1},
		}},
	}}}
}

// counted fills in the counts a plan's tree always has: a folder without one
// of its own holds what its subfolders hold.
func counted(nodes []Node) []Node {
	for i := range nodes {
		counted(nodes[i].Children)
		if nodes[i].FileCount == 0 {
			for _, c := range nodes[i].Children {
				nodes[i].FileCount += c.FileCount
			}
		}
	}
	return nodes
}

// crossBranchTree mirrors the real reported case: the same device's photos
// spread across three different months, each its own single-file leaf.
func crossBranchTree() []Node {
	leaf := func(id, name string) Node { return Node{ID: pid(id), Name: name, FileCount: 1} }
	return []Node{{ID: pid("2017"), Name: "2017", Children: []Node{
		{ID: pid("2017/April"), Name: "April", Children: []Node{
			{ID: pid("2017/April/20"), Name: "20", Children: []Node{
				leaf("2017/April/20/Canon EOS 700D", "Canon EOS 700D"),
			}},
		}},
		{ID: pid("2017/August"), Name: "August", Children: []Node{
			{ID: pid("2017/August/15"), Name: "15", Children: []Node{
				leaf("2017/August/15/Canon EOS 700D", "Canon EOS 700D"),
			}},
		}},
	}}}
}

// groupedTree is the reported shape: every month grouped by location and then
// by device, where the device (and location) level is the same everywhere and
// the reviewer doesn't want it.
func groupedTree() []Node {
	month := func(name string, n int) Node {
		return Node{ID: pid("2023/" + name), Name: name, FileCount: n, Children: []Node{
			{ID: pid("2023/" + name + "/Indore"), Name: "Indore", FileCount: n, Children: []Node{
				{ID: pid("2023/" + name + "/Indore/Apple iPhone 13"), Name: "Apple iPhone 13", FileCount: n},
			}},
		}}
	}
	return []Node{{ID: pid("2023"), Name: "2023", FileCount: 13, Children: []Node{
		month("April", 10), month("August", 3),
	}}}
}

func TestMergeNodesSiblingsSucceeds(t *testing.T) {
	tree := siblingTree()

	newTree, mergedID, name, ancestor, err := mergeNodes(tree, pids("2024/June/03", "2024/June/09"))
	if err != nil {
		t.Fatalf("MergeNodes: %v", err)
	}
	// both are plain unrenamed Date folders, so the merge proposes the day
	// range they span rather than keeping just the first pick's own name
	if mergedID != pid("2024/June/03") || name != "03_09" || ancestor != "June" {
		t.Fatalf("mergedID=%d name=%q ancestor=%q, want 2024/June/03, 03_09, June", mergedID, name, ancestor)
	}
	june := FindNode(newTree, pid("2024/June"))
	if june == nil || len(june.Children) != 1 {
		t.Fatalf("June children = %+v, want exactly one merged node", june)
	}
	merged := june.Children[0]
	if merged.FileCount != 2 {
		t.Errorf("merged FileCount = %d, want 2 (both leaves' files)", merged.FileCount)
	}
	if len(merged.MergedIDs) != 1 || merged.MergedIDs[0] != pid("2024/June/09") {
		t.Errorf("MergedIDs = %v, want [2024/June/09] so Confirm remaps its files too", merged.MergedIDs)
	}
}

// TestMergeNodesCombinesDayRanges covers the reported case: merging several
// already-merged day ranges under one Month must propose the day range they
// jointly span ("01_02".."24_26" -> "01_26"), not just keep the first one's
// own name.
func TestMergeNodesCombinesDayRanges(t *testing.T) {
	names := []string{"01_02", "03", "04_08", "11_16", "18_22", "23", "24_26"}
	tree := []Node{{ID: pid("2024"), Name: "2024", Children: []Node{
		{ID: pid("2024/June"), Name: "June"},
	}}}
	ids := make([]int64, len(names))
	for i, n := range names {
		id := "2024/June/" + n
		tree[0].Children[0].Children = append(tree[0].Children[0].Children, Node{ID: pid(id), Name: n, FileCount: 1})
		ids[i] = pid(id)
	}

	newTree, mergedID, name, _, err := mergeNodes(tree, ids)
	if err != nil {
		t.Fatalf("MergeNodes: %v", err)
	}
	if name != "01_26" {
		t.Errorf("name = %q, want the combined day range %q", name, "01_26")
	}
	// baked directly into the node, not left for a caller's pending-rename map
	// to surface — see the [u]-undo bug this guards against in edit.go
	if survivor := FindNode(newTree, mergedID); survivor == nil || survivor.Name != "01_26" {
		t.Errorf("survivor.Name = %+v, want the combined range written onto the node itself", survivor)
	}
}

// TestMergeNodesSkipsDayRangeOutsideDateFolders covers the guard: a
// same-depth selection that isn't day-shaped (or mixes a renamed folder in)
// must fall back to ordinary first-pick naming, not misread an unrelated
// two-digit folder name as a day.
func TestMergeNodesSkipsDayRangeOutsideDateFolders(t *testing.T) {
	tree := []Node{{ID: pid("root"), Name: "root", Children: []Node{
		{ID: pid("root/03"), Name: "03", FileCount: 1},
		{ID: pid("root/Goa"), Name: "Goa", FileCount: 1},
	}}}

	_, _, name, _, err := mergeNodes(tree, pids("root/03", "root/Goa"))
	if err != nil {
		t.Fatalf("MergeNodes: %v", err)
	}
	if name != "03" {
		t.Errorf("name = %q, want the first pick's own name %q (not day-shaped as a pair)", name, "03")
	}
}

func TestMergeNodesAcrossBranchesCollapsesToOneNode(t *testing.T) {
	tree := counted(crossBranchTree())

	newTree, _, _, _, err := mergeNodes(tree,
		pids("2017/April/20/Canon EOS 700D", "2017/August/15/Canon EOS 700D"))
	if err != nil {
		t.Fatalf("MergeNodes: %v", err)
	}

	year := FindNode(newTree, pid("2017"))
	if year == nil || len(year.Children) != 1 {
		t.Fatalf("2017 has %d children, want 1 (every emptied Month chain pruned)", len(year.Children))
	}
	canon := year.Children[0]
	if canon.Name != "Canon EOS 700D" || canon.FileCount != 2 {
		t.Errorf("merged child = %q with %d files, want Canon EOS 700D with 2", canon.Name, canon.FileCount)
	}
	for _, month := range []string{"April", "August", "April/20"} {
		if n := FindNode(newTree, pid("2017/"+month)); n != nil {
			t.Errorf("%s should have been pruned — nothing left under it", month)
		}
	}
}

func TestMergeNodesRejectsWithNoCommonAncestor(t *testing.T) {
	tree := []Node{
		{ID: pid("2017"), Name: "2017", Children: []Node{{ID: pid("2017/Camera"), Name: "Camera", FileCount: 1}}},
		{ID: pid("2018"), Name: "2018", Children: []Node{{ID: pid("2018/Camera"), Name: "Camera", FileCount: 1}}},
	}

	_, _, _, _, err := mergeNodes(tree, pids("2017/Camera", "2018/Camera"))
	if err == nil {
		t.Fatal("expected rejection for leaves with no common ancestor")
	}
}

func TestMergeNodesRejectsFewerThanTwo(t *testing.T) {
	if _, _, _, _, err := mergeNodes(siblingTree(), pids("2024/June/03")); err == nil {
		t.Fatal("expected rejection for a single ID")
	}
}

// TestMergeNodesKeepsAnchorRename covers the naming rule: a reviewer's rename
// is written straight onto the node, so the merge keeps it rather than falling
// back to the day-range name it would propose for two plain Date folders.
func TestMergeNodesKeepsAnchorRename(t *testing.T) {
	tree := siblingTree()
	FindNode(tree, pid("2024/June/03")).Name = "Renamed"

	_, _, name, _, err := mergeNodes(tree, pids("2024/June/03", "2024/June/09"))
	if err != nil {
		t.Fatalf("MergeNodes: %v", err)
	}
	if name != "Renamed" {
		t.Errorf("name = %q, want the rename on the first pick, not its own name", name)
	}
}

func TestFlattenNodesCollapsesEverythingBelow(t *testing.T) {
	tree := groupedTree()

	newTree, absorbed, names, err := flattenNodes(tree, pids("2023/April"))
	if err != nil {
		t.Fatalf("FlattenNodes: %v", err)
	}
	if absorbed != 2 || len(names) != 1 || names[0] != "April" {
		t.Fatalf("absorbed=%d names=%v, want 2 descendants absorbed into %q", absorbed, names, "April")
	}

	april := FindNode(newTree, pid("2023/April"))
	if april == nil || len(april.Children) != 0 {
		t.Fatalf("April = %+v, want a childless node", april)
	}
	if april.FileCount != 10 {
		t.Errorf("April FileCount = %d, want 10 (unchanged — it already counted the subtree)", april.FileCount)
	}
	want := map[int64]bool{pid("2023/April/Indore"): false, pid("2023/April/Indore/Apple iPhone 13"): false}
	for _, id := range april.MergedIDs {
		if _, ok := want[id]; !ok {
			t.Errorf("unexpected MergedID %d", id)
		}
		want[id] = true
	}
	for id, seen := range want {
		if !seen {
			t.Errorf("MergedIDs = %v, missing %d", april.MergedIDs, id)
		}
	}
	if aug := FindNode(newTree, pid("2023/August/Indore/Apple iPhone 13")); aug == nil {
		t.Error("August's subtree should be untouched by a flatten on April")
	}
}

func TestFlattenNodesRejectsALeaf(t *testing.T) {
	tree := groupedTree()

	if _, _, _, err := flattenNodes(tree, pids("2023/April/Indore/Apple iPhone 13")); err == nil {
		t.Fatal("expected a rejection flattening a leaf")
	}
}

func TestDeleteNodesLiftsChildren(t *testing.T) {
	tree := groupedTree()

	newTree, names, err := deleteNodes(tree, pids("2023/April/Indore"))
	if err != nil {
		t.Fatalf("DeleteNodes: %v", err)
	}
	if len(names) != 1 || names[0] != "Indore" {
		t.Fatalf("names = %v, want [Indore]", names)
	}

	april := FindNode(newTree, pid("2023/April"))
	if len(april.Children) != 1 || april.Children[0].Name != "Apple iPhone 13" {
		t.Fatalf("April children = %+v, want the lifted device node", april.Children)
	}
	if got := april.MergedIDs; len(got) != 1 || got[0] != pid("2023/April/Indore") {
		t.Errorf("MergedIDs = %v, want just the deleted folder", got)
	}
	if FindNode(newTree, pid("2023/August/Indore")) == nil {
		t.Error("deleting April's Indore should leave August's untouched")
	}
}

func TestDeleteNodesRejectsTopLevel(t *testing.T) {
	tree := groupedTree()

	newTree, _, err := deleteNodes(tree, pids("2023"))
	if err == nil {
		t.Fatal("expected rejection deleting a top-level folder")
	}
	if len(newTree[0].Children) != 2 {
		t.Errorf("tree changed on a rejected delete: %d children, want 2", len(newTree[0].Children))
	}
}

// A top folder that isn't a year, a copy-as-is one say, is refused with its
// own reason: what is inside would land loose at the library's top.
func TestDeleteNodesSaysWhyATopFolderStays(t *testing.T) {
	tree := []Node{{ID: pid("Wallpapers"), Name: "Wallpapers", Level: LevelSendTo, Children: []Node{
		{ID: pid("Wallpapers/Phone"), Name: "Phone", Level: LevelSendTo, FileCount: 1},
	}}}
	if _, _, err := deleteNodes(tree, pids("Wallpapers")); !errors.Is(err, ErrTopFolder) {
		t.Errorf("deleting a top copy-as-is folder: err = %v, want ErrTopFolder", err)
	}
}

// A top folder takes no name the layout makes at the top, as a copy-as-is
// rule's folder can't: a year (it would sit among them, or merge into one) or
// a name WanderSort keeps. Below the top, a year is just a name.
func TestRenameKeepsTopFoldersApartFromTheLayouts(t *testing.T) {
	tree := func() []Node {
		return []Node{
			{ID: pid("2024"), Name: "2024", Level: LevelYear, Children: []Node{{ID: pid("2024/06"), Name: "06_June", Level: LevelMonth, Children: []Node{
				{ID: pid("2024/06/03"), Name: "03", FileCount: 1},
			}}}},
			{ID: pid("Wallpapers"), Name: "Wallpapers", Level: LevelSendTo, FileCount: 1},
		}
	}
	for _, to := range []string{"2023", "2024", "unsorted"} {
		_, _, err := applyEdit(tree(), Edit{Op: OpRename, Node: pid("Wallpapers"), To: to})
		if refusal := (*config.FolderRuleError)(nil); !errors.As(err, &refusal) {
			t.Errorf("renaming a top folder to %q: err = %v, want a FolderRuleError", to, err)
		}
	}
	if _, out, err := applyEdit(tree(), Edit{Op: OpRename, Node: pid("Wallpapers"), To: "Phone pics"}); err != nil || out.Name != "Phone-pics" {
		t.Errorf("renaming a top folder to a plain name = %q, %v; want it cleaned and kept", out.Name, err)
	}
	if _, _, err := applyEdit(tree(), Edit{Op: OpRename, Node: pid("2024/06/03"), To: "2023"}); err != nil {
		t.Errorf("renaming a day folder to a year: %v, want it kept", err)
	}
}

func TestSortTreeOrdersSplicedChildren(t *testing.T) {
	tree := []Node{{ID: pid("2024"), Name: "2024", Children: []Node{
		{ID: pid("2024/June"), Name: "June"},
		{ID: pid("2024/April"), Name: "April"},
	}}}

	sortTree(tree)

	if tree[0].Children[0].Name != "April" || tree[0].Children[1].Name != "June" {
		t.Errorf("children = %v, want name order", tree[0].Children)
	}
}

func TestCloneTreeIsIndependentOfTheOriginal(t *testing.T) {
	tree := siblingTree()
	clone := cloneTree(tree)

	tree[0].Children[0].Children[0].FileCount = 99
	tree[0].Children[0].Children[0].MergedIDs = append(tree[0].Children[0].Children[0].MergedIDs, 99)

	if clone[0].Children[0].Children[0].FileCount == 99 {
		t.Error("mutating the original mutated the clone's FileCount")
	}
	if len(clone[0].Children[0].Children[0].MergedIDs) != 0 {
		t.Error("mutating the original mutated the clone's MergedIDs")
	}
}

// fullBounds is a folder's whole range: its own Bounds AND every ancestor's.
func fullBounds(tree []Node, id int64) Bounds {
	b := Bounds{{}}
	for _, a := range chainTo(tree, id) {
		b = b.Intersect(FindNode(tree, a).Bounds)
	}
	return b
}

// matchesChain reports whether a file fits the folder and every ancestor.
func matchesChain(tree []Node, id int64, file Constraint) bool {
	for _, a := range chainTo(tree, id) {
		if !FindNode(tree, a).Bounds.Matches(file) {
			return false
		}
	}
	return true
}

// one is a folder's bounds with a single alternative.
func one(c Constraint) Bounds { return Bounds{c} }

// boundsTree is 2024/03_March/{01_03/{Mumbai,Panji,Baga}, 12/Panji,
// 20/{Canon,Manali}, 03/{Canon,Goa}}, every folder carrying what the planner
// would store for it.
func boundsTree() []Node {
	leaf := func(p, name string, c Constraint) Node {
		return Node{ID: pid(p), Name: name, FileCount: 1, Bounds: one(c)}
	}
	place := func(p, name string) Node { return leaf(p, name, Constraint{Location: []string{name}}) }
	canon := func(p string) Node { return leaf(p, "Canon", Constraint{Device: []string{"Canon"}}) }
	day := func(p, name string, days []int, children ...Node) Node {
		return Node{ID: pid(p), Name: name, Bounds: one(Constraint{Date: days}), Children: children}
	}
	return []Node{{ID: pid("b/2024"), Name: "2024", Bounds: one(Constraint{Year: []int{2024}}), Children: []Node{
		{ID: pid("b/2024/03"), Name: "03_March", Bounds: one(Constraint{Month: []int{3}}), Children: []Node{
			day("b/2024/03/01_03", "01_03", []int{1, 2, 3},
				place("b/2024/03/01_03/Mumbai", "Mumbai"),
				place("b/2024/03/01_03/Panji", "Panji"),
				place("b/2024/03/01_03/Baga", "Baga")),
			day("b/2024/03/12", "12", []int{12}, place("b/2024/03/12/Panji", "Panji")),
			day("b/2024/03/05", "05", []int{5}, canon("b/2024/03/05/Canon"), place("b/2024/03/05/Goa", "Goa")),
			day("b/2024/03/20", "20", []int{20}, canon("b/2024/03/20/Canon"), place("b/2024/03/20/Manali", "Manali")),
		}},
	}}}
}

// Each review edit transforms the folders' bounds.
func TestEditsTransformBounds(t *testing.T) {
	march := Constraint{Year: []int{2024}, Month: []int{3}}
	with := func(c Constraint, f func(*Constraint)) Constraint { f(&c); return c }
	merge := func(ids ...string) func(t *testing.T, tree []Node) []Node {
		return func(t *testing.T, tree []Node) []Node {
			tree, _, _, _, err := mergeNodes(tree, pids(ids...))
			if err != nil {
				t.Fatal(err)
			}
			return tree
		}
	}
	tests := []struct {
		name string
		edit func(t *testing.T, tree []Node) []Node
		id   string // the folder checked afterwards
		own  Bounds
		full Bounds
		in   []Constraint // files that must fit the folder
		out  []Constraint // files that must not
	}{
		{
			name: "merge places then rename",
			edit: func(t *testing.T, tree []Node) []Node {
				tree = merge("b/2024/03/01_03/Mumbai", "b/2024/03/01_03/Panji", "b/2024/03/01_03/Baga")(t, tree)
				FindNode(tree, pid("b/2024/03/01_03/Mumbai")).Name = "Goa Trip" // a rename leaves bounds alone
				return tree
			},
			id:  "b/2024/03/01_03/Mumbai",
			own: one(Constraint{Location: []string{"Baga", "Mumbai", "Panji"}}),
			full: one(with(march, func(c *Constraint) {
				c.Date, c.Location = []int{1, 2, 3}, []string{"Baga", "Mumbai", "Panji"}
			})),
		},
		{
			name: "delete pushes into children",
			edit: func(t *testing.T, tree []Node) []Node {
				tree, _, err := deleteNodes(tree, pids("b/2024/03/12"))
				if err != nil {
					t.Fatal(err)
				}
				return tree
			},
			id:   "b/2024/03/12/Panji",
			own:  one(Constraint{Date: []int{12}, Location: []string{"Panji"}}),
			full: one(with(march, func(c *Constraint) { c.Date, c.Location = []int{12}, []string{"Panji"} })),
		},
		{
			name: "flatten keeps its own",
			edit: func(t *testing.T, tree []Node) []Node {
				tree, _, _, err := flattenNodes(tree, pids("b/2024/03"))
				if err != nil {
					t.Fatal(err)
				}
				return tree
			},
			id:   "b/2024/03",
			own:  one(Constraint{Month: []int{3}}),
			full: one(march),
		},
		{
			name: "merge unions same-named children",
			edit: merge("b/2024/03/01_03", "b/2024/03/12"),
			id:   "b/2024/03/01_03/Panji", // the 12/Panji folded into it
			own:  one(Constraint{Date: []int{1, 2, 3, 12}, Location: []string{"Panji"}}),
			full: one(with(march, func(c *Constraint) { c.Date, c.Location = []int{1, 2, 3, 12}, []string{"Panji"} })),
			out:  []Constraint{with(march, func(c *Constraint) { c.Date, c.Location = []int{8}, []string{"Panji"} })},
		},
		{
			name: "merge across days keeps the days",
			edit: merge("b/2024/03/05/Canon", "b/2024/03/20/Canon"),
			id:   "b/2024/03/05/Canon",
			own:  one(Constraint{Date: []int{5, 20}, Device: []string{"Canon"}}),
			in: []Constraint{
				with(march, func(c *Constraint) { c.Date, c.Device = []int{5}, []string{"Canon"} }),
				with(march, func(c *Constraint) { c.Date, c.Device = []int{20}, []string{"Canon"} }),
			},
			out: []Constraint{with(march, func(c *Constraint) { c.Date, c.Device = []int{10}, []string{"Canon"} })},
		},
		{
			name: "merge keeps each place to its own day",
			edit: merge("b/2024/03/05/Goa", "b/2024/03/20/Manali"),
			id:   "b/2024/03/05/Goa",
			own: Bounds{
				{Date: []int{5}, Location: []string{"Goa"}},
				{Date: []int{20}, Location: []string{"Manali"}},
			},
			in: []Constraint{
				with(march, func(c *Constraint) { c.Date, c.Location = []int{5}, []string{"Goa"} }),
				with(march, func(c *Constraint) { c.Date, c.Location = []int{20}, []string{"Manali"} }),
			},
			out: []Constraint{with(march, func(c *Constraint) { c.Date, c.Location = []int{20}, []string{"Goa"} })},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tree := tt.edit(t, boundsTree())
			n := FindNode(tree, pid(tt.id))
			if n == nil {
				t.Fatalf("%s gone from the tree", tt.id)
			}
			if !reflect.DeepEqual(n.Bounds, tt.own) {
				t.Errorf("own bounds = %+v, want %+v", n.Bounds, tt.own)
			}
			if tt.full != nil {
				if got := fullBounds(tree, n.ID); !reflect.DeepEqual(got, tt.full) {
					t.Errorf("full bounds = %+v, want %+v", got, tt.full)
				}
			}
			for _, f := range tt.in {
				if !matchesChain(tree, n.ID, f) {
					t.Errorf("%+v does not fit, want it to", f)
				}
			}
			for _, f := range tt.out {
				if matchesChain(tree, n.ID, f) {
					t.Errorf("%+v fits, want it not to", f)
				}
			}
			if tt.name == "flatten keeps its own" && len(n.Children) != 0 {
				t.Errorf("children = %v, want none", n.Children)
			}
		})
	}
}

// Alternatives differing on one level fold into one; on two they stay apart.
// An intersection with nothing in common matches nothing, not everything.
func TestBoundsAlternatives(t *testing.T) {
	goa3 := one(Constraint{Date: []int{3}, Location: []string{"Goa"}})
	if got, want := goa3.Union(one(Constraint{Date: []int{20}, Location: []string{"Goa"}})),
		one(Constraint{Date: []int{3, 20}, Location: []string{"Goa"}}); !reflect.DeepEqual(got, want) {
		t.Errorf("union = %+v, want %+v", got, want)
	}
	if got := goa3.Union(one(Constraint{Date: []int{20}, Location: []string{"Manali"}})); len(got) != 2 {
		t.Errorf("union = %+v, want two alternatives", got)
	}
	none := goa3.Intersect(one(Constraint{Location: []string{"Manali"}}))
	if len(none) != 0 || none.Matches(Constraint{Date: []int{3}, Location: []string{"Goa"}}) {
		t.Errorf("disjoint intersect = %+v, want no alternatives", none)
	}
	if v, err := Bounds(nil).Value(); err != nil || v != "[]" {
		t.Errorf("stored nothing as %v, want []", v)
	}
	if Bounds(nil).Matches(Constraint{}) || !(Bounds{{}}).Matches(Constraint{}) {
		t.Error("[] must match nothing and [{}] everything")
	}
}

// A folder can't be merged with one inside it — there is no common parent to
// lift both under.
func TestMergeNodesRejectsAncestor(t *testing.T) {
	tree := boundsTree()
	if _, _, _, _, err := mergeNodes(tree, pids("b/2024/03/05", "b/2024/03/05/Goa")); err == nil {
		t.Error("merged a folder with its own child, want an error")
	}
	if _, _, _, _, err := mergeNodes(tree, pids("b/2024/03/05/Goa", "b/2024/03/05")); err == nil {
		t.Error("merged a folder with its own parent, want an error")
	}
}

// Year and month folders are fixed: no merge or delete of either, no flatten of a
// year. Flattening a month keeps the month.
func TestEditsRefuseFixedFolders(t *testing.T) {
	tree := func() []Node {
		return []Node{{ID: pid("2024"), Name: "2024", Level: LevelYear, Children: []Node{
			{ID: pid("2024/June"), Name: "06_June", Level: LevelMonth, Children: []Node{
				{ID: pid("2024/June/03"), Name: "03", Level: RuleDate, FileCount: 1},
			}},
			{ID: pid("2024/July"), Name: "07_July", Level: LevelMonth, Children: []Node{
				{ID: pid("2024/July/09"), Name: "09", Level: RuleDate, FileCount: 1},
			}},
		}}}
	}
	if _, _, _, _, err := mergeNodes(tree(), pids("2024/June", "2024/July")); !errors.Is(err, ErrFixedFolder) {
		t.Errorf("merge months: err = %v, want ErrFixedFolder", err)
	}
	if _, _, err := deleteNodes(tree(), pids("2024/June")); !errors.Is(err, ErrFixedFolder) {
		t.Errorf("delete month: err = %v, want ErrFixedFolder", err)
	}
	if _, _, _, err := flattenNodes(tree(), pids("2024")); !errors.Is(err, ErrFixedFolder) {
		t.Errorf("flatten year: err = %v, want ErrFixedFolder", err)
	}
	if _, _, _, err := flattenNodes(tree(), pids("2024/June")); err != nil {
		t.Errorf("flatten month: %v, want it to work", err)
	}
	if _, _, _, _, err := mergeNodes(tree(), pids("2024/June/03", "2024/July/09")); err != nil {
		t.Errorf("merge days across months: %v, want it to work", err)
	}
}

// TestLevelsCoverEveryField: a Constraint field missing from levels() would be
// ignored by Matches, join, intersect and route.
func TestLevelsCoverEveryField(t *testing.T) {
	typ := reflect.TypeFor[Constraint]()
	seen := levelBit(0)
	for i := range typ.NumField() {
		var c Constraint
		f := reflect.ValueOf(&c).Elem().Field(i)
		f.Set(reflect.MakeSlice(f.Type(), 0, 0))
		bit := constrained(c)
		if bit == 0 || bit&(bit-1) != 0 || seen&bit != 0 {
			t.Errorf("field %s: levels() gives bit %b, want one unused bit", typ.Field(i).Name, bit)
		}
		seen |= bit
		if (Bounds{c}).Matches(Constraint{}) {
			t.Errorf("field %s: an empty level still matches", typ.Field(i).Name)
		}
	}
}

// TestMergeNodesAcrossYearEnd covers a trip split at a year end: a planned
// cross-month run in December and a January day merge into the December
// month, and that month and its year admit the January dates moving in.
func TestMergeNodesAcrossYearEnd(t *testing.T) {
	day := func(y, m, d int) Constraint { return Constraint{Year: []int{y}, Month: []int{m}, Date: []int{d}} }
	tree := []Node{
		{ID: pid("2025"), Name: "2025", Level: LevelYear, Bounds: Bounds{{Year: []int{2025}}, day(2026, 1, 1)}, Children: []Node{
			{ID: pid("2025/12"), Name: "12_December", Level: LevelMonth, Bounds: Bounds{{Month: []int{12}}, day(2026, 1, 1)}, Children: []Node{
				{
					ID: pid("2025/12/run"), Name: "Dec_30-Jan_01", Level: RuleDate, FileCount: 2,
					Bounds: Bounds{{Date: []int{30, 31}}, day(2026, 1, 1)}, Children: []Node{
						{ID: pid("2025/12/run/<city>"), Name: "<city>", Level: RuleLocation, FileCount: 2, Bounds: Bounds{{Location: []string{"<city>"}}}},
					},
				},
			}},
		}},
		{ID: pid("2026"), Name: "2026", Level: LevelYear, Bounds: Bounds{{Year: []int{2026}}}, Children: []Node{
			{ID: pid("2026/01"), Name: "01_January", Level: LevelMonth, Bounds: Bounds{{Month: []int{1}}}, Children: []Node{
				{ID: pid("2026/01/02"), Name: "02", Level: RuleDate, FileCount: 1, Bounds: Bounds{{Date: []int{2}}}, Children: []Node{
					{ID: pid("2026/01/02/<city>"), Name: "<city>", Level: RuleLocation, FileCount: 1, Bounds: Bounds{{Location: []string{"<city>"}}}},
				}},
			}},
		}},
	}

	// the January day is the anchor; the December month still takes the merge
	newTree, mergedID, name, ancestor, err := mergeNodes(counted(tree), pids("2026/01/02", "2025/12/run"))
	if err != nil {
		t.Fatalf("mergeNodes: %v", err)
	}
	if name != "Dec_30-Jan_02" || ancestor != "12_December" {
		t.Fatalf("name=%q ancestor=%q, want Dec_30-Jan_02 under 12_December", name, ancestor)
	}
	if FindNode(newTree, pid("2026")) != nil {
		t.Error("2026 should be pruned: nothing is left under it")
	}
	merged := FindNode(newTree, mergedID)
	if merged == nil || merged.FileCount != 3 || len(merged.Children) != 1 {
		t.Fatalf("merged = %+v, want 3 files in one <city> folder", merged)
	}

	jan2 := Constraint{Year: []int{2026}, Month: []int{1}, Date: []int{2}, Location: []string{"<city>"}}
	dec31 := Constraint{Year: []int{2025}, Month: []int{12}, Date: []int{31}, Location: []string{"<city>"}}
	dec2 := Constraint{Year: []int{2025}, Month: []int{12}, Date: []int{2}, Location: []string{"<city>"}}
	for _, id := range append(pids("2025", "2025/12"), mergedID) {
		n := FindNode(newTree, id)
		for _, f := range []Constraint{jan2, dec31} {
			if !n.Bounds.Matches(f) {
				t.Errorf("%s bounds %+v refuse %+v", n.Name, n.Bounds, f)
			}
		}
	}
	if merged.Bounds.Matches(dec2) {
		t.Errorf("merged bounds %+v admit December 2nd, a day it never held", merged.Bounds)
	}
}

// A day merged into a run crossing a year end names the whole span, whichever
// folder the selection started on.
func TestMergeNodesNamesTheWholeSpan(t *testing.T) {
	day := func(y, m, d int) Constraint { return Constraint{Year: []int{y}, Month: []int{m}, Date: []int{d}} }
	tree := func() []Node {
		jan := Constraint{Year: []int{2026}, Month: []int{1}, Date: []int{1, 2}}
		return []Node{{ID: pid("2025"), Name: "2025", Level: LevelYear, Bounds: Bounds{{Year: []int{2025}}, jan}, Children: []Node{
			{ID: pid("2025/12"), Name: "12_December", Level: LevelMonth, Bounds: Bounds{{Month: []int{12}}, jan}, Children: []Node{
				{ID: pid("2025/12/28"), Name: "28", Level: RuleDate, FileCount: 1, Bounds: Bounds{{Date: []int{28}}}},
				{ID: pid("2025/12/run"), Name: "Dec_30-Jan_02", Level: RuleDate, FileCount: 1, Bounds: Bounds{{Date: []int{30, 31}}, day(2026, 1, 1), day(2026, 1, 2)}},
				{ID: pid("2025/12/03"), Name: "03", Level: RuleDate, FileCount: 1, Bounds: Bounds{{Date: []int{3}}}},
				{ID: pid("2025/12/05"), Name: "05", Level: RuleDate, FileCount: 1, Bounds: Bounds{{Date: []int{5}}}},
			}},
		}}}
	}
	tests := []struct {
		name string
		ids  []int64
		want string
	}{
		{"from the day", pids("2025/12/28", "2025/12/run"), "Dec_28-Jan_02"},
		{"from the run", pids("2025/12/run", "2025/12/28"), "Dec_28-Jan_02"},
		{"days of one month", pids("2025/12/05", "2025/12/03"), "03_05"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, name, _, err := mergeNodes(tree(), tt.ids)
			if err != nil {
				t.Fatalf("mergeNodes: %v", err)
			}
			if name != tt.want {
				t.Errorf("name = %q, want %q", name, tt.want)
			}
		})
	}
}

// Folders whose names differ only in letter case are one folder once copied,
// so the review treats them as one too: a rename onto a sibling's name
// merges the two under the sibling's name, and a merge folds such children together.
func TestFoldersDifferingInCaseAreOne(t *testing.T) {
	tree := func() []Node {
		return []Node{{ID: pid("2024"), Name: "2024", Children: []Node{
			{ID: pid("2024/June"), Name: "June", Children: []Node{
				{ID: pid("2024/June/Goa"), Name: "Goa", Children: []Node{
					{ID: pid("2024/June/Goa/Trip"), Name: "Trip", FileCount: 1},
				}},
				{ID: pid("2024/June/Beach"), Name: "Beach", Children: []Node{
					{ID: pid("2024/June/Beach/trip"), Name: "trip", FileCount: 1},
				}},
			}},
		}}}
	}

	got, out, err := applyEdit(tree(), Edit{Op: OpRename, Node: pid("2024/June/Beach"), To: "goa"})
	if err != nil || !out.Merged || out.Name != "Goa" {
		t.Fatalf("rename onto a sibling's name in another case = %+v, %v; want merged into Goa", out, err)
	}
	if june := FindNode(got, pid("2024/June")); len(june.Children) != 1 || june.Children[0].Name != "Goa" {
		t.Errorf("June holds %+v after the rename, want one Goa", june.Children)
	}
	if _, out, err := applyEdit(tree(), Edit{Op: OpRename, Node: pid("2024/June/Goa"), To: "GOA"}); err != nil || out.Name != "GOA" {
		t.Errorf("recasing a folder's own name = %q, %v; want GOA", out.Name, err)
	}

	merged, id, _, _, err := mergeNodes(tree(), pids("2024/June/Goa", "2024/June/Beach"))
	if err != nil {
		t.Fatal(err)
	}
	if n := FindNode(merged, id); n == nil || len(n.Children) != 1 || n.Children[0].FileCount != 2 {
		t.Errorf("merged folder = %+v, want one Trip holding both files", n)
	}
}
