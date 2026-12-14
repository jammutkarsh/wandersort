package vfs

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jammutkarsh/wandersort/pkg/install/installtest"
)

func TestDraftFile(t *testing.T) {
	dir := t.TempDir()
	if edits, err := readDraft(dir); err != nil || edits != nil {
		t.Fatalf("no file = %v, %v; want no edits", edits, err)
	}
	want := []Edit{
		{Seq: 1, Op: OpRename, Node: 17, From: "Panji", To: "Goa Trip"},
		{Seq: 2, Op: OpMerge, Nodes: []int64{21, 22, 23}},
		{Seq: 3, Op: OpDelete, Nodes: []int64{30}},
	}
	for _, e := range want {
		if err := appendDraft(dir, e); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := readDraft(dir); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("read back %+v, %v; want %+v", got, err, want)
	}

	// undo: the last line goes, the rest stays
	if err := writeDraft(dir, want[:2]); err != nil {
		t.Fatal(err)
	}
	if got, _ := readDraft(dir); !reflect.DeepEqual(got, want[:2]) {
		t.Fatalf("after rewrite %+v, want %+v", got, want[:2])
	}

	// a crash mid-append leaves a torn last line: that edit never happened
	f, err := os.OpenFile(filepath.Join(dir, DraftFileName), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"seq":3,"op":"dr`)
	f.Close()
	// counting is for callers that may not hold the library: it counts the
	// whole edits and leaves the torn line to the holder
	torn, _ := os.ReadFile(filepath.Join(dir, DraftFileName))
	if n, err := CountEdits(dir); err != nil || n != 2 {
		t.Fatalf("CountEdits on a torn draft = %d, %v; want 2", n, err)
	}
	if now, _ := os.ReadFile(filepath.Join(dir, DraftFileName)); !bytes.Equal(now, torn) {
		t.Fatal("CountEdits rewrote the draft")
	}
	if got, err := readDraft(dir); err != nil || !reflect.DeepEqual(got, want[:2]) {
		t.Fatalf("torn last line: %+v, %v; want %+v", got, err, want[:2])
	}
	// the next appends after the crash must each land on a line of their own
	for _, e := range []Edit{{Seq: 3, Op: OpDelete, Nodes: []int64{30}}, {Seq: 4, Op: OpFlatten, Nodes: []int64{8}}} {
		if err := appendDraft(dir, e); err != nil {
			t.Fatal(err)
		}
	}
	after := append(append([]Edit{}, want[:2]...), Edit{Seq: 3, Op: OpDelete, Nodes: []int64{30}}, Edit{Seq: 4, Op: OpFlatten, Nodes: []int64{8}})
	if got, err := readDraft(dir); err != nil || !reflect.DeepEqual(got, after) {
		t.Fatalf("edits after a torn line: %+v, %v; want %+v", got, err, after)
	}

	// a crash between a whole edit and its newline: the edit counts, and the
	// next append must not glue onto it
	os.WriteFile(filepath.Join(dir, DraftFileName), []byte(`{"seq":1,"op":"drop","nodes":[30]}`), 0o644)
	if got, err := readDraft(dir); err != nil || len(got) != 1 {
		t.Fatalf("unterminated whole edit: %+v, %v; want it read", got, err)
	}
	if err := appendDraft(dir, Edit{Seq: 2, Op: OpFlatten, Nodes: []int64{8}}); err != nil {
		t.Fatal(err)
	}
	if got, err := readDraft(dir); err != nil || len(got) != 2 {
		t.Fatalf("after an unterminated edit: %+v, %v; want both edits", got, err)
	}

	// a bad line in the middle is not a crash artifact
	os.WriteFile(filepath.Join(dir, DraftFileName), []byte("nope\n{\"seq\":1}\n"), 0o644)
	if _, err := readDraft(dir); err == nil {
		t.Error("a bad line before the last must be an error")
	}

	if err := writeDraft(dir, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, DraftFileName)); !os.IsNotExist(err) {
		t.Errorf("no edits must remove the file, got %v", err)
	}
}

// TestApplyDraft: the draft reaches the database only through ApplyDraft, which
// removes the file; a crash after the commit but before the removal replays as
// a no-op.
func TestApplyDraft(t *testing.T) {
	h := newHarness(t)
	h.addFile(t, "dump/A.HEIC", "IMAGE", metaWith("2024:06:03 14:00:00", 0, 0, 3024, 4032))
	h.addFile(t, "dump/B.HEIC", "IMAGE", metaWith("2024:06:03 16:00:00", 0, 0, 3024, 4032))
	cfg := DefaultConfig()
	cfg.Rules = []string{RuleLocation}
	h.build(t, cfg, installtest.Resolver(t))
	ctx := context.Background()
	dir := t.TempDir()

	tree, err := BuildTree(ctx, h.d)
	if err != nil {
		t.Fatal(err)
	}
	leaf := leafNodes(tree)[0]
	if err := appendDraft(dir, Edit{Seq: 1, Op: OpRename, Node: leaf.ID, From: leaf.Name, To: "Manali", Plan: planFingerprint(tree)}); err != nil {
		t.Fatal(err)
	}

	// the draft is not in the database until it is applied
	var targets []string
	if err := h.d.SQL.Select(&targets, `SELECT target_path FROM virtual_fs_entries`); err != nil {
		t.Fatal(err)
	}
	for _, p := range targets {
		if strings.Contains(p, "Manali") {
			t.Fatalf("draft edit reached the database before apply: %q", p)
		}
	}

	if err := ApplyDraft(ctx, h.d, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, DraftFileName)); !os.IsNotExist(err) {
		t.Errorf("draft still there after apply: %v", err)
	}
	type row struct {
		TargetPath string `db:"target_path"`
	}
	read := func() []row {
		var rows []row
		if err := h.d.SQL.Select(&rows, `SELECT target_path FROM virtual_fs_entries ORDER BY id`); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	applied := read()
	for _, r := range applied {
		if !strings.Contains("/"+r.TargetPath, "/Manali/") {
			t.Errorf("after apply %+v, want under Manali", r)
		}
	}

	// crash between the commit and the file removal: the same draft is back
	if err := appendDraft(dir, Edit{Seq: 1, Op: OpRename, Node: leaf.ID, From: leaf.Name, To: "Manali", Plan: planFingerprint(tree)}); err != nil {
		t.Fatal(err)
	}
	if err := ApplyDraft(ctx, h.d, dir); err != nil {
		t.Fatal(err)
	}
	if again := read(); !reflect.DeepEqual(again, applied) {
		t.Errorf("replaying an applied draft changed the plan:\n got %+v\nwant %+v", again, applied)
	}
}

// TestReplaySkipsMissingNodes pins idempotency for the reshaping ops: a merge
// or delete naming folders that are gone does nothing.
func TestReplaySkipsMissingNodes(t *testing.T) {
	tree := []Node{{ID: 1, Name: "2024", Level: LevelYear, Children: []Node{
		{ID: 2, Name: "06_June", Level: LevelMonth, Children: []Node{
			{ID: 3, Name: "03", FileCount: 1},
			{ID: 4, Name: "04", FileCount: 1},
		}},
	}}}
	merged := replay(cloneTree(tree), []Edit{{Op: OpMerge, Nodes: []int64{3, 4}}})
	if FindNode(merged, 4) != nil || FindNode(merged, 3) == nil {
		t.Fatalf("merge did not fold 04 into 03: %+v", merged)
	}
	// once applied, 04 is gone: the same edits replay to the same tree
	again := replay(cloneTree(merged), []Edit{
		{Op: OpMerge, Nodes: []int64{3, 4}},
		{Op: OpDelete, Nodes: []int64{99}},
		{Op: OpRename, Node: 99, To: "x"},
	})
	if !reflect.DeepEqual(again, merged) {
		t.Errorf("replay over applied tree changed it:\n got %+v\nwant %+v", again, merged)
	}
}

// A draft line is read whatever its key order, and a rewrite keeps every
// line's keys and values, a merge still without a "node" key.
func TestDraftRewriteKeepsKeysAndValues(t *testing.T) {
	dir := t.TempDir()
	v1 := `{"seq":1,"op":"rename","node":17,"from":"Panji","to":"Goa Trip"}` + "\n" +
		`{"seq":2,"op":"merge","nodes":[4,5]}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, DraftFileName), []byte(v1), 0o644); err != nil {
		t.Fatal(err)
	}
	edits, err := readDraft(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []Edit{
		{Seq: 1, Op: OpRename, Node: 17, From: "Panji", To: "Goa Trip"},
		{Seq: 2, Op: OpMerge, Nodes: []int64{4, 5}},
	}
	if !reflect.DeepEqual(edits, want) {
		t.Fatalf("edits = %+v, want %+v", edits, want)
	}
	if err := writeDraft(dir, edits); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, DraftFileName))
	if err != nil {
		t.Fatal(err)
	}
	gotLines, wantLines := strings.Split(strings.TrimSpace(string(got)), "\n"), strings.Split(strings.TrimSpace(v1), "\n")
	if len(gotLines) != len(wantLines) {
		t.Fatalf("rewritten draft =\n%s\nwant\n%s", got, v1)
	}
	for i := range wantLines {
		var gotKeys, wantKeys map[string]any
		if err := json.Unmarshal([]byte(gotLines[i]), &gotKeys); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(wantLines[i]), &wantKeys); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(gotKeys, wantKeys) {
			t.Errorf("line %d = %s, want %s", i+1, gotLines[i], wantLines[i])
		}
	}
}

// The draft stores each edit's kind as the word it was first written with: a
// delete as "drop". Drafts already on disk replay to the same edits, and new
// ones are written with the same words.
func TestDraftKeepsStoredEditKinds(t *testing.T) {
	dir := t.TempDir()
	stored := `{"seq":1,"op":"flatten","nodes":[3]}` + "\n" +
		`{"seq":2,"op":"drop","nodes":[6]}` + "\n" +
		`{"seq":3,"op":"merge","nodes":[4,3]}` + "\n"
	if err := os.WriteFile(draftPath(dir), []byte(stored), 0o644); err != nil {
		t.Fatal(err)
	}
	base := []Node{{ID: 1, Name: "2024", Level: LevelYear, FileCount: 3, Children: []Node{
		{ID: 2, Name: "06_June", Level: LevelMonth, FileCount: 3, Children: []Node{
			{ID: 3, Name: "03", FileCount: 1, Children: []Node{{ID: 5, Name: "Goa", FileCount: 1}}},
			{ID: 4, Name: "04", FileCount: 1},
			{ID: 6, Name: "05", FileCount: 1, Children: []Node{{ID: 8, Name: "Beach", FileCount: 1}}},
		}},
	}}}
	d, err := OpenDraft(dir, base)
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Edits(); len(got) != 3 || got[0].Op != OpFlatten || got[1].Op != OpDelete || got[2].Op != OpMerge {
		t.Fatalf("stored edits read as %+v, want flatten, delete, merge", got)
	}
	tree := d.Tree()
	// flatten: Goa's files sit in 03; delete: 05 is gone and Beach moved up; merge: 03 is in 04
	if FindNode(tree, 5) != nil || FindNode(tree, 6) != nil || FindNode(tree, 3) != nil {
		t.Errorf("tree = %+v, want Goa flattened into 03, 05 deleted and 03 merged", tree)
	}
	if p := parentOf(tree, 8); p == nil || p.ID != 2 {
		t.Errorf("Beach sits under %+v, want 06_June", p)
	}
	if n := FindNode(tree, 4); n == nil || len(n.Children) != 0 || n.FileCount != 2 {
		t.Errorf("04 = %+v, want 03 merged in with its files, no subfolders", n)
	}

	fresh := t.TempDir()
	written, err := OpenDraft(fresh, draftTree())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []Edit{{Op: OpFlatten, Nodes: []int64{3}}, {Op: OpDelete, Nodes: []int64{3}}} {
		if _, err := written.Apply(e); err != nil {
			t.Fatal(err)
		}
	}
	journal, err := os.ReadFile(draftPath(fresh))
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(string(journal)), "\n"); len(lines) != 2 ||
		!strings.Contains(lines[0], `"op":"flatten"`) || !strings.Contains(lines[1], `"op":"drop"`) {
		t.Errorf("new edits written as\n%s\nwant a flatten stored as \"flatten\", then a delete as \"drop\"", journal)
	}
}

// draftTree is a year, a month and two days — enough for every edit op.
func draftTree() []Node {
	return []Node{{ID: 1, Name: "2024", Level: LevelYear, FileCount: 2, Children: []Node{
		{ID: 2, Name: "06_June", Level: LevelMonth, FileCount: 2, Children: []Node{
			{ID: 3, Name: "03", FileCount: 1, Children: []Node{{ID: 5, Name: "Goa", FileCount: 1}}},
			{ID: 4, Name: "04", FileCount: 1},
		}},
	}}}
}

// TestDraftSession covers the Draft interface the review drives: an edit
// lands in the tree and the journal together, a reopen replays it to the same
// tree, a refusal changes neither, and Undo/Reset go back without touching
// the plan the draft was opened on.
// A review still open after a copy applied its draft is over an older plan:
// undoing its last edit there writes the applied edits back, and they must not
// replay onto the new plan.
func TestDraftOfAnOlderPlanDoesNotReplay(t *testing.T) {
	h := newHarness(t)
	h.addFile(t, "dump/A.HEIC", "IMAGE", metaWith("2024:06:03 14:00:00", 0, 0, 3024, 4032))
	h.addFile(t, "dump/B.HEIC", "IMAGE", metaWith("2024:06:04 14:00:00", 0, 0, 3024, 4032))
	cfg := DefaultConfig()
	cfg.Rules = []string{RuleLocation}
	h.build(t, cfg, installtest.Resolver(t))
	ctx := context.Background()
	dir := t.TempDir()
	tree, err := BuildTree(ctx, h.d)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := OpenDraft(dir, tree)
	if err != nil {
		t.Fatal(err)
	}
	leaves := leafNodes(tree)
	if _, err := stale.Apply(Edit{Op: OpRename, Node: leaves[0].ID, To: "Manali"}); err != nil {
		t.Fatal(err)
	}
	if err := ApplyDraft(ctx, h.d, dir); err != nil { // the copy
		t.Fatal(err)
	}
	if _, err := stale.Apply(Edit{Op: OpRename, Node: leaves[1].ID, To: "Shimla"}); err != nil {
		t.Fatal(err)
	}
	if _, err := stale.Undo(); err != nil {
		t.Fatal(err)
	}

	applied, err := BuildTree(ctx, h.d)
	if err != nil {
		t.Fatal(err)
	}
	d, err := OpenDraft(dir, applied)
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Edits(); len(got) != 0 {
		t.Errorf("edits of the older plan replayed onto the new one: %+v", got)
	}
	if n, err := CountEdits(dir); err != nil || n != 0 {
		t.Errorf("CountEdits = %d, %v; want the older plan's edits gone from the journal", n, err)
	}
}

// Edits journalled by a release without plan fingerprints are kept: it removed
// its draft with every re-plan and copy, so they were made on the plan the
// library holds. Once opened they belong to that plan like any other edit.
func TestDraftWithoutFingerprintsIsAdopted(t *testing.T) {
	dir := t.TempDir()
	base := draftTree()
	const node = 3
	if err := os.WriteFile(draftPath(dir), []byte(`{"op":"rename","to":"Kept","seq":1,"node":3}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d, err := OpenDraft(dir, cloneTree(base))
	if err != nil {
		t.Fatal(err)
	}
	if n := FindNode(d.Tree(), node); n == nil || n.Name != "Kept" {
		t.Fatalf("folder after opening the draft = %+v, want it renamed", n)
	}

	replanned := cloneTree(base)
	replanned[0].Children[0].Children[1].Name = "05"
	d, err = OpenDraft(dir, replanned)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Edits()) != 0 {
		t.Errorf("edits on a later plan = %+v, want none", d.Edits())
	}
}

// A name the copy's tree check would refuse is cleaned when the edit is made,
// whichever front end made it, so the draft never blocks a copy.
func TestRenameCleansNameBeforeTheDraft(t *testing.T) {
	for _, name := range []string{"..", ".", "a/b", "CON"} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.addFile(t, "dump/A.HEIC", "IMAGE", metaWith("2024:06:03 14:00:00", 0, 0, 3024, 4032))
			cfg := DefaultConfig()
			cfg.Rules = []string{RuleLocation}
			h.build(t, cfg, installtest.Resolver(t))
			ctx := context.Background()
			dir := t.TempDir()
			tree, err := BuildTree(ctx, h.d)
			if err != nil {
				t.Fatal(err)
			}
			d, err := OpenDraft(dir, tree)
			if err != nil {
				t.Fatal(err)
			}
			leaf := leafNodes(tree)[0]
			if _, err := d.Apply(Edit{Op: OpRename, Node: leaf.ID, From: leaf.Name, To: name}); err != nil {
				t.Fatal(err)
			}
			if err := ApplyDraft(ctx, h.d, dir); err != nil {
				t.Errorf("ApplyDraft after renaming to %q: %v", name, err)
			}
		})
	}
}

func TestDraftSession(t *testing.T) {
	open := func(t *testing.T, dir string, base []Node) *Draft {
		t.Helper()
		d, err := OpenDraft(dir, base)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}

	t.Run("apply journals and a reopen replays to the same tree", func(t *testing.T) {
		dir := t.TempDir()
		d := open(t, dir, draftTree())
		out, err := d.Apply(Edit{Op: OpRename, Node: 3, From: "03", To: "Goa Trip"})
		if err != nil || out.Focus != 3 || out.Name != "Goa-Trip" {
			t.Fatalf("rename = %+v, %v", out, err)
		}
		out, err = d.Apply(Edit{Op: OpMerge, Nodes: []int64{4, 3}})
		if err != nil || out.Focus != 4 || out.Parent != "06_June" {
			t.Fatalf("merge = %+v, %v", out, err)
		}
		if got := d.Edits(); len(got) != 2 || got[0].Seq != 1 || got[1].Seq != 2 {
			t.Fatalf("edits = %+v, want two, numbered 1 and 2", got)
		}
		again := open(t, dir, draftTree())
		if !reflect.DeepEqual(again.Tree(), d.Tree()) {
			t.Errorf("reopened tree differs from the live one:\n got %+v\nwant %+v", again.Tree(), d.Tree())
		}
	})

	t.Run("a refused edit changes nothing", func(t *testing.T) {
		dir := t.TempDir()
		d := open(t, dir, draftTree())
		before := cloneTree(d.Tree())
		for _, e := range []Edit{
			{Op: OpRename, Node: 1, To: "2025"},   // a year is fixed
			{Op: OpRename, Node: 3, To: ""},       // no name
			{Op: OpRename, Node: 99, To: "x"},     // no such folder
			{Op: OpMerge, Nodes: []int64{3}},      // one folder
			{Op: OpDelete, Nodes: []int64{2}},     // a month is fixed
			{Op: OpFlatten, Nodes: []int64{4}},    // nothing below it
			{Op: "shuffle", Nodes: []int64{3, 4}}, // not an edit
		} {
			if _, err := d.Apply(e); err == nil {
				t.Errorf("%+v: want refused", e)
			}
		}
		if _, err := d.Apply(Edit{Op: OpRename, Node: 2, To: "x"}); !errors.Is(err, ErrFixedFolder) {
			t.Errorf("renaming a month: err = %v, want ErrFixedFolder", err)
		}
		if !reflect.DeepEqual(d.Tree(), before) || len(d.Edits()) != 0 || len(open(t, dir, draftTree()).Edits()) != 0 {
			t.Error("a refused edit changed the tree or reached the journal")
		}
	})

	t.Run("a journal that can't be written undoes the edit", func(t *testing.T) {
		d := open(t, filepath.Join(t.TempDir(), "gone"), draftTree())
		if _, err := d.Apply(Edit{Op: OpRename, Node: 3, To: "Goa Trip"}); err == nil {
			t.Fatal("want the journal error")
		}
		if n := FindNode(d.Tree(), 3); n.Name != "03" || len(d.Edits()) != 0 {
			t.Errorf("tree shows %q with %d edits; want the edit undone", n.Name, len(d.Edits()))
		}
	})

	t.Run("undo and reset go back to the plan", func(t *testing.T) {
		dir := t.TempDir()
		base := draftTree()
		d := open(t, dir, base)
		if _, err := d.Undo(); !errors.Is(err, ErrNothingToUndo) {
			t.Errorf("undo with no edits: %v, want ErrNothingToUndo", err)
		}
		d.Apply(Edit{Op: OpRename, Node: 3, To: "One"})
		d.Apply(Edit{Op: OpFlatten, Nodes: []int64{3}})
		last, err := d.Undo()
		if err != nil || last.Op != OpFlatten {
			t.Fatalf("undo = %+v, %v; want the flatten back", last, err)
		}
		if n := FindNode(d.Tree(), 3); n.Name != "One" || len(n.Children) != 1 {
			t.Errorf("after undo %+v, want the rename kept and Goa back", n)
		}
		if got := open(t, dir, draftTree()).Edits(); len(got) != 1 {
			t.Errorf("journal after undo = %+v, want one edit", got)
		}
		if err := d.Reset(); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(d.Tree(), draftTree()) || len(d.Edits()) != 0 {
			t.Errorf("after reset %+v, want the plan as proposed", d.Tree())
		}
		if _, err := os.Stat(filepath.Join(dir, DraftFileName)); !os.IsNotExist(err) {
			t.Errorf("journal still there after reset: %v", err)
		}
		if !reflect.DeepEqual(base, draftTree()) {
			t.Error("the plan the draft was opened on was edited in place")
		}
	})
}
