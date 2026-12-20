package cli

import (
	"path"
	"slices"
	"strings"

	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/tui"
)

// settingsExamples renders the wizard's live tree previews and their paired description text.
type settingsExamples struct {
	rules     func() []string // the folder levels the answers so far stand for
	collapse  *bool
	mergeDays *bool
	dateOnly  *bool
	home      *string
}

func newSettingsExamples(rules func() []string, collapse, mergeDays, dateOnly *bool, home *string) *settingsExamples {
	return &settingsExamples{rules, collapse, mergeDays, dateOnly, home}
}

// has reports whether the answers so far include folder level rule.
func (e *settingsExamples) has(rule string) bool { return slices.Contains(e.rules(), rule) }

// previewRules is lead plus the ticked collapsible levels, so each example
// shows its own question.
func (e *settingsExamples) previewRules(lead ...string) []string {
	rules := append([]string{}, lead...)
	for _, r := range []string{vfs.RuleDevice, vfs.RuleOrientation, vfs.RuleMedia} {
		if e.has(r) {
			rules = append(rules, r)
		}
	}
	return rules
}

// homeTown is what the saved-place examples name; a stand-in until the user
// has typed a town, so the example is never blank (as vfs.ExampleSamples).
func (e *settingsExamples) homeTown() string {
	if t := strings.TrimSpace(*e.home); t != "" {
		city, _, _ := strings.Cut(t, ",")
		return city
	}
	return "Indore"
}

// example is the shared example files (vfs.ExampleSamples, which the Mac app's
// previews show too) laid out by cfg, as folders.
func (e *settingsExamples) example(cfg vfs.Config) string {
	var dirs []string
	for _, p := range vfs.PreviewPaths(cfg, vfs.ExampleSamples(e.homeTown())) {
		if dir := path.Dir(p); !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	return treeExample("", dirs...)
}

// Rules is the Rules field's own example.
func (e *settingsExamples) Rules() string {
	cfg := vfs.DefaultConfig()
	cfg.Rules = e.rules()
	cfg.CollapseLevels = false // always show every level, to demonstrate the order itself
	return e.example(cfg)
}

// collapsibleSelected is the camera, orientation and photo/video levels the
// answers so far include, in folder order.
func (e *settingsExamples) collapsibleSelected() []string {
	var levels []string
	for _, r := range []string{vfs.RuleDevice, vfs.RuleOrientation, vfs.RuleMedia} {
		if e.has(r) {
			levels = append(levels, r)
		}
	}
	return levels
}

// Collapse shows the example files, all from one camera, with the question's
// answer applied: on, they sit straight in their day; off, the camera,
// orientation and photo/video folders are made anyway. A layout with none of
// those levels borrows all three.
func (e *settingsExamples) Collapse() string {
	cfg := vfs.DefaultConfig()
	levels := e.collapsibleSelected()
	if len(levels) == 0 {
		levels = []string{vfs.RuleDevice, vfs.RuleOrientation, vfs.RuleMedia}
	}
	cfg.Rules = nil
	for _, r := range []string{vfs.RuleDate, vfs.RuleLocation} {
		if e.has(r) {
			cfg.Rules = append(cfg.Rules, r)
		}
	}
	cfg.Rules = append(cfg.Rules, levels...)
	cfg.CollapseLevels = *e.collapse
	return e.example(cfg)
}

// CollapseDescribe says what the question does; the answer does not change it.
func (e *settingsExamples) CollapseDescribe() string {
	d := "Leaves out a camera, portrait/landscape or photo/video folder that would hold every file in the library."
	if len(e.collapsibleSelected()) == 0 {
		d += " Your layout has none of these folders yet, so the example borrows them."
	}
	return d
}

// DateOnlyDescribe says what the question does; only the town's name follows the form.
func (e *settingsExamples) DateOnlyDescribe() string {
	return "Puts photos taken at home straight into their date folder. Without it they go in the " +
		e.homeTown() + " folder, like any trip."
}

func (e *settingsExamples) DateOnly() string {
	cfg := vfs.DefaultConfig()
	cfg.Rules = e.previewRules(vfs.RuleDate, vfs.RuleLocation)
	cfg.CollapseLevels = *e.collapse
	cfg.SavedPlacesDateOnly = *e.dateOnly
	return e.example(cfg)
}

// MergeDaysDescribe says what the question does; the answer does not change it.
func (e *settingsExamples) MergeDaysDescribe() string {
	return "Days in a row in one place share one folder. You can merge more folders in Organise."
}

func (e *settingsExamples) MergeDays() string {
	cfg := vfs.DefaultConfig()
	cfg.Rules = e.previewRules(vfs.RuleDate, vfs.RuleLocation)
	cfg.CollapseLevels = *e.collapse
	cfg.MergeSameLocationDays = *e.mergeDays
	return e.example(cfg)
}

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
