package config

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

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

// SamePlan reports whether s and o differ at most in their ignored folders,
// which change what the next scan records, not how the plan is laid out.
func (s Settings) SamePlan(o Settings) bool {
	notIgnored := func(s Settings) Settings {
		s.FolderRules = slices.DeleteFunc(slices.Clone(s.FolderRules), func(r FolderRule) bool { return r.SendTo == "" })
		return s
	}
	return notIgnored(s).Equal(notIgnored(o))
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

// IgnoreFolder makes dir, stored canonical, a folder no scan walks into. It
// replaces any other decision about that folder, and returns the rule saved.
func (s *Settings) IgnoreFolder(r *path.Resolver, dir string) (FolderRule, error) {
	source, err := FolderSource(r, dir)
	if err != nil {
		return FolderRule{}, err
	}
	rule := FolderRule{Source: source}
	s.PutFolderRule(rule)
	return rule, nil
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

// OnDisk is s with each folder rule also under its folder's spelling on disk
// now, where that differs (another letter case after a rename, on a drive that
// folds case), for a scan or plan to match folders by: the walk spells them as
// the drive lists them, while records made before the rename keep the old
// spelling. A rule whose folder is gone keeps its stored spelling alone. It
// looks at every rule's folder, so call it where a scan or plan starts, off a
// UI goroutine; read it, never save it.
func (s Settings) OnDisk(r *path.Resolver) Settings {
	rules := make([]FolderRule, 0, len(s.FolderRules))
	for _, rule := range s.FolderRules {
		rules = append(rules, rule)
		if now, err := FolderSource(r, path.FromSourcePath(rule.Source)); err == nil && now != rule.Source {
			rule.Source = now
			rules = append(rules, rule)
		}
	}
	s.FolderRules = rules
	return s
}

// DropFolderRule removes the decision about source, whatever it is.
func (s *Settings) DropFolderRule(source string) {
	// cloned: a copy of these settings may share the slice
	s.FolderRules = slices.DeleteFunc(slices.Clone(s.FolderRules), func(f FolderRule) bool { return f.Source == source })
}

// FolderRulesHere is the rules whose folder is on this computer now; one on
// a drive not plugged in stays saved, unlisted. It looks at every rule's
// folder, which can hang on a network drive: call it off a UI goroutine.
func (s Settings) FolderRulesHere() []FolderRule {
	var here []FolderRule
	for _, r := range s.FolderRules {
		if st, err := os.Stat(path.FromSourcePath(r.Source)); err == nil && st.IsDir() {
			here = append(here, r)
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

// SaveSettings writes the library's settings, replacing whatever was there:
// the wizard always submits every setting, so there is nothing to merge.
func SaveSettings(ctx context.Context, database *db.DB, s Settings) error {
	return database.Writer.WriteSync(ctx, func(ctx context.Context, tx *sqlx.Tx) error {
		return WriteSettings(ctx, tx, s)
	})
}

// WriteSettings is SaveSettings inside the caller's transaction.
func WriteSettings(ctx context.Context, tx *sqlx.Tx, s Settings) error {
	encoded, err := json.Marshal(s, json.Deterministic(true))
	if err != nil {
		return fmt.Errorf("save library settings: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO library_settings (id, settings) VALUES (1, ?)
		ON CONFLICT(id) DO UPDATE SET settings = excluded.settings`, string(encoded)); err != nil {
		return fmt.Errorf("save library settings: %w", err)
	}
	return nil
}
