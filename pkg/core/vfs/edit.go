package vfs

import (
	"cmp"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// Review tree edits (merge/delete/flatten) as plain []Node functions.

// Constraint is one way a file can belong in a folder: an AND of levels. A nil
// level constrains nothing; an empty non-nil one matches nothing.
type Constraint struct {
	Year  []int `json:"year,omitzero"`
	Month []int `json:"month,omitzero"`
	// Date is the days of the month, a set: {3, 20} is the 3rd and the 20th,
	// never the days between.
	Date        []int    `json:"date,omitzero"`
	Location    []string `json:"location,omitzero"`
	Device      []string `json:"device,omitzero"`
	Orientation []string `json:"orientation,omitzero"`
	Media       []string `json:"media,omitzero"`
}

// numLevel and textLevel point at one level of a Constraint.
type (
	numLevel struct {
		bit levelBit
		set *[]int
	}
	textLevel struct {
		bit levelBit
		set *[]string
	}
)

// levels is every level of c, in a fixed order, so two constraints' levels
// pair up by index. Each function over levels walks these; a new level is
// added here.
func (c *Constraint) levels() (nums [3]numLevel, texts [4]textLevel) {
	nums = [3]numLevel{{bitYear, &c.Year}, {bitMonth, &c.Month}, {bitDate, &c.Date}}
	texts = [4]textLevel{
		{bitLocation, &c.Location},
		{bitDevice, &c.Device},
		{bitOrientation, &c.Orientation},
		{bitMedia, &c.Media},
	}
	return nums, texts
}

// Bounds is what one folder holds: a file belongs if it satisfies any one
// alternative, and a folder's full range is its Bounds AND its ancestors'.
// Alternatives keep a merge exact (<city A> on the 3rd + <city B> on the 20th
// does not admit <city A> on the 20th). Never mutated in place.
type Bounds []Constraint

// Union holds every file either side holds (the merge rule).
func (b Bounds) Union(o Bounds) Bounds {
	out := slices.Clone(b)
	for _, c := range o {
		out = out.with(c)
	}
	return out
}

// Intersect holds only the files both sides hold (the delete rule).
func (b Bounds) Intersect(o Bounds) Bounds {
	out := Bounds{}
	for _, x := range b {
		for _, y := range o {
			if c, ok := x.intersect(y); ok {
				out = out.with(c)
			}
		}
	}
	return out
}

// Matches reports whether a file, stated as a Constraint holding its own
// values, satisfies any alternative. A level the file has no value for fails
// every alternative that constrains it.
func (b Bounds) Matches(file Constraint) bool {
	fn, ft := file.levels()
	return slices.ContainsFunc(b, func(c Constraint) bool {
		cn, ct := c.levels()
		for i := range cn {
			if !admits(*cn[i].set, *fn[i].set) {
				return false
			}
		}
		for i := range ct {
			if !admits(*ct[i].set, *ft[i].set) {
				return false
			}
		}
		return true
	})
}

// with adds c, folding it into an alternative it differs from on at most one
// level, so an ordinary folder keeps one alternative.
func (b Bounds) with(c Constraint) Bounds {
	for i, a := range b {
		if j, ok := a.join(c); ok {
			return slices.Delete(slices.Clone(b), i, i+1).with(j)
		}
	}
	return append(slices.Clone(b), c)
}

// join is a ∪ c as one alternative, when they differ on one level at most.
func (a Constraint) join(c Constraint) (Constraint, bool) {
	var out Constraint
	an, at := a.levels()
	cn, ct := c.levels()
	on, ot := out.levels()
	diff := 0
	for i := range an {
		diff += joinLevel(*an[i].set, *cn[i].set, on[i].set)
	}
	for i := range at {
		diff += joinLevel(*at[i].set, *ct[i].set, ot[i].set)
	}
	if diff > 1 {
		return Constraint{}, false
	}
	return out, true
}

// joinLevel sets out to a ∪ b and counts 1 when a and b differ.
func joinLevel[T cmp.Ordered](a, b []T, out *[]T) int {
	*out = unionSet(a, b)
	if sameSet(a, b) {
		return 0
	}
	return 1
}

// intersect is a ∩ c; ok is false when any level comes out empty.
func (a Constraint) intersect(c Constraint) (Constraint, bool) {
	var out Constraint
	an, at := a.levels()
	cn, ct := c.levels()
	on, ot := out.levels()
	for i := range an {
		if !intersectLevel(*an[i].set, *cn[i].set, on[i].set) {
			return Constraint{}, false
		}
	}
	for i := range at {
		if !intersectLevel(*at[i].set, *ct[i].set, ot[i].set) {
			return Constraint{}, false
		}
	}
	return out, true
}

// intersectLevel sets out to a ∩ b; false when that holds nothing.
func intersectLevel[T comparable](a, b []T, out *[]T) bool {
	*out = intersectSet(a, b)
	return *out == nil || len(*out) > 0
}

// sameSet compares two sorted sets, nil (unconstrained) only equal to nil.
func sameSet[T comparable](a, b []T) bool {
	return (a == nil) == (b == nil) && slices.Equal(a, b)
}

// unionSet is a ∪ b, sorted; unconstrained on either side stays unconstrained.
func unionSet[T cmp.Ordered](a, b []T) []T {
	if a == nil || b == nil {
		return nil
	}
	out := append(make([]T, 0, len(a)+len(b)), a...)
	out = append(out, b...)
	slices.Sort(out)
	return slices.Compact(out)
}

// intersectSet is a ∩ b in a's (sorted) order; non-nil when both are, so an
// empty result reads as "nothing", not "anything".
func intersectSet[T comparable](a, b []T) []T {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	out := []T{}
	for _, v := range a {
		if slices.Contains(b, v) {
			out = append(out, v)
		}
	}
	return out
}

// admits reports whether a level constraint c holds the file's values f.
func admits[T comparable](c, f []T) bool {
	if c == nil {
		return true
	}
	if len(f) == 0 {
		return false
	}
	for _, v := range f {
		if !slices.Contains(c, v) {
			return false
		}
	}
	return true
}

// pushDown intersects every descendant of n with its ancestors up to n, so a
// subtree moved under a looser parent keeps its meaning.
func pushDown(n *Node) {
	for i := range n.Children {
		c := &n.Children[i]
		c.Bounds = c.Bounds.Intersect(n.Bounds)
		pushDown(c)
	}
}

// sortTree restores name order after a structural edit (splices append).
func sortTree(nodes []Node) {
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Name < nodes[j].Name })
	for i := range nodes {
		sortTree(nodes[i].Children)
	}
}

// cloneTree deep-copies a node tree.
func cloneTree(nodes []Node) []Node {
	if nodes == nil {
		return nil
	}
	out := make([]Node, len(nodes))
	for i, n := range nodes {
		out[i] = n
		out[i].Children = cloneTree(n.Children)
		if n.Samples != nil {
			out[i].Samples = append([]string(nil), n.Samples...)
		}
		if n.MergedIDs != nil {
			out[i].MergedIDs = append([]int64(nil), n.MergedIDs...)
		}
		out[i].Bounds = slices.Clone(n.Bounds)
		if n.Lat != nil {
			lat := *n.Lat
			out[i].Lat = &lat
		}
		if n.Lon != nil {
			lon := *n.Lon
			out[i].Lon = &lon
		}
	}
	return out
}

// FindNode searches the tree for the node with the given ID.
func FindNode(nodes []Node, id int64) *Node {
	for i := range nodes {
		if nodes[i].ID == id {
			return &nodes[i]
		}
		if found := FindNode(nodes[i].Children, id); found != nil {
			return found
		}
	}
	return nil
}

// parentOf finds the parent of the node with the given ID, or nil if id names
// a top-level node or isn't found at all.
func parentOf(nodes []Node, id int64) *Node {
	for i := range nodes {
		for _, c := range nodes[i].Children {
			if c.ID == id {
				return &nodes[i]
			}
		}
		if found := parentOf(nodes[i].Children, id); found != nil {
			return found
		}
	}
	return nil
}

// removeChildByID removes the child with the given ID from parent's
// Children, if present.
func removeChildByID(parent *Node, id int64) {
	for i, c := range parent.Children {
		if c.ID == id {
			parent.Children = append(parent.Children[:i], parent.Children[i+1:]...)
			return
		}
	}
}

// childByName finds parent's child named name, if any, ignoring letter case
// and Unicode form as Confirm does: such siblings become one folder.
func childByName(parent *Node, name string) *Node {
	key := nameKey(name)
	for i := range parent.Children {
		if nameKey(parent.Children[i].Name) == key {
			return &parent.Children[i]
		}
	}
	return nil
}

// mergeInto folds src into dst, recursively merging same-named children
// rather than leaving them as duplicate siblings.
func mergeInto(dst *Node, src Node) {
	dst.FileCount += src.FileCount
	dst.Bounds = dst.Bounds.Union(src.Bounds)
	dst.Samples = append(dst.Samples, src.Samples...)
	dst.MergedIDs = append(dst.MergedIDs, src.ID)
	dst.MergedIDs = append(dst.MergedIDs, src.MergedIDs...)
	for _, c := range src.Children {
		adopt(dst, c)
	}
}

// chainTo returns the IDs from the top level down to id, id included, or nil
// when id isn't in the tree.
func chainTo(nodes []Node, id int64) []int64 {
	for i := range nodes {
		if nodes[i].ID == id {
			return []int64{id}
		}
		if below := chainTo(nodes[i].Children, id); below != nil {
			return append([]int64{nodes[i].ID}, below...)
		}
	}
	return nil
}

// commonChain returns the longest shared leading run of two chains — their
// lowest common ancestor is its last element. Empty means no shared ancestor.
func commonChain(a, b []int64) []int64 {
	n := min(len(a), len(b))
	var i int
	for i = 0; i < n; i++ {
		if a[i] != b[i] {
			break
		}
	}
	return a[:i]
}

// collectLeafIDs records every childless node's ID, used to tell a real leaf
// from an ancestor a merge emptied out.
func collectLeafIDs(nodes []Node, out map[int64]bool) {
	for i := range nodes {
		if len(nodes[i].Children) == 0 {
			out[nodes[i].ID] = true
		}
		collectLeafIDs(nodes[i].Children, out)
	}
}

// pruneEmptied drops ancestors a merge left with no children and no files of
// their own. leafIDs is the pre-merge leaf set: anything childless outside it
// is an emptied ancestor, not a real leaf.
func pruneEmptied(nodes []Node, leafIDs map[int64]bool) []Node {
	out := nodes[:0]
	for i := range nodes {
		n := nodes[i]
		n.Children = pruneEmptied(n.Children, leafIDs)
		if len(n.Children) == 0 && n.FileCount == 0 && !leafIDs[n.ID] {
			continue
		}
		out = append(out, n)
	}
	return out
}

// addCount adds files to id's count and all its ancestors'.
func addCount(tree []Node, id int64, files int) {
	for _, a := range chainTo(tree, id) {
		FindNode(tree, a).FileCount += files
	}
}

// adopt makes c a child of parent: folded into a same-named one, which a copy
// would make one folder with it. Counts above parent are the caller's.
func adopt(parent *Node, c Node) (id int64) {
	if twin := childByName(parent, c.Name); twin != nil {
		mergeInto(twin, c)
		return twin.ID
	}
	parent.Children = append(parent.Children, c)
	return c.ID
}

// combinedDayRange spans every pick's days when every pick is a plain Date
// folder; anything else returns ok false.
func combinedDayRange(picks []mergePick) (lo, hi int, ok bool) {
	for i, p := range picks {
		d1, d2, valid := parseDayRange(p.value.Name)
		if !valid {
			return 0, 0, false
		}
		if i == 0 || d1 < lo {
			lo = d1
		}
		if i == 0 || d2 > hi {
			hi = d2
		}
	}
	return lo, hi, true
}

// chainBounds is p's bounds ANDed with its ancestors': its full range.
func chainBounds(tree []Node, p mergePick) Bounds {
	b := p.value.Bounds
	chain := chainTo(tree, p.id)
	for _, a := range chain[:len(chain)-1] {
		b = b.Intersect(FindNode(tree, a).Bounds)
	}
	return b
}

// mergedDayName names merged day folders after the days they span together
// ("01_03", "Dec_28-Jan_02"); ok is false when any pick has a typed name or
// days it can't date.
func mergedDayName(tree []Node, picks []mergePick) (string, bool) {
	if !allDateNames(picks) {
		return "", false
	}
	var first, last time.Time
	for i, p := range picks {
		lo, hi, dated := dateSpan(chainBounds(tree, p))
		if !dated {
			// no dated bounds: plain day names in one month still give the span
			if lo, hi, ok := combinedDayRange(picks); ok {
				return formatDayRange(lo, hi), true
			}
			return "", false
		}
		if i == 0 || lo.Before(first) {
			first = lo
		}
		if i == 0 || hi.After(last) {
			last = hi
		}
	}
	return dayRange(first, last), true
}

// crossMonth, for day folders in more than one month folder, is the earliest
// one's month and each pick's full range. ok is false for any other
// selection, or days it can't date.
func crossMonth(tree []Node, picks []mergePick) (month *Node, bounds []Bounds, ok bool) {
	months := map[int64]bool{}
	for _, p := range picks {
		if p.value.Level != RuleDate || p.parent == nil || p.parent.Level != LevelMonth {
			return nil, nil, false
		}
		months[p.parent.ID] = true
	}
	if len(months) < 2 {
		return nil, nil, false
	}
	var first time.Time
	bounds = make([]Bounds, len(picks))
	for i, p := range picks {
		bounds[i] = chainBounds(tree, p)
		lo, _, dated := dateSpan(bounds[i])
		if !dated {
			return nil, nil, false
		}
		if i == 0 || lo.Before(first) {
			first, month = lo, p.parent
		}
	}
	return month, bounds, true
}

// dateSpan is the first and last date b admits; ok is false unless every
// alternative pins year, month and day.
func dateSpan(b Bounds) (first, last time.Time, ok bool) {
	for _, c := range b {
		if len(c.Year) == 0 || len(c.Month) == 0 || len(c.Date) == 0 {
			return time.Time{}, time.Time{}, false
		}
		// sets are sorted, so each alternative's ends are its sets' ends
		lo := time.Date(c.Year[0], time.Month(c.Month[0]), c.Date[0], 0, 0, 0, 0, time.UTC)
		hi := time.Date(c.Year[len(c.Year)-1], time.Month(c.Month[len(c.Month)-1]), c.Date[len(c.Date)-1], 0, 0, 0, 0, time.UTC)
		if !ok || lo.Before(first) {
			first = lo
		}
		if !ok || hi.After(last) {
			last = hi
		}
		ok = true
	}
	return first, last, ok
}

// allDateNames reports whether every pick still has a name the plan gives a
// day folder ("03", "01_02", "Jan_02", "Dec_30-Jan_02"), not a typed one.
func allDateNames(picks []mergePick) bool {
	for _, p := range picks {
		if _, _, ok := parseDayRange(p.value.Name); ok {
			continue
		}
		for part := range strings.SplitSeq(p.value.Name, "-") {
			if _, err := time.Parse("Jan_02", part); err != nil {
				return false
			}
		}
	}
	return true
}

// mergePick is one selected row resolved to its node, its parent (for the
// splice), and the raw value the merge absorbs.
type mergePick struct {
	parent *Node
	value  Node
	id     int64
}

// MergeEdit is the edit merging the selected folders. The folder the
// selection started on (anchor) names the result, whichever way the selection
// grew, so it goes first; the rest keep their order.
func MergeEdit(anchor int64, selected []int64) Edit {
	ids := []int64{anchor}
	for _, id := range selected {
		if id != anchor {
			ids = append(ids, id)
		}
	}
	return Edit{Op: OpMerge, Nodes: ids}
}

// mergeNodes folds every node in ids into one, under their lowest common
// ancestor (day folders in different months: under the earliest's month).
// Returns the surviving node's ID, its name, and the ancestor's name for the
// caller's status line.
func mergeNodes(tree []Node, ids []int64) (newTree []Node, mergedID int64, name, ancestorName string, err error) {
	// no id is an ancestor of another: the TUI selects one depth only
	if len(ids) < 2 {
		return tree, 0, "", "", fmt.Errorf("select at least two folders at the same level to merge")
	}

	picks := make([]mergePick, 0, len(ids))
	for _, id := range ids {
		n := FindNode(tree, id)
		if n == nil {
			return tree, 0, "", "", fmt.Errorf("internal error locating merge target %d", id)
		}
		if n.Fixed() {
			return tree, 0, "", "", ErrFixedFolder
		}
		picks = append(picks, mergePick{id: id, parent: parentOf(tree, id), value: *n})
	}

	// the first id's own name (already the reviewer's rename, if any), unless
	// every pick is a day folder: then the days they span. Read before any
	// bounds change.
	target := picks[0].value.Name
	if name, ok := mergedDayName(tree, picks); ok {
		target = name
	}

	var dest *Node
	if month, bounds, ok := crossMonth(tree, picks); ok {
		// Day folders in different months: the merged folder joins the
		// earliest one's month, as a day run crossing a month end does in the
		// plan. Each pick carries its whole chain's bounds (full dates, which
		// no one month covers) and the month and year admit the dates moving in.
		dest = month
		for _, a := range chainTo(tree, dest.ID) {
			n := FindNode(tree, a)
			for i, p := range picks {
				if p.parent != dest {
					n.Bounds = n.Bounds.Union(bounds[i])
				}
			}
		}
		for i := range picks {
			picks[i].value.Bounds = bounds[i]
			picks[i].value.Children = cloneTree(picks[i].value.Children)
			pushDown(&picks[i].value)
		}
	} else {
		// the picks' lowest common ancestor, found by walking the tree
		shared := chainTo(tree, picks[0].id)
		for _, p := range picks[1:] {
			shared = commonChain(shared, chainTo(tree, p.id))
		}
		if len(shared) == 0 {
			return tree, 0, "", "", fmt.Errorf("these folders can't be merged")
		}
		dest = FindNode(tree, shared[len(shared)-1])
		if dest == nil {
			return tree, 0, "", "", fmt.Errorf("internal error locating merge destination")
		}

		// each pick takes the bounds of the folders between it and the LCA, and
		// pushes its own into its subtree, since the merged parent is looser
		for i := range picks {
			chain := chainTo(tree, picks[i].id)
			if len(chain) == len(shared) {
				// this pick is the LCA itself: another pick sits inside it
				return tree, 0, "", "", fmt.Errorf("can't merge a folder with a folder inside it")
			}
			for _, between := range chain[len(shared) : len(chain)-1] {
				picks[i].value.Bounds = picks[i].value.Bounds.Intersect(FindNode(tree, between).Bounds)
			}
			picks[i].value.Children = cloneTree(picks[i].value.Children)
			pushDown(&picks[i].value)
		}
	}

	// leaves *before* the splice — afterwards a childless node is either one of
	// these or an ancestor the merge emptied out
	leafIDs := map[int64]bool{}
	collectLeafIDs(tree, leafIDs)

	// absorb the rest; same-named children merge recursively
	merged := picks[0].value
	for _, p := range picks[1:] {
		mergeInto(&merged, p.value)
	}
	merged.Name = target

	// splice: the picks leave the tree entirely and reappear as one child of
	// the LCA. Their IDs ride along on MergedIDs so Confirm remaps their files.
	for _, p := range picks {
		addCount(tree, p.id, -p.value.FileCount)
	}
	for _, p := range picks {
		if p.parent != nil {
			removeChildByID(p.parent, p.id)
		}
	}
	addCount(tree, dest.ID, merged.FileCount)
	destName := dest.Name
	mergedID = adopt(dest, merged)
	tree = pruneEmptied(tree, leafIDs)

	return tree, mergedID, target, destName, nil
}

// deleteNodes removes each node in ids, lifting its children onto its parent.
// Returns the deleted nodes' names, in order.
//
// a delete (or flatten) doesn't survive a re-plan while some of its
// files are untransferred: the folder is gone, so the re-plan proposes the
// level again for the leftovers. Deleting again fixes it; finishing the copy
// first avoids it.
func deleteNodes(tree []Node, ids []int64) (newTree []Node, names []string, err error) {
	type deletion struct {
		node     Node
		parentID int64
	}
	deletions := make([]deletion, 0, len(ids))
	for _, id := range ids {
		parent := parentOf(tree, id)
		if parent == nil {
			// a top-level node has no parent to lift its children onto: its
			// files would land in the library root
			return tree, nil, ErrFixedFolder
		}
		n := FindNode(tree, id)
		if n == nil {
			return tree, nil, fmt.Errorf("internal error locating delete target %d", id)
		}
		if n.Fixed() {
			return tree, nil, ErrFixedFolder
		}
		deletions = append(deletions, deletion{parentID: parent.ID, node: *n})
	}
	if len(deletions) == 0 {
		return tree, nil, nil
	}

	// all leave before any child is lifted, so none is lifted into one leaving
	for _, d := range deletions {
		removeChildByID(FindNode(tree, d.parentID), d.node.ID)
	}
	for _, d := range deletions {
		parent := FindNode(tree, d.parentID)
		// each lifted child keeps what the deleted folder constrained
		for _, c := range d.node.Children {
			c.Bounds = c.Bounds.Intersect(d.node.Bounds)
			adopt(parent, c)
		}
		// files sitting directly in the deleted node remap onto the parent
		parent.MergedIDs = append(parent.MergedIDs, append([]int64{d.node.ID}, d.node.MergedIDs...)...)
		names = append(names, d.node.Name)
	}

	return tree, names, nil
}

// flattenNodes collapses everything below each node in ids into it, so the
// subtree's files sit directly in it. Returns the flattened nodes' names.
// Same re-plan caveat as deleteNodes.
func flattenNodes(tree []Node, ids []int64) (newTree []Node, absorbed int, names []string, err error) {
	var targets []int64
	for _, id := range ids {
		n := FindNode(tree, id)
		// a flattened year would lose its months; a flattened month keeps itself
		if n != nil && n.Level == LevelYear {
			return tree, 0, nil, ErrFixedFolder
		}
		// childless ids are skipped rather than erroring individually
		if n != nil && len(n.Children) > 0 {
			targets = append(targets, id)
		}
	}
	if len(targets) == 0 {
		return tree, 0, nil, fmt.Errorf("nothing inside the selected folders to flatten")
	}

	for _, id := range targets {
		node := FindNode(tree, id)
		if node == nil {
			continue
		}
		// record every descendant so Confirm remaps their files onto this node
		var absorb func(children []Node)
		absorb = func(children []Node) {
			for _, c := range children {
				absorbed++
				node.MergedIDs = append(node.MergedIDs, c.ID)
				node.MergedIDs = append(node.MergedIDs, c.MergedIDs...)
				absorb(c.Children)
			}
		}
		absorb(node.Children)
		// FileCount is unchanged — it already counted the subtree — and so are
		// the node's own Bounds: the descendants' constraints go with them
		node.Children = nil
		names = append(names, node.Name)
	}

	return tree, absorbed, names, nil
}
