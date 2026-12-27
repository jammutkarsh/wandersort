package cli

import (
	"path"
	"slices"
	"strings"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/tui"
)

// settingsExamples renders the wizard's live tree previews and their paired description text.
type settingsExamples struct {
	answers func() config.Settings // the settings the answers so far make
}

// collapsible is the levels the "Skip folders" question can leave out.
var collapsible = []string{vfs.RuleDevice, vfs.RuleOrientation, vfs.RuleMedia}

// cfg is the layout every example starts from: all answers so far, as
// Session.PreviewExample would lay them out.
func (e *settingsExamples) cfg() vfs.Config {
	return vfs.ConfigFor(&config.Configuration{Settings: e.answers()})
}

// homeTown is what the saved-place examples name (vfs.ExampleHome).
func (e *settingsExamples) homeTown() string { return vfs.ExampleHome(e.answers().HomeTown) }

// example is the example files every front end shares (vfs.ExampleSamples) laid
// out by cfg, as folders.
func (e *settingsExamples) example(cfg vfs.Config) string {
	var dirs []string
	for _, p := range vfs.PreviewPaths(cfg, vfs.ExampleSamples(e.homeTown())) {
		if dir := path.Dir(p); !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	slices.Sort(dirs) // by name, as Organise and Session.PreviewExample list folders
	return treeExample("", dirs...)
}

// Rules is the layout question's example. Every level shows, even one the
// answers leave out for holding every file, or picking it would change nothing.
func (e *settingsExamples) Rules() string {
	cfg := e.cfg()
	cfg.CollapseLevels = false
	return e.example(cfg)
}

// borrows reports whether the layout has no level the "Skip folders" question
// is about, so its example adds them all.
func (e *settingsExamples) borrows() bool {
	return !slices.ContainsFunc(e.cfg().Rules, func(r string) bool { return slices.Contains(collapsible, r) })
}

// Collapse shows the example files, all from one camera: on, they sit straight
// in their day; off, the camera, orientation and photo/video folders are made
// anyway.
func (e *settingsExamples) Collapse() string {
	cfg := e.cfg()
	if e.borrows() {
		cfg.Rules = slices.Concat(cfg.Rules, collapsible)
	}
	return e.example(cfg)
}

// CollapseDescribe says what the question does; the answer does not change it.
func (e *settingsExamples) CollapseDescribe() string {
	d := "Leaves out a camera, portrait/landscape or photo/video folder that would hold every file in the library."
	if e.borrows() {
		d += " Your layout has none of these folders yet, so the example borrows them."
	}
	return d
}

// DateOnlyDescribe says what the question does; only the town's name follows the form.
func (e *settingsExamples) DateOnlyDescribe() string {
	return "Puts photos taken at home straight into their date folder. Without it they go in the " +
		e.homeTown() + " folder, like any trip."
}

func (e *settingsExamples) DateOnly() string { return e.example(e.cfg()) }

// MergeDaysDescribe says what the question does; the answer does not change it.
func (e *settingsExamples) MergeDaysDescribe() string {
	return "Puts a trip away from your home town, its stops too, in one folder named after the main place. " +
		"It ends with a photo at home, or after three days without any. " +
		"With days in the layout it is one range of days, and a day with other photos too keeps its own folder. " +
		"With no home town set, days in a row in one place share a folder. You can merge more folders in Organise."
}

func (e *settingsExamples) MergeDays() string { return e.example(e.cfg()) }

// treeExample renders slash paths as the same guided tree the review screen
// draws, shared prefixes folded together
func treeExample(note string, paths ...string) string {
	type node struct {
		name string
		kids []*node
	}
	root := &node{}
	for _, p := range paths {
		cur := root
		for seg := range strings.SplitSeq(p, "/") {
			var next *node
			for _, k := range cur.kids {
				if k.name == seg {
					next = k
					break
				}
			}
			if next == nil {
				next = &node{name: seg}
				cur.kids = append(cur.kids, next)
			}
			cur = next
		}
	}
	var names []string
	var depths []int
	var walk func(nodes []*node, depth int)
	walk = func(nodes []*node, depth int) {
		for _, n := range nodes {
			names = append(names, n.name)
			depths = append(depths, depth)
			walk(n.kids, depth+1)
		}
	}
	walk(root.kids, 0)

	guides := tui.Guides(depths)
	var b strings.Builder
	for i, name := range names {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(guides[i])
		b.WriteString(name)
	}
	if note != "" {
		b.WriteString("\n\n")
		b.WriteString(note)
	}
	return b.String()
}
