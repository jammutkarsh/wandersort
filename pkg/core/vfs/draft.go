package vfs

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jmoiron/sqlx"

	"github.com/jammutkarsh/wandersort/pkg/atomicfile"
	"github.com/jammutkarsh/wandersort/pkg/db"
	wspath "github.com/jammutkarsh/wandersort/pkg/path"
)

// DraftFileName is the review's edit journal next to the database: one JSON
// line per edit, synced as it is made. The database holds only the proposed
// plan until ApplyDraft writes the edits in.
const DraftFileName = ".wandersort.draft"

// Edit ops, as written to the draft. The stored words never change, or a
// draft already on disk would stop replaying: a delete is stored as "drop".
const (
	OpRename  = "rename"
	OpMerge   = "merge"
	OpDelete  = "drop"
	OpFlatten = "flatten"
)

// Edit is one review edit. Rename names one Node (From is informational).
// Merge, delete and flatten list Nodes; merge lists its survivor first. Plan is
// the fingerprint of the plan the edit was made on (planFingerprint): an edit
// only ever replays onto that plan.
type Edit struct {
	Op    string  `json:"op"`
	From  string  `json:"from,omitempty"`
	To    string  `json:"to,omitempty"`
	Plan  string  `json:"plan,omitempty"`
	Nodes []int64 `json:"nodes,omitempty"`
	Seq   int     `json:"seq"`
	Node  int64   `json:"node,omitzero"`
}

// planFingerprint identifies a plan by what edits act on: every folder's id,
// parent, name, level and merges. Any change to the plan (a copy applying the
// draft, a re-plan, a discard) changes it, so a journal written against an
// older plan never replays onto a newer one.
func planFingerprint(tree []Node) string {
	var lines []string
	var walk func(parent int64, nodes []Node)
	walk = func(parent int64, nodes []Node) {
		for _, n := range nodes {
			lines = append(lines, fmt.Sprintf("%d\x00%d\x00%s\x00%s\x00%v", n.ID, parent, n.Name, n.Level, n.MergedIDs))
			walk(n.ID, n.Children)
		}
	}
	walk(0, tree)
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}

func draftPath(outputDir string) string { return filepath.Join(outputDir, DraftFileName) }

// readDraft returns the journalled edits in order; no file is no edits. A torn
// last line (crash mid-append) is dropped and the file rewritten without it, so
// the next append can't glue onto it. A bad line elsewhere is an error. Only
// the library's holder may call it: the rewrite would race its appends.
func readDraft(outputDir string) ([]Edit, error) {
	edits, torn, err := parseDraft(outputDir)
	if err != nil || !torn {
		return edits, err
	}
	return edits, writeDraft(outputDir, edits)
}

// CountEdits is how many complete edits the journal holds. It writes nothing,
// so anyone may call it, holding the library or not.
func CountEdits(outputDir string) (int, error) {
	edits, _, err := parseDraft(outputDir)
	return len(edits), err
}

// parseDraft reads the journal; torn reports a last line that is cut short or
// missing its newline, which the next append would glue onto.
func parseDraft(outputDir string) (edits []Edit, torn bool, err error) {
	data, err := os.ReadFile(draftPath(outputDir))
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read review draft: %w", err)
	}
	if len(data) == 0 {
		return nil, false, nil
	}
	lines := bytes.Split(bytes.TrimRight(data, "\n"), []byte("\n"))
	for i, line := range lines {
		if len(line) == 0 {
			continue
		}
		var e Edit
		if err := json.Unmarshal(line, &e); err != nil {
			if i == len(lines)-1 {
				return edits, true, nil
			}
			return nil, false, fmt.Errorf("review draft line %d: %w", i+1, err)
		}
		edits = append(edits, e)
	}
	return edits, data[len(data)-1] != '\n', nil
}

// appendDraft records one edit and syncs it to disk before returning, so an
// edit on screen is an edit that survives a crash.
func appendDraft(outputDir string, e Edit) error {
	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encode review edit: %w", err)
	}
	_, statErr := os.Stat(draftPath(outputDir))
	f, err := os.OpenFile(draftPath(outputDir), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open review draft: %w", err)
	}
	w := bufio.NewWriter(f)
	w.Write(line)
	w.WriteByte('\n')
	if err := errors.Join(w.Flush(), f.Sync(), f.Close()); err != nil {
		return fmt.Errorf("write review draft: %w", err)
	}
	// the first edit creates the file: sync its folder entry too
	if os.IsNotExist(statErr) {
		if err := atomicfile.SyncDir(outputDir); err != nil {
			return fmt.Errorf("write review draft: %w", err)
		}
	}
	return nil
}

// writeDraft replaces the journal atomically (temp file + rename). No edits
// removes the file.
func writeDraft(outputDir string, edits []Edit) error {
	if len(edits) == 0 {
		return RemoveDraft(outputDir)
	}
	var buf bytes.Buffer
	for _, e := range edits {
		line, err := json.Marshal(e)
		if err != nil {
			return fmt.Errorf("encode review edit: %w", err)
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	tmp := draftPath(outputDir) + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return fmt.Errorf("write review draft: %w", err)
	}
	_, werr := f.Write(buf.Bytes())
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("write review draft: %w", err)
	}
	if err := os.Rename(tmp, draftPath(outputDir)); err != nil {
		return fmt.Errorf("write review draft: %w", err)
	}
	if err := atomicfile.SyncDir(outputDir); err != nil {
		return fmt.Errorf("write review draft: %w", err)
	}
	return nil
}

// RemoveDraft throws every unapplied edit away.
func RemoveDraft(outputDir string) error {
	if err := os.Remove(draftPath(outputDir)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove review draft: %w", err)
	}
	return nil
}

// Draft is a review session over one proposal: the base tree, the journal on
// disk, and base with the edits replayed. Live and replayed edits share one
// dispatch (applyEdit), so they can't disagree.
type Draft struct {
	dir   string
	base  []Node // the plan as the database holds it, never edited
	plan  string // planFingerprint(base), stamped on every edit
	edits []Edit
	tree  []Node // base with edits replayed
}

// ErrNothingToUndo is Undo on a draft with no edits left.
var ErrNothingToUndo = errors.New("nothing left to undo")

// OpenDraft reads the journal in outputDir and replays onto a copy of base the
// edits made on base. Edits made on another plan are dropped: a review still
// open when a copy applied the draft must not bring its edits back. Only the
// library's holder may call it (see readDraft).
func OpenDraft(outputDir string, base []Node) (*Draft, error) {
	journal, err := readDraft(outputDir)
	if err != nil {
		return nil, err
	}
	plan := planFingerprint(base)
	var edits []Edit
	adopted := false
	for _, e := range journal {
		// a release without fingerprints removed its draft with every re-plan
		// and copy: its edits were made on the plan the library holds
		if e.Plan == "" {
			e.Plan, adopted = plan, true
		}
		if e.Plan == plan {
			edits = append(edits, e)
		}
	}
	// the file holds what applies, and says on which plan: CountEdits counts
	// it, and an adopted edit never reaches a later plan
	if adopted || len(edits) < len(journal) {
		if err := writeDraft(outputDir, edits); err != nil {
			return nil, err
		}
	}
	return &Draft{dir: outputDir, base: base, plan: plan, edits: edits, tree: replay(cloneTree(base), edits)}, nil
}

// Tree is a copy of the plan with every edit applied, sorted by name; a later
// edit (a rename changes nodes in place) never reaches it.
func (d *Draft) Tree() []Node { return cloneTree(d.tree) }

// Edits are the journalled edits, in order.
func (d *Draft) Edits() []Edit { return slices.Clone(d.edits) }

// Outcome is what an applied edit did, for the reviewer's status line.
type Outcome struct {
	Name     string   // rename: the new name; merge: the survivor's name
	Parent   string   // merge: the common folder the survivor now sits under
	Names    []string // delete, flatten: the folders acted on, in order
	Focus    int64    // the folder the edit leaves in view: the renamed one, the merge's survivor
	Absorbed int      // flatten: subfolders folded in
	Merged   bool     // rename: onto a sibling's name, so the two were merged (Name is the survivor's)
}

// Apply runs one edit and journals it (synced) before returning. A refused edit
// changes nothing. After a failed journal write the draft is what the journal
// holds (see reload), with or without the edit.
func (d *Draft) Apply(e Edit) (Outcome, error) {
	tree, out, err := applyEdit(d.tree, e)
	if err != nil {
		return Outcome{}, err
	}
	e.Seq, e.Plan = len(d.edits)+1, d.plan
	if err := appendDraft(d.dir, e); err != nil {
		return Outcome{}, d.reload(err)
	}
	sortTree(tree)
	d.tree, d.edits = tree, append(d.edits, e)
	return out, nil
}

// Undo drops the last journalled edit and rebuilds the tree from base. Returns
// the edit undone. After a failed journal write the draft is what the journal
// holds (see reload).
func (d *Draft) Undo() (Edit, error) {
	n := len(d.edits)
	if n == 0 {
		return Edit{}, ErrNothingToUndo
	}
	if err := writeDraft(d.dir, d.edits[:n-1]); err != nil {
		return Edit{}, d.reload(err)
	}
	last := d.edits[n-1]
	d.edits = d.edits[:n-1]
	d.tree = replay(cloneTree(d.base), d.edits)
	return last, nil
}

// reload makes the draft what the journal holds after writeErr: a line may
// have landed before its sync failed, or a rename before its folder's sync
// did, and a copy applies what the journal holds, not what the screen shows.
// Unreadable, the draft keeps its edits from before the write. Returns
// writeErr, joined with the read's error.
func (d *Draft) reload(writeErr error) error {
	journal, err := readDraft(d.dir)
	if err != nil {
		d.tree = replay(cloneTree(d.base), d.edits)
		return errors.Join(writeErr, err)
	}
	var edits []Edit
	for _, e := range journal {
		if e.Plan == d.plan {
			edits = append(edits, e)
		}
	}
	d.edits, d.tree = edits, replay(cloneTree(d.base), edits)
	return writeErr
}

// Reset throws every edit away and goes back to base.
func (d *Draft) Reset() error {
	if err := RemoveDraft(d.dir); err != nil {
		return err
	}
	d.edits = nil
	d.tree = cloneTree(d.base)
	return nil
}

// applyEdit is the one place an Edit becomes a tree change. It validates
// before it touches the tree, so a refusal leaves tree as it was.
func applyEdit(tree []Node, e Edit) ([]Node, Outcome, error) {
	if e.Node == LeftOutID || slices.Contains(e.Nodes, LeftOutID) {
		return tree, Outcome{}, ErrLeftOutRow
	}
	switch e.Op {
	case OpRename:
		n := FindNode(tree, e.Node)
		switch {
		case n == nil:
			return tree, Outcome{}, fmt.Errorf("internal error locating folder %d", e.Node)
		case n.Fixed():
			return tree, Outcome{}, ErrFixedFolder
		case strings.TrimSpace(e.To) == "":
			return tree, Outcome{}, fmt.Errorf("a folder needs a name")
		}
		// cleaned here, not by the front end, so no name reaches the draft
		// that the copy's tree check would refuse ("..", "/", a reserved name)
		name := wspath.ToLibrary(wspath.SanitizeSegment(e.To))
		siblings := tree
		if parent := parentOf(tree, n.ID); parent != nil {
			siblings = parent.Children
		} else if _, err := SendToFolder(name); err != nil {
			// at the top, as a copy-as-is rule's folder: no year, no name the layout keeps
			return tree, Outcome{}, err
		}
		for _, sib := range siblings {
			if sib.ID != n.ID && nameKey(sib.Name) == nameKey(name) {
				// the copy would make them one folder anyway: they become one now, the sibling's name winning
				t, id, merged, parent, err := mergeNodes(tree, []int64{sib.ID, n.ID})
				return t, Outcome{Focus: id, Name: merged, Parent: parent, Merged: true}, err
			}
		}
		n.Name = name
		return tree, Outcome{Focus: n.ID, Name: n.Name}, nil
	case OpMerge:
		t, id, name, parent, err := mergeNodes(tree, e.Nodes)
		return t, Outcome{Focus: id, Name: name, Parent: parent}, err
	case OpDelete:
		t, names, err := deleteNodes(tree, e.Nodes)
		return t, Outcome{Names: names}, err
	case OpFlatten:
		t, absorbed, names, err := flattenNodes(tree, e.Nodes)
		return t, Outcome{Names: names, Absorbed: absorbed}, err
	}
	return tree, Outcome{}, fmt.Errorf("unknown review edit %q", e.Op)
}

// replay applies edits to tree in order. Idempotent: an edit naming missing
// folders or changing nothing is skipped, so a crash between ApplyDraft's
// commit and its RemoveDraft replays as a no-op.
func replay(tree []Node, edits []Edit) []Node {
	for _, e := range edits {
		// the anchor names a merge's result; without it this is a different merge
		if e.Op == OpMerge && (len(e.Nodes) == 0 || FindNode(tree, e.Nodes[0]) == nil) {
			continue
		}
		e.Nodes = present(tree, e.Nodes)
		if t, _, err := applyEdit(tree, e); err == nil {
			tree = t
		}
		sortTree(tree) // the review re-sorts after every edit; match its order
	}
	return tree
}

// present keeps the ids still in tree, in order.
func present(tree []Node, ids []int64) []int64 {
	var out []int64
	for _, id := range ids {
		if FindNode(tree, id) != nil {
			out = append(out, id)
		}
	}
	return out
}

// ApplyDraft writes the review's edits into the plan in one transaction, then
// removes the draft. Called by execute.Run before any transfer.
func ApplyDraft(ctx context.Context, database *db.DB, outputDir string) error {
	tree, err := BuildTree(ctx, database)
	if err != nil {
		return err
	}
	d, err := OpenDraft(outputDir, tree)
	if err != nil {
		return err
	}
	// no edits is the plan as it stands: nothing to confirm
	if len(tree) > 0 && len(d.edits) > 0 {
		if err := Confirm(ctx, database, d.Tree()); err != nil {
			return err
		}
	}
	return RemoveDraft(outputDir)
}

// PreviewDraft runs read against the plan with the draft applied, inside a
// transaction that is rolled back (dry runs).
func PreviewDraft(ctx context.Context, database *db.DB, outputDir string, read func(context.Context, *sqlx.Tx) error) error {
	tree, err := BuildTree(ctx, database)
	if err != nil {
		return err
	}
	d, err := OpenDraft(outputDir, tree)
	if err != nil {
		return err
	}
	waiting, err := LoadWaiting(ctx, database)
	if err != nil {
		return err
	}
	return database.Writer.DryRun(ctx, func(ctx context.Context, tx *sqlx.Tx) error {
		if len(tree) > 0 && len(d.edits) > 0 {
			if err := confirm(ctx, tx, waiting, d.Tree()); err != nil {
				return fmt.Errorf("apply review edits: %w", err)
			}
		}
		return read(ctx, tx)
	})
}
