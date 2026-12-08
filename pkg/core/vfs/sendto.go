package vfs

// Copy-as-is rules: every file under a saved source folder goes into one
// top-level library folder, its subfolders kept, past the layout.

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/jammutkarsh/wandersort/pkg/config"
	wspath "github.com/jammutkarsh/wandersort/pkg/path"
)

// LevelSendTo is the level of every folder a copy-as-is rule makes: its
// top-level folder and the subfolders below, bounds [{}]. Review may rename
// them; no rule-built file is routed into them.
const LevelSendTo = "sendto"

// SendToFolder is the top-level library folder a copy-as-is rule may name,
// from a folder's own name: cleaned as a review rename is, and refused when it
// is a path, a dot name, or a top-level folder the layout makes (a year,
// Unsorted, orphan).
func SendToFolder(name string) (string, error) {
	name = strings.TrimSpace(name)
	switch {
	case name == "":
		return "", &config.FolderRuleError{Reason: "a library folder needs a name"}
	case name == "." || name == ".." || strings.ContainsAny(name, `/\`):
		return "", &config.FolderRuleError{Reason: fmt.Sprintf("%q isn't one folder name", name)}
	}
	cleaned := wspath.ToLibrary(wspath.SanitizeSegment(name))
	if strings.Trim(cleaned, "0123456789") == "" {
		return "", &config.FolderRuleError{Reason: cleaned + " would sit among the year folders"}
	}
	if key := nameKey(cleaned); key == nameKey(fallbackDir) || key == nameKey(OrphanDir) {
		return "", &config.FolderRuleError{Reason: cleaned + " is a name WanderSort keeps for its own folders"}
	}
	return cleaned, nil
}

// CopyAsIs makes dir a folder copied into the library as it is, into a
// top-level folder named after it, replacing any other decision about dir. It
// returns the rule saved.
func CopyAsIs(s *config.Settings, r *wspath.Resolver, dir string) (config.FolderRule, error) {
	source, err := config.FolderSource(r, dir)
	if err != nil {
		return config.FolderRule{}, err
	}
	name, err := SendToFolder(path.Base(source))
	if err != nil {
		return config.FolderRule{}, fmt.Errorf("%s can't be copied as is: %w", r.Friendly(wspath.FromSourcePath(source)), err)
	}
	rule := config.FolderRule{Source: source, SendTo: name}
	s.PutFolderRule(rule)
	return rule, nil
}

// checkFolderRules refuses a rule whose folder is not a full path
// (Settings.CheckRuleFolders), and a copy-as-is rule whose library folder no
// front end cleaned: one SendToFolder would not give back as it is.
func checkFolderRules(s config.Settings) error {
	if err := s.CheckRuleFolders(); err != nil {
		return err
	}
	for _, r := range s.FolderRules {
		if r.SendTo == "" {
			continue // an ignore rule: the scanner's
		}
		name, err := SendToFolder(r.SendTo)
		if err == nil && name != r.SendTo {
			err = &config.FolderRuleError{Reason: fmt.Sprintf("%q is not a cleaned folder name (%q)", r.SendTo, name)}
		}
		if err != nil {
			return fmt.Errorf("folder rule for %s: %w", r.Source, err)
		}
	}
	return nil
}

// CopiedAsIsTo is where the files right in dir (canonical, source-path form)
// go under the copy-as-is rule covering it, the deepest winning: the library
// folder, then dir's subfolders below the rule's, cleaned ("Wallpapers/Phone");
// "" when no copy-as-is rule covers dir.
func CopiedAsIsTo(rules []config.FolderRule, dir string) string {
	sent := slices.DeleteFunc(slices.Clone(rules), func(r config.FolderRule) bool { return r.SendTo == "" })
	return strings.Join(sendToFor(dir, sent), "/")
}

// setAsideSent marks each master a copy-as-is rule covers with its folders and
// moves them after the rest, keeping order; it returns how many are not sent.
func setAsideSent(masters []masterFile, rules []config.FolderRule) int {
	if len(rules) == 0 {
		return len(masters)
	}
	for i := range masters {
		masters[i].sendTo = sendToFor(masters[i].FileDir, rules)
	}
	sent := func(m masterFile) bool { return len(m.sendTo) > 0 }
	slices.SortStableFunc(masters, func(a, b masterFile) int {
		switch {
		case !sent(a) && sent(b):
			return -1
		case sent(a) && !sent(b):
			return 1
		}
		return 0
	})
	if n := slices.IndexFunc(masters, sent); n >= 0 {
		return n
	}
	return len(masters)
}

// sendToFor is the folders the deepest rule whose source holds dir (both in
// source-path form) puts dir's files in: the rule's own, then dir's path below
// the source, each cleaned; nil when no rule holds dir.
func sendToFor(dir string, rules []config.FolderRule) []string {
	deepest, rule := -1, config.FolderRule{}
	for _, r := range rules {
		src := strings.TrimSuffix(r.Source, "/")
		if (dir == r.Source || strings.HasPrefix(dir, src+"/")) && len(src) > deepest {
			deepest, rule = len(src), r
		}
	}
	if deepest < 0 {
		return nil
	}
	folders := []string{rule.SendTo}
	for name := range strings.SplitSeq(dir[deepest:], "/") {
		if name != "" {
			folders = append(folders, wspath.SanitizeSegment(name))
		}
	}
	return folders
}
