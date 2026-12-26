package review

import (
	"context"

	"github.com/jammutkarsh/wandersort/pkg/core/library"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/explain"
	"github.com/jammutkarsh/wandersort/pkg/location"
	"github.com/jammutkarsh/wandersort/pkg/logger"
	"github.com/jammutkarsh/wandersort/pkg/tui"
)

// Options is everything the review needs. Resolver may be nil (no rename
// completion). Draft holds the plan plus the edits so far.
type Options struct {
	Review *library.Review
	Log    logger.Logger
}

// Screen returns the review as a shell tab; it writes only the draft, which `wandersort copy` applies.
func Screen(ctx context.Context, o Options) tui.Tab {
	m := newModel(o.Review, ctx, o.Review.Peek, o.Review.Resolver, o.Review.Labels, o.Review.Folders, o.Log)
	m.orphans, m.leftOut = o.Review.Orphans, o.Review.LeftOut.FileCount
	return m
}

// editor is what the screen edits: a library.Review, or a bare vfs.Draft in tests.
type editor interface {
	Tree() []vfs.Node
	Edits() []vfs.Edit
	Apply(vfs.Edit) (vfs.Outcome, error)
	Undo() (vfs.Edit, error)
	Reset() error
}

// Busy is never true for the review: it reads a plan and writes a journal,
// with nothing in flight the container has to wait for.
func (m Model) Busy() bool { return false }

// Nested reports a rename, a selection, the key list or a question up: esc closes it.
func (m Model) Nested() bool { return m.editing || m.visualMode || m.showHelp || m.ask != nil }

/* --- bubbletea model --- */

// reviewRow is one visible line of the hierarchy: a node at its depth. parent
// is nil for top-level (Year) rows.
type reviewRow struct {
	node   *vfs.Node
	parent *vfs.Node
	// guide is the drawn tree prefix ("│  ├─ "), precomputed here because a row
	// can't tell whether it's a last child from its depth alone.
	guide string
	depth int
	// isNew: the copy creates this folder; nothing is at its path in the library yet
	isNew bool
}

// flattenTree lays the tree out as rows, top to bottom (guides filled later by
// buildRows). A row is new when library, the folders already copied into,
// lacks its path; a nil library (unread) marks nothing.
func flattenTree(nodes []vfs.Node, depth int, parent *vfs.Node, dir string, library map[string]bool) []*reviewRow {
	var rows []*reviewRow
	for i := range nodes {
		p := nodes[i].Name
		if dir != "" {
			p = dir + "/" + p
		}
		rows = append(rows, &reviewRow{node: &nodes[i], parent: parent, depth: depth, isNew: library != nil && !library[p]})
		rows = append(rows, flattenTree(nodes[i].Children, depth+1, &nodes[i], p, library)...)
	}
	return rows
}

// buildRows flattens tree and fills each row's box-drawing guide, which needs
// every row to exist first.
func buildRows(tree []vfs.Node, library map[string]bool) []*reviewRow {
	rows := flattenTree(tree, 0, nil, "", library)
	depths := make([]int, len(rows))
	for i, r := range rows {
		depths[i] = r.depth
	}
	guides := tui.Guides(depths)
	for i, r := range rows {
		r.guide = guides[i]
	}
	return rows
}

type Model struct {
	ctx context.Context
	log logger.Logger

	previewErr error
	peek       peeker
	resolver   *location.Resolver
	ask        *tui.Ask // [ctrl+r]'s full-screen question
	// draft owns the base plan, the journal and the tree they make
	draft editor
	// orphans is how many sidecars go to the orphan folder, outside the tree
	orphans int
	// leftOut is how many files are left out of the plan, in no folder of it
	leftOut int

	// library is the folders already copied into, by path; rows outside it are new
	library map[string]bool

	input string

	statusMsg string
	rows      []*reviewRow

	// Rename autocomplete. Both sources are fetched up front and filtered in
	// memory per keystroke, so typing never hits the DB.
	suggestions []location.Suggestion
	geoCands    []location.Candidate // refetched only by [r] and ctrl+e
	labels      []string             // confirmed names, loaded once at startup
	spin        spinner.Model
	cursor      int
	offset      int // first visible row (scroll position)
	height      int
	width       int
	suggCursor  int     // ↑/↓-picked suggestion; -1 = none picked
	radiusDelta float64 // live search width; ctrl+e widens it

	visualAnchor int
	editing      bool

	// Structural edits: [space] selects, [m] merges, [f] flattens, [x] deletes.
	visualMode  bool
	showHelp    bool // [?] — full-screen key reference; any key closes it
	statusIsErr bool // rejection, not confirmation: rendered in a warning colour
	statusUndo  bool // an edit landed: the line offers [u]

	// async preview copy ([p])
	previewing bool
}

func newModel(draft editor, ctx context.Context, peek peeker, resolver *location.Resolver, labels []string, library map[string]bool, log logger.Logger) Model {
	// same spinner the scan and install screens run
	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sp.Style = lipgloss.NewStyle().Foreground(tui.Primary)
	m := Model{
		spin:       sp,
		suggCursor: -1,
		draft:      draft,
		ctx:        ctx,
		peek:       peek,
		resolver:   resolver,
		labels:     labels,
		library:    library,
		log:        log,
	}
	m.rows = buildRows(draft.Tree(), m.library)
	return m
}

// reset is [R]: throw the draft away and show the plan as proposed. The
// database is untouched — it never held the edits.
func (m Model) reset() Model {
	if err := m.draft.Reset(); err != nil {
		m.statusMsg, m.statusIsErr = explain.Error(err), true
		return m
	}
	m.cursor, m.offset = 0, 0
	m.visualMode = false
	m.reflow()
	m.statusMsg, m.statusIsErr = "all edits undone", false
	return m
}

func (m Model) Init() tea.Cmd { return nil }

// visibleRows is how many tree lines fit between the measured header and
// footer.
func (m Model) visibleRows() int {
	return max(m.height-lipgloss.Height(m.header())-lipgloss.Height(m.footer()), 1)
}

// wrapDim renders dimmed text word-wrapped to the terminal width.
func (m Model) wrapDim(s string) string {
	// no WindowSizeMsg yet: render unwrapped rather than to nothing
	if m.width <= 0 {
		return tui.DimText.Render(s)
	}
	return tui.DimText.Width(m.width).Render(s)
}

// reflow rebuilds the row list after a tree edit (rename, merge, flatten, delete, undo).
func (m *Model) reflow() {
	m.rows = buildRows(m.draft.Tree(), m.library)
	m.cursor = min(m.cursor, len(m.rows)-1) // the tree may have shrunk
}

// jumpSameDepth moves the cursor to the next ([n]) or previous ([N]) row at
// the cursor's depth.
func (m *Model) jumpSameDepth(step int) {
	depth := m.rows[m.cursor].depth
	// crosses into other branches by design: that is what lets [space][→][→] select
	// one level across several months. Stops at the ends, never wraps.
	for i := m.cursor + step; i >= 0 && i < len(m.rows); i += step {
		if m.rows[i].depth == depth {
			m.cursor = i
			m.statusMsg, m.statusIsErr = "", false
			return
		}
	}
	m.statusMsg, m.statusIsErr = "no more folders at this level", true
}

// focusNode puts the cursor on a node by ID.
func (m *Model) focusNode(id int64) {
	for i, r := range m.rows {
		if r.node.ID == id {
			m.cursor = i
			return
		}
	}
}

// scrollIntoView keeps the cursor inside the visible window.
func (m *Model) scrollIntoView() {
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+m.visibleRows() {
		m.offset = m.cursor - m.visibleRows() + 1
	}
}
