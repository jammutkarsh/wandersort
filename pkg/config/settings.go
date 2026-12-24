package config

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/jammutkarsh/wandersort/pkg/db"
	"github.com/jammutkarsh/wandersort/pkg/path"
)

// Settings shape a library's folders. They live in the library's own
// database, so a library keeps the rules it was organized under. Stored as one
// JSON value: a new setting is a field here plus its default.
type Settings struct {
	// HomeTown and WorkTown are the user's everyday places as saved ("" =
	// none); both are anchored the same way.
	HomeTown string `json:"homeTown"`
	WorkTown string `json:"workTown"`
	// Rules are the ordered folder levels below Year/Month; empty keeps the
	// default pair. See vfs.Rule* for the names.
	Rules                 []string `json:"rules"`
	CollapseLevels        bool     `json:"collapseLevels"`
	SavedPlacesDateOnly   bool     `json:"savedPlacesDateOnly"`
	MergeSameLocationDays bool     `json:"mergeSameLocationDays"`
	// FolderRules are decisions about source folders, one per folder.
	FolderRules []FolderRule `json:"folderRules,omitempty"`
}

// FolderRule is a saved decision about one source folder and everything below it.
type FolderRule struct {
	// Source is the folder: absolute, canonical, in source-path form.
	Source string `json:"source"`
	// SendTo is the library folder its files go to; "" means the folder is ignored and never scanned.
	SendTo string `json:"sendTo,omitempty"`
}

// FolderRuleError refuses a folder rule, saying why in words a person reads.
type FolderRuleError struct{ Reason string }

func (e *FolderRuleError) Error() string { return e.Reason }

// CheckRuleFolders refuses a folder rule whose folder is not a full, clean
// path in source-path form, as FolderSource gives it: an empty or relative one
// would match files already in the library, whose records hold library paths.
func (s Settings) CheckRuleFolders() error {
	for _, r := range s.FolderRules {
		native := path.FromSourcePath(r.Source)
		// slash-rooted counts on Windows too: it can't name a library path either
		full := strings.HasPrefix(r.Source, "/") || filepath.IsAbs(native)
		if r.Source == "" || !full || filepath.Clean(native) != native {
			return &FolderRuleError{fmt.Sprintf("a folder rule needs the folder's full path, not %q", r.Source)}
		}
	}
	return nil
}

// DefaultSettings is what a brand-new library starts from.
func DefaultSettings() Settings {
	return Settings{
		CollapseLevels:        true,
		SavedPlacesDateOnly:   true,
		MergeSameLocationDays: true,
	}
}

// SetHome makes town the home; work is off for now, so it is the same place.
func (s *Settings) SetHome(town string) { s.HomeTown, s.WorkTown = town, town }

// SavedPlaces is the distinct, non-empty everyday places to anchor.
func (s Settings) SavedPlaces() []string {
	var places []string
	for _, p := range []string{s.HomeTown, s.WorkTown} {
		if p != "" && (len(places) == 0 || places[0] != p) {
			places = append(places, p)
		}
	}
	return places
}

// Equal reports whether two settings are the same in every field.
func (s Settings) Equal(o Settings) bool {
	a, errA := json.Marshal(s, json.Deterministic(true))
	b, errB := json.Marshal(o, json.Deterministic(true))
	return errA == nil && errB == nil && bytes.Equal(a, b)
}

// SamePlan reports whether s and o differ at most in their folder rules, which
// the next scan sorts by: saving them changes no plan (SaveFolderRules).
func (s Settings) SamePlan(o Settings) bool {
	s.FolderRules, o.FolderRules = nil, nil
	return s.Equal(o)
}

// IgnoredFolders is every folder no scan walks into, in source-path form.
func (s Settings) IgnoredFolders() []string {
	var folders []string
	for _, r := range s.FolderRules {
		if r.SendTo == "" {
			folders = append(folders, r.Source)
		}
	}
	return folders
}

// IgnoredFolder is the ignored folder that is dir or holds it; dir is canonical.
func (s Settings) IgnoredFolder(dir string) (string, bool) {
	dir = path.ToSourcePath(dir)
	for _, r := range s.FolderRules {
		// trimming the separator first makes "/" the prefix of every folder
		if r.SendTo == "" && (dir == r.Source || strings.HasPrefix(dir, strings.TrimSuffix(r.Source, "/")+"/")) {
			return r.Source, true
		}
	}
	return "", false
}

// IgnoreFolder makes dir a folder no scan walks into (see Decide), and
// returns the rule saved.
func (s *Settings) IgnoreFolder(r *path.Resolver, dir string) (FolderRule, error) {
	return s.Decide(r, dir, "")
}

// Decide makes sendTo ("" for ignore) the one decision about dir's folder,
// the latest replacing any other, under every spelling it is saved under. A
// folder with a rule already keeps the spelling that rule was saved under
// (files recorded under it match it); a new rule takes the folder canonical
// (FolderSource). It looks at dir's folder on disk: call it off a UI
// goroutine.
func (s *Settings) Decide(r *path.Resolver, dir, sendTo string) (FolderRule, error) {
	source, err := FolderSource(r, dir)
	if err != nil {
		return FolderRule{}, err
	}
	if was, ok := s.FolderRuleOf(r, dir); ok {
		source = was.Source
	}
	s.DropFolderRule(r, dir)
	rule := FolderRule{Source: source, SendTo: sendTo}
	s.PutFolderRule(rule)
	return rule, nil
}

// FolderRuleOf is the rule deciding about dir's folder, under whichever
// spelling it was saved: dir's own, or one that is the same folder on disk
// now (a rename in letter case); the first, if two spellings of it are saved.
// Only rules spelled like dir but for letter case are looked up on disk; call
// it off a UI goroutine.
func (s Settings) FolderRuleOf(r *path.Resolver, dir string) (FolderRule, bool) {
	rules := s.rulesOf(r, dir)
	if len(rules) == 0 {
		return FolderRule{}, false
	}
	return rules[0], true
}

// rulesOf is every rule naming dir's folder, under any spelling, in order.
func (s Settings) rulesOf(r *path.Resolver, dir string) []FolderRule {
	want := path.ToSourcePath(dir)
	if source, err := FolderSource(r, dir); err == nil {
		want = source
	}
	var rules []FolderRule
	for _, rule := range s.FolderRules {
		switch {
		case rule.Source == want || rule.Source == path.ToSourcePath(dir):
			rules = append(rules, rule)
		case strings.EqualFold(rule.Source, want):
			if now, err := FolderSource(r, path.FromSourcePath(rule.Source)); err == nil && now == want {
				rules = append(rules, rule)
			}
		}
	}
	return rules
}

// FolderSource is the folder dir as a rule stores it: canonical (symlinks
// resolved, on-disk spelling), in source-path form.
func FolderSource(r *path.Resolver, dir string) (string, error) {
	canonical, err := r.RealPath(dir)
	if err != nil {
		return "", err
	}
	isDir, err := r.IsDirectory(canonical)
	if err != nil {
		return "", err
	}
	if !isDir {
		return "", fmt.Errorf("%s: %w", r.Friendly(canonical), path.ErrNotDirectory)
	}
	return path.ToSourcePath(canonical), nil
}

// Spell is a folder as a rule stores it (FolderSource), looked up on disk; a
// test's stub may block, as a hung network share does.
type Spell func(dir string) (string, error)

// DiskSpelling is Spell on this computer.
func DiskSpelling(dir string) (string, error) { return FolderSource(path.New(), dir) }

// LookBudget bounds how long a look at folders on disk is waited for (see
// WithinBudget, Resolved): a hung network share costs at most this.
const LookBudget = 3 * time.Second

// ErrNoAnswer is a folder that didn't answer within LookBudget.
var ErrNoAnswer = errors.New("a folder didn't answer; its drive may be hung or unplugged")

// WithinBudget runs work, which may look at folders on disk, and gives up on
// it after LookBudget (ErrNoAnswer) or once ctx ends (its error): a hung network share
// never holds the caller. Work given up on finishes unobserved, so it must
// write only what nobody reads once this returns.
func WithinBudget(ctx context.Context, work func() error) error {
	waiting, stop := context.WithTimeout(ctx, LookBudget)
	defer stop()
	done := make(chan error, 1)
	// ponytail: work stuck on a hung share keeps its goroutine until the share
	// answers; nothing waits for it, and its answer is dropped
	go func() {
		// a panic here would end the process with the terminal left raw
		defer func() {
			if p := recover(); p != nil {
				done <- fmt.Errorf("looking at a folder failed: %v", p)
			}
		}()
		done <- work()
	}()
	select {
	case err := <-done:
		return err
	case <-waiting.Done():
		if err := ctx.Err(); err != nil {
			return err // the caller stopped: say so, not that the folder didn't answer
		}
		return ErrNoAnswer
	}
}

// Resolved is s with each folder rule also under every other spelling of its
// folder a scan, plan or copy meets: as the drive spells it now (another
// letter case after a rename, on a drive that folds case), and as the library
// recorded files under it (database may be nil). Read it, never save it.
// Every rule's folder is looked at at once, given LookBudget and none once ctx
// ends: one that doesn't answer (a hung network share) takes every spelling
// recorded for it, unchecked, and costs the others nothing.
func (s Settings) Resolved(ctx context.Context, database *db.DB, spell Spell) Settings {
	var recorded []string
	if database != nil && len(s.FolderRules) > 0 {
		// one read for every rule: the folders files were recorded in
		if err := database.SQL.SelectContext(ctx, &recorded,
			`SELECT DISTINCT file_dir FROM file_registry WHERE placed = 0`); err != nil {
			recorded = nil
		}
	}
	looking, stop := context.WithTimeout(ctx, LookBudget)
	defer stop()
	look := func(dir string) (string, error) {
		answer := make(chan string, 1) // the look's own: never read once given up on
		if err := WithinBudget(looking, func() error {
			spelling, err := spell(dir)
			answer <- spelling
			return err
		}); err != nil {
			return "", err
		}
		return <-answer, nil
	}
	extra := make([][]string, len(s.FolderRules))
	var looks sync.WaitGroup
	for i, rule := range s.FolderRules {
		looks.Go(func() {
			now, err := look(path.FromSourcePath(rule.Source))
			if errors.Is(err, ErrNoAnswer) || errors.Is(err, context.DeadlineExceeded) {
				// unchecked: matching too much keeps a folder out until it answers
				// (the next scan or copy tries again); too little copies an ignored
				// file into the library for good
				extra[i] = otherSpellings(recorded, rule.Source)
				return
			}
			if err != nil {
				return
			}
			found := []string{now}
			for _, other := range otherSpellings(recorded, rule.Source) {
				if same, err := look(path.FromSourcePath(other)); err == nil && same == now {
					found = append(found, other)
				}
			}
			extra[i] = found
		})
	}
	looks.Wait() // each look gives up by the deadline
	rules := make([]FolderRule, 0, len(s.FolderRules))
	for i, rule := range s.FolderRules {
		rules = append(rules, rule)
		for _, other := range extra[i] {
			if !slices.ContainsFunc(rules, func(r FolderRule) bool { return r.Source == other && r.SendTo == rule.SendTo }) {
				rules = append(rules, FolderRule{Source: other, SendTo: rule.SendTo})
			}
		}
	}
	s.FolderRules = rules
	return s
}

// otherSpellings is every other spelling, in letter case, of the folder
// source among the folders files were recorded in (dirs): the folder itself
// or one of its parents may have been renamed since. Sorted, once each.
func otherSpellings(dirs []string, source string) []string {
	source = strings.TrimSuffix(source, "/")
	var found []string
	for _, dir := range dirs {
		if len(dir) < len(source) || (len(dir) > len(source) && dir[len(source)] != '/') {
			continue
		}
		if prefix := dir[:len(source)]; prefix != source && strings.EqualFold(prefix, source) && !slices.Contains(found, prefix) {
			found = append(found, prefix)
		}
	}
	slices.Sort(found)
	return found
}

// DropFolderRule removes the decision about dir's folder, whatever it is and
// under every spelling it is saved under (rulesOf); dir may be gone.
func (s *Settings) DropFolderRule(r *path.Resolver, dir string) {
	drop := s.rulesOf(r, dir)
	// cloned: a copy of these settings may share the slice
	s.FolderRules = slices.DeleteFunc(slices.Clone(s.FolderRules), func(f FolderRule) bool { return slices.Contains(drop, f) })
}

// FolderRulesHere is the rules whose folder is on this computer now, each
// spelled as the folder is there now (a rename in letter case); one on a drive
// not plugged in stays saved, unlisted. spell looks each folder up
// (DiskSpelling in use), all at once and within WithinBudget: one that doesn't
// answer (a hung network share) is left off too, and costs the rest nothing.
// Call it off a UI goroutine.
func (s Settings) FolderRulesHere(ctx context.Context, spell Spell) []FolderRule {
	now := make([]string, len(s.FolderRules))
	var looks sync.WaitGroup
	for i, rule := range s.FolderRules {
		looks.Go(func() {
			answer := make(chan string, 1) // the look's own: never read once given up on
			if err := WithinBudget(ctx, func() error {
				spelling, err := spell(path.FromSourcePath(rule.Source))
				answer <- spelling
				return err
			}); err == nil {
				now[i] = <-answer
			}
		})
	}
	looks.Wait()
	var here []FolderRule
	for i, rule := range s.FolderRules {
		if now[i] != "" {
			here = append(here, FolderRule{Source: now[i], SendTo: rule.SendTo})
		}
	}
	return here
}

// PutFolderRule makes rule the one decision about its folder, the latest
// replacing any other.
func (s *Settings) PutFolderRule(rule FolderRule) {
	// cloned: a copy of these settings may share the slice
	s.FolderRules = slices.DeleteFunc(slices.Clone(s.FolderRules), func(f FolderRule) bool { return f.Source == rule.Source })
	s.FolderRules = append(s.FolderRules, rule)
}

// LoadSettings reads the library's settings. A library that has never been
// through the wizard has no row yet and gets the defaults; a setting the stored
// value predates keeps its default too.
func LoadSettings(ctx context.Context, database *db.DB) (Settings, error) {
	var stored string
	err := database.SQL.GetContext(ctx, &stored, `SELECT settings FROM library_settings WHERE id = 1`)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultSettings(), nil
	}
	if err != nil {
		return Settings{}, fmt.Errorf("read library settings: %w", err)
	}
	s := DefaultSettings()
	if err := json.Unmarshal([]byte(stored), &s); err != nil {
		return Settings{}, fmt.Errorf("read library settings: %w", err)
	}
	return s, nil
}

// SettingsSaved reports whether the library has settings of its own, rather
// than the defaults LoadSettings answers with for one that never saved any.
func SettingsSaved(ctx context.Context, database *db.DB) (bool, error) {
	var saved bool
	err := database.SQL.GetContext(ctx, &saved, `SELECT EXISTS (SELECT 1 FROM library_settings WHERE id = 1)`)
	if err != nil {
		return false, fmt.Errorf("read library settings: %w", err)
	}
	return saved, nil
}

// SaveFolderRules writes s, which differs from before, the library's settings
// now, in its folder rules alone, and keeps the rules the plan was built from
// (PlanRules) until a plan is built from s.
func SaveFolderRules(ctx context.Context, database *db.DB, before, s Settings) error {
	planned, err := json.Marshal(before.FolderRules, json.Deterministic(true))
	if err != nil {
		return fmt.Errorf("save folder rules: %w", err)
	}
	encoded, err := json.Marshal(s, json.Deterministic(true))
	if err != nil {
		return fmt.Errorf("save folder rules: %w", err)
	}
	return database.Writer.WriteSync(ctx, func(ctx context.Context, tx *sqlx.Tx) error {
		// the first save since the plan names its rules; later ones keep them
		if _, err := tx.ExecContext(ctx, `INSERT INTO library_settings (id, settings, plan_rules) VALUES (1, ?, ?)
			ON CONFLICT(id) DO UPDATE SET settings = excluded.settings, plan_rules = COALESCE(plan_rules, excluded.plan_rules)`,
			string(encoded), string(planned)); err != nil {
			return fmt.Errorf("save folder rules: %w", err)
		}
		return nil
	})
}

// PlanRules is the folder rules the plan was built from when rules saved since
// wait for a scan; waiting is false when it was built from the library's own.
func PlanRules(ctx context.Context, database *db.DB) (rules []FolderRule, waiting bool, err error) {
	var stored sql.NullString
	err = database.SQL.GetContext(ctx, &stored, `SELECT plan_rules FROM library_settings WHERE id = 1`)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !stored.Valid) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read the plan's folder rules: %w", err)
	}
	if err := json.Unmarshal([]byte(stored.String), &rules); err != nil {
		return nil, false, fmt.Errorf("read the plan's folder rules: %w", err)
	}
	return rules, true, nil
}

// SaveSettings writes the library's settings, replacing whatever was there:
// the wizard always submits every setting, so there is nothing to merge.
func SaveSettings(ctx context.Context, database *db.DB, s Settings) error {
	return database.Writer.WriteSync(ctx, func(ctx context.Context, tx *sqlx.Tx) error {
		return WriteSettings(ctx, tx, s)
	})
}

// WriteSettings is SaveSettings inside the caller's transaction, for a plan built
// from s: no rule waits for a scan after it.
func WriteSettings(ctx context.Context, tx *sqlx.Tx, s Settings) error {
	encoded, err := json.Marshal(s, json.Deterministic(true))
	if err != nil {
		return fmt.Errorf("save library settings: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO library_settings (id, settings) VALUES (1, ?)
		ON CONFLICT(id) DO UPDATE SET settings = excluded.settings, plan_rules = NULL`, string(encoded)); err != nil {
		return fmt.Errorf("save library settings: %w", err)
	}
	return nil
}
