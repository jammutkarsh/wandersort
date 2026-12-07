package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/human"
	"github.com/jammutkarsh/wandersort/pkg/install"
	"github.com/jammutkarsh/wandersort/pkg/location"
	"github.com/jammutkarsh/wandersort/pkg/path"
	"github.com/jammutkarsh/wandersort/pkg/tui"
)

// customLayout is the layout choice that opens the full rule list.
const customLayout = "Custom…"

// layoutChoice is the option for rules: a ready-made layout's name (no rules =
// the first), or customLayout.
func layoutChoice(rules []string) string {
	if len(rules) == 0 {
		return layoutName(vfs.Layouts()[0], " › ")
	}
	for _, l := range vfs.Layouts() {
		if slices.Equal(l, rules) {
			return layoutName(l, " › ")
		}
	}
	return customLayout
}

// layoutLabel is how the settings list shows a rule list: the folders it makes.
func layoutLabel(rules []string) string {
	if c := layoutChoice(rules); c != customLayout {
		return c
	}
	return layoutName(rules, " › ")
}

// settingsForm is one edit of a library's settings, built fresh so leaving without saving changes nothing.
type settingsForm struct {
	ctx      context.Context
	a        *app
	geonames func() (*location.Resolver, error)
	paths    *path.Resolver

	// base is the settings this edit started from; a save changes only what
	// the form asks about, so folders sent elsewhere stay as they are
	base config.Settings

	rulesField *tui.Field
	// keptField ticks each ignored folder that stays ignored
	keptField *tui.Field
	ex        *settingsExamples

	out                           string
	layout                        string
	home                          string
	ignore                        string // a folder to ignore, as typed
	collapse, dateOnly, mergeDays bool
}

func (a *app) newSettingsForm(ctx context.Context, geonames func() (*location.Resolver, error)) *settingsForm {
	s := a.shownSettings()
	paths := path.New()
	f := &settingsForm{
		a: a, ctx: ctx, geonames: geonames, paths: paths, base: s,
		// prefilled with the last library, or the default one
		out:      paths.RelativeToHome(a.OutputDir()),
		layout:   layoutChoice(s.Rules),
		collapse: s.CollapseLevels, dateOnly: s.SavedPlacesDateOnly, mergeDays: s.MergeSameLocationDays,
		home: s.HomeTown,
	}
	custom := s.Rules
	if len(custom) == 0 || slices.Equal(custom, []string{vfs.RuleNone}) {
		custom = vfs.DefaultConfig().Rules
	}
	selected := map[string]bool{}
	for _, r := range custom {
		selected[ruleNames[r]] = true
	}
	var options []string
	for _, r := range vfs.RuleOrder() {
		options = append(options, ruleNames[r])
	}
	f.rulesField = &tui.Field{
		Kind:        tui.FieldMultiSelect,
		Title:       "Which folders inside each month?",
		Options:     options,
		Selected:    selected,
		Description: "Tick the folders to make, top to bottom.",
		Skip:        func() bool { return f.layout != customLayout },
	}
	f.ex = newSettingsExamples(f.rules, &f.collapse, &f.mergeDays, &f.dateOnly, &f.home)
	f.rulesField.Example = f.ex.Rules

	var ignored []string
	kept := map[string]bool{}
	for _, folder := range s.IgnoredFolders() {
		shown := paths.Friendly(path.FromSourcePath(folder))
		ignored = append(ignored, shown)
		kept[shown] = true
	}
	f.keptField = &tui.Field{
		Kind:        tui.FieldMultiSelect,
		Title:       "Which folders stay ignored?",
		Description: "Untick a folder to scan it again.",
		Options:     ignored,
		Selected:    kept,
	}
	return f
}

// rules is the folder levels the form's answers stand for.
func (f *settingsForm) rules() []string {
	for _, l := range vfs.Layouts() {
		if f.layout == layoutName(l, " › ") {
			return l
		}
	}
	return vfs.CustomLayout(func(rule string) bool { return f.rulesField.Selected[ruleNames[rule]] })
}

// typedDir is the folder typed, pasted or dropped into a folder field.
func (f *settingsForm) typedDir(typed string) string {
	if dirs := f.paths.Dropped(typed); len(dirs) == 1 {
		return dirs[0]
	}
	return f.paths.ExpandPath(strings.TrimSpace(typed))
}

func (f *settingsForm) libraryField() *tui.Field {
	homeDir := f.paths.HomeDir
	// recently used libraries first, then common locations whose parent exists
	var suggestions []string
	for _, dir := range f.a.Configuration().History() {
		suggestions = append(suggestions, f.paths.RelativeToHome(dir))
	}
	for _, c := range []string{
		filepath.Join(homeDir, "Pictures", "WanderSort"),
		filepath.Join(homeDir, config.DefaultLibrary),
	} {
		rel := f.paths.RelativeToHome(c)
		if st, err := os.Stat(filepath.Dir(c)); err == nil && st.IsDir() && !slices.Contains(suggestions, rel) {
			suggestions = append(suggestions, rel)
		}
	}
	return &tui.Field{
		Kind:        tui.FieldInput,
		Title:       "Which library?",
		Description: "Drop a folder here, or type its path. An empty folder starts a new library.",
		Value:       &f.out,
		Suggest: func(typed string) []string {
			if strings.TrimSpace(typed) == "" {
				return suggestions
			}
			return config.SuggestDirs(f.paths, typed)
		},
		Validator: func(s string) error {
			return config.CheckLibrary(f.typedDir(s))
		},
	}
}

func (f *settingsForm) layoutFields() []*tui.Field {
	var options []string
	for _, l := range vfs.Layouts() {
		options = append(options, layoutName(l, " › "))
	}
	options = append(options, customLayout)
	return []*tui.Field{{
		Kind:        tui.FieldSelect,
		Title:       "How should folders be laid out?",
		Description: "You can change this later. Files already copied stay where they are.",
		Options:     options,
		Recommended: layoutChoice(nil),
		Value:       &f.layout,
		Example:     f.ex.Rules,
	}, f.rulesField}
}

// townField is a town input that completes from the locationDB.
func (f *settingsForm) townField(title, description string, value *string) *tui.Field {
	return &tui.Field{
		Kind: tui.FieldInput, Title: title, Description: description,
		Placeholder: "a town, or enter to skip",
		Value:       value,
		Validator:   f.validateTown,
		Suggest: func(typed string) []string {
			typed = strings.TrimSpace(typed)
			resolver, err := f.geonames()
			if len(typed) < 2 || err != nil {
				return nil
			}
			return resolver.SuggestNames(f.ctx, typed, 6)
		},
	}
}

func (f *settingsForm) homeField() *tui.Field {
	return f.townField("Where's home?",
		"Your home town, so everyday photos there don't get a town folder. Optional.", &f.home)
}

func (f *settingsForm) fineTuning() *tui.Field {
	return &tui.Field{
		Kind:  tui.FieldGroup,
		Title: extraOptions,
		Subs: []*tui.Field{
			{
				Kind: tui.FieldConfirm, Title: "Skip folders",
				Describe: f.ex.CollapseDescribe, BoolValue: &f.collapse, Example: f.ex.Collapse,
			},
			{
				Kind: tui.FieldConfirm, Title: "No home town folder",
				Describe: f.ex.DateOnlyDescribe, BoolValue: &f.dateOnly, Example: f.ex.DateOnly,
			},
			{
				Kind: tui.FieldConfirm, Title: "One folder per trip",
				Describe: f.ex.MergeDaysDescribe, BoolValue: &f.mergeDays, Example: f.ex.MergeDays,
			},
		},
	}
}

// ignoredFields untick ignored folders, when there are any, and add one.
func (f *settingsForm) ignoredFields() []*tui.Field {
	add := &tui.Field{
		Kind:  tui.FieldInput,
		Title: "Which folder to ignore?",
		Description: "WanderSort never scans it or anything inside it. Files already found there leave on the next add. " +
			"Drop a folder here, or type its path.",
		Placeholder: "a folder, or enter to skip",
		Value:       &f.ignore,
		Suggest:     func(typed string) []string { return config.SuggestDirs(f.paths, typed) },
		Validator: func(typed string) error {
			if strings.TrimSpace(typed) == "" {
				return nil
			}
			var check config.Settings
			return check.IgnoreFolder(f.paths, f.typedDir(typed))
		},
	}
	if len(f.keptField.Options) == 0 {
		return []*tui.Field{add}
	}
	return []*tui.Field{f.keptField, add}
}

// validateTown rejects a typo, or any town while the location database
// downloads (see install.CheckTown).
func (f *settingsForm) validateTown(s string) error {
	return install.CheckTown(f.ctx, s, f.geonames)
}

// save hands the answers to the shell, which saves them into the library.
func (f *settingsForm) save() error {
	resolver, _ := f.geonames() // none: the typed town is kept as typed
	s := f.base
	s.Rules = f.rules()
	s.CollapseLevels, s.SavedPlacesDateOnly, s.MergeSameLocationDays = f.collapse, f.dateOnly, f.mergeDays
	home, err := resolver.TownName(f.ctx, f.home)
	if err != nil {
		return err
	}
	s.SetHome(home)
	f.a.settingsToSave = &s
	return nil
}

// saveIgnored hands over the settings with only the ignored folders changed,
// so the plan and its review edits stay.
func (f *settingsForm) saveIgnored() error {
	s := f.base
	for _, folder := range f.base.IgnoredFolders() {
		if !f.keptField.Selected[f.paths.Friendly(path.FromSourcePath(folder))] {
			s.StopIgnoring(folder)
		}
	}
	if strings.TrimSpace(f.ignore) != "" {
		if err := s.IgnoreFolder(f.paths, f.typedDir(f.ignore)); err != nil {
			return err
		}
	}
	f.a.settingsToSave = &s
	return nil
}

// settingsRows is an open library's settings, one row each; every edit starts from the saved settings.
func (a *app) settingsRows(ctx context.Context, geonames func() (*location.Resolver, error)) func() []tui.SettingRow {
	edit := func(fields func(*settingsForm) []*tui.Field) func() ([]*tui.Field, func() error) {
		return func() ([]*tui.Field, func() error) {
			f := a.newSettingsForm(ctx, geonames)
			return fields(f), f.save
		}
	}
	return func() []tui.SettingRow {
		s := a.shownSettings()
		orNotSet := func(v string) string {
			if v == "" {
				return "not set"
			}
			return v
		}
		toggles := []bool{s.CollapseLevels, s.SavedPlacesDateOnly, s.MergeSameLocationDays}
		on := 0
		for _, b := range toggles {
			if b {
				on++
			}
		}
		tuning := fmt.Sprintf("%d of %d on", on, len(toggles))
		if on == len(toggles) {
			tuning = "all on"
		}
		ignored := "none"
		if n := len(s.IgnoredFolders()); n > 0 {
			ignored = human.Plural(n, "folder", "folders")
		}
		return []tui.SettingRow{
			{Label: "Library folder", Value: path.New().Friendly(a.OutputDir()), Edit: func() ([]*tui.Field, func() error) {
				f := a.newSettingsForm(ctx, geonames)
				return []*tui.Field{f.libraryField()}, func() error {
					return a.Switch(ctx, f.typedDir(f.out))
				}
			}},
			{Label: "Folder layout", Value: layoutLabel(s.Rules), Edit: edit((*settingsForm).layoutFields)},
			{Label: "Home", Value: orNotSet(s.HomeTown), Edit: edit(func(f *settingsForm) []*tui.Field { return []*tui.Field{f.homeField()} })},
			{Label: extraOptions, Value: tuning, Edit: edit(func(f *settingsForm) []*tui.Field { return []*tui.Field{f.fineTuning()} })},
			{Label: "Ignored folders", Value: ignored, Edit: func() ([]*tui.Field, func() error) {
				f := a.newSettingsForm(ctx, geonames)
				return f.ignoredFields(), f.saveIgnored
			}},
		}
	}
}

// extraOptions names the settings row and screen of the three on/off choices.
const extraOptions = "Extra options"

// ruleNames is how each folder level reads, in a layout and as a choice.
var ruleNames = map[string]string{
	vfs.RuleDate:        "Day",
	vfs.RuleLocation:    "Place",
	vfs.RuleDevice:      "Camera",
	vfs.RuleOrientation: "Portrait or landscape",
	vfs.RuleMedia:       "Photo or video",
}

// layoutName spells a library's folder levels, Year and Month first.
func layoutName(rules []string, sep string) string {
	parts := []string{"Year", "Month"}
	for _, r := range rules {
		if n, ok := ruleNames[r]; ok {
			parts = append(parts, n)
		}
	}
	return strings.Join(parts, sep)
}
