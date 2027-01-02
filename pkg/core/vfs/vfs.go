// Package vfs proposes a destination folder hierarchy for every master file,
// persisted in folder_nodes and virtual_fs_entries. Nothing on disk is touched.
package vfs

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jmoiron/sqlx"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/db"
	"github.com/jammutkarsh/wandersort/pkg/human"
	"github.com/jammutkarsh/wandersort/pkg/location"
	"github.com/jammutkarsh/wandersort/pkg/logger"
	wspath "github.com/jammutkarsh/wandersort/pkg/path"
)

type VFS struct {
	db       *db.DB
	resolver *location.Resolver
	log      logger.Logger
	cfg      Config
	// settings, when set, are written in the plan's own transaction: the
	// library never holds settings its plan was not built from
	settings *config.Settings
	// putBack is contents this plan takes off the left-out list, in its own
	// transaction; leftOut what loadMasters found left out
	putBack []string
	leftOut leftOut
	onStep  func(Step)
}

// Step is a step of making a plan (Propose).
type Step string

const (
	StepSort Step = "sort" // working out every file's folder; nothing is written
	StepSave Step = "save" // writing the plan
)

func (v *VFS) step(s Step) {
	if v.onStep != nil {
		v.onStep(s)
	}
}

func New(db *db.DB, resolver *location.Resolver, log logger.Logger, cfg Config) *VFS {
	return &VFS{
		db:       db,
		resolver: resolver,
		log:      log,
		cfg:      cfg,
	}
}

// Propose builds the proposal for the whole library from appCfg's settings
// (config, anchors, then Run) and writes those settings with it, in one
// transaction: a proposal that fails or is cut short leaves both as they were.
// rules is appCfg's folder rules as the caller resolved them
// (config.Settings.Resolved), the ones the plan matches files by; the
// settings are written as given. putBack is contents to take off the left-out
// list in the same transaction (see PutBack). onStep, if not nil, hears each step
// as it starts.
func Propose(ctx context.Context, database *db.DB, resolver *location.Resolver, appCfg *config.Configuration, rules []config.FolderRule, log logger.Logger, onStep func(Step), putBack ...string) (int, error) {
	if err := CheckFolderRules(appCfg.Settings); err != nil {
		return 0, err
	}
	// a new proposal has new folder IDs, so old review edits are void
	if appCfg.AppDBPath != "" {
		if n, err := CountEdits(filepath.Dir(appCfg.AppDBPath)); err == nil && n > 0 {
			log.Warn(human.Plural(n, "edit from Organise was", "edits from Organise were")+" for the old plan; organise the new one", logger.UserKey, true)
		}
		if err := RemoveDraft(filepath.Dir(appCfg.AppDBPath)); err != nil {
			return 0, err
		}
	}
	planCfg := *appCfg
	planCfg.FolderRules = rules
	cfg := ConfigFor(&planCfg)
	cfg.Anchors = resolver.BuildAnchors(ctx, appCfg.SavedPlaces())
	log.Info("Proposing destination folders", "rules", cfg.Rules, "anchors", len(cfg.Anchors))
	v := New(database, resolver, log, cfg)
	settings := appCfg.Settings // the ones this plan is built from, whatever Config holds later
	v.settings, v.putBack, v.onStep = &settings, putBack, onStep
	return v.Run(ctx)
}

// Run builds and persists the proposal for every master in the library.
func (v *VFS) Run(ctx context.Context) (int, error) {
	v.log.Info("Building virtual filesystem")
	v.step(StepSort)
	masters, err := v.plan(ctx)
	if err != nil {
		return 0, err
	}
	if len(masters) == 0 {
		// written all the same: what was planned may be left out now
		v.log.Info("No master files to organize")
	}

	v.step(StepSave)
	count, err := v.persist(ctx, masters)
	if err != nil {
		return count, err
	}

	v.log.Info("Virtual filesystem proposed", "entries", count)
	return count, nil
}

// plan loads and plans every master; it writes nothing.
func (v *VFS) plan(ctx context.Context) ([]masterFile, error) {
	masters, err := v.loadMasters(ctx)
	if err != nil || len(masters) == 0 {
		return masters, err
	}

	cfg := v.cfg
	if cfg.Placed, err = placedPaths(ctx, v.db.SQL); err != nil {
		return nil, err
	}
	var tree []folderRow
	if err := v.db.SQL.SelectContext(ctx, &tree, placedFoldersCTE+`
		SELECT id, COALESCE(parent_id, 0) AS parent_id, name, level, bounds FROM folder_nodes
		WHERE id IN (SELECT id FROM placed_folders)`); err != nil {
		return nil, fmt.Errorf("load placed folders: %w", err)
	}
	cfg.placedTree = newPlacedTree(tree)
	if cfg.placed, err = v.placedFiles(ctx); err != nil {
		return nil, err
	}

	if err := Plan(ctx, masters, cfg, v.resolver, v.log); err != nil {
		return nil, err
	}
	return masters, nil
}

// PreviewTree is the tree Propose would make from appCfg, never written. rules
// are appCfg's folder rules, resolved. Folders carry no IDs.
func PreviewTree(ctx context.Context, database *db.DB, resolver *location.Resolver, appCfg *config.Configuration, rules []config.FolderRule) ([]Node, error) {
	if err := CheckFolderRules(appCfg.Settings); err != nil {
		return nil, err
	}
	planCfg := *appCfg
	planCfg.FolderRules = rules
	cfg := ConfigFor(&planCfg)
	cfg.Anchors = resolver.BuildAnchors(ctx, appCfg.SavedPlaces())
	masters, err := New(database, resolver, logger.NewNoopLogger(), cfg).plan(ctx)
	if err != nil {
		return nil, err
	}
	var failedIDs []int64
	if err := database.SQL.SelectContext(ctx, &failedIDs, `
		SELECT file_id FROM virtual_fs_entries WHERE NOT `+db.PendingTransfer("file_id")); err != nil {
		return nil, fmt.Errorf("load failed vfs entries: %w", err)
	}
	failed := make(map[int64]bool, len(failedIDs))
	for _, id := range failedIDs {
		failed[id] = true
	}
	return treeOf(slices.DeleteFunc(masters, func(m masterFile) bool { return failed[m.FileID] })), nil
}

// treeOf folds masters into folders as BuildTree does, orphans left out.
func treeOf(masters []masterFile) []Node {
	type folder struct {
		node Node
		kids map[string]*folder
	}
	root := &folder{kids: map[string]*folder{}}
	for i := range masters {
		dir := masters[i].dir
		if slices.ContainsFunc(dir, func(s segment) bool { return s.level == LevelOrphan }) {
			continue
		}
		at := root
		for _, seg := range dir {
			name := wspath.ToLibrary(seg.name)
			next := at.kids[name]
			if next == nil {
				next = &folder{node: Node{Name: name, Level: seg.level}, kids: map[string]*folder{}}
				at.kids[name] = next
			}
			next.node.FileCount++
			at = next
		}
	}
	var nodes func(f *folder) []Node
	nodes = func(f *folder) []Node {
		out := make([]Node, 0, len(f.kids))
		for _, name := range slices.Sorted(maps.Keys(f.kids)) {
			kid := f.kids[name]
			kid.node.Children = nodes(kid)
			out = append(out, kid.node)
		}
		return out
	}
	return nodes(root)
}

// LibraryPhotos is up to n copied photos, one per folder, as library-relative
// paths: year folders newest first, then the rest.
func LibraryPhotos(ctx context.Context, database *db.DB, n int) ([]string, error) {
	if n <= 0 {
		return nil, nil
	}
	// only year folders are four digits: SendToFolder refuses such a name
	rows, err := database.SQL.QueryContext(ctx, `
		SELECT vfe.target_path FROM virtual_fs_entries vfe
		JOIN file_registry fr ON fr.id = vfe.file_id
		WHERE fr.placed = 1 AND fr.media_type = ?
		ORDER BY vfe.target_path GLOB '[0-9][0-9][0-9][0-9]/*' DESC, vfe.target_path DESC`, classifier.MediaTypeImage)
	if err != nil {
		return nil, fmt.Errorf("load library photos: %w", err)
	}
	defer rows.Close()
	out, seen := []string{}, map[string]bool{}
	for len(out) < n && rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, fmt.Errorf("load library photos: %w", err)
		}
		// target paths are "/"-separated on every OS
		dir := p[:max(strings.LastIndex(p, "/"), 0)]
		if !seen[dir] {
			seen[dir] = true
			out = append(out, p)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load library photos: %w", err)
	}
	return out, nil
}

// RulesWait reports whether a copy now would go against folder rules saved
// since the plan was built from the rules planned: a file it would put
// somewhere else than the library's rules do, or a photo it would leave out,
// its planned copy ignored since and a twin outside the ignored folders not
// planned, or a file missing from a folder now copied as is, which the plan has
// no place for (left out until then, or a duplicate). A scan, which plans again, brings both right. Both are resolved
// (config.Settings.Resolved), to match files by.
func RulesWait(ctx context.Context, database *db.DB, planned, now config.Settings) (bool, error) {
	ignored, args := db.UnderAny("fr.file_dir", now.IgnoredFolders())
	waiting := WaitingUnder(now)
	twinWaits, twinArgs := waiting.Files("fr2")
	var stranded bool
	if err := database.SQL.GetContext(ctx, &stranded, `SELECT EXISTS (
		SELECT 1 FROM virtual_fs_entries ve
		JOIN file_registry fr ON fr.id = ve.file_id AND fr.placed = 0
		JOIN file_metadata fm ON fm.file_id = fr.id
		JOIN file_metadata fm2 ON fm2.file_hash = fm.file_hash AND fm2.file_sha256 = fm.file_sha256 AND fm2.file_id != fr.id
		JOIN file_registry fr2 ON fr2.id = fm2.file_id
		WHERE `+ignored+` AND `+twinWaits+`
		AND fr2.id NOT IN (SELECT file_id FROM virtual_fs_entries))`, append(args, twinArgs...)...); err != nil {
		return false, fmt.Errorf("look for duplicates an ignore strands: %w", err)
	}
	if stranded {
		return true, nil
	}
	if missing, err := missingAsIs(ctx, database, planned, now); err != nil || missing {
		return missing, err
	}
	waits, args := waiting.Files("fr")
	var dirs []string
	if err := database.SQL.SelectContext(ctx, &dirs, `
		SELECT DISTINCT fr.file_dir FROM virtual_fs_entries ve
		JOIN file_registry fr ON fr.id = ve.file_id
		WHERE `+waits, args...); err != nil {
		return false, fmt.Errorf("list the folders planned: %w", err)
	}
	return slices.ContainsFunc(dirs, func(dir string) bool {
		return CopiedAsIsTo(planned.FolderRules, dir) != CopiedAsIsTo(now.FolderRules, dir)
	}), nil
}

// missingAsIs reports whether a folder now copies as is by a rule the plan
// wasn't built from and holds a file neither planned nor in the library, no
// folder copied as is having its content planned either.
func missingAsIs(ctx context.Context, database *db.DB, planned, now config.Settings) (missing bool, err error) {
	var fresh, sent []string
	for _, r := range now.FolderRules {
		if r.SendTo == "" {
			continue
		}
		sent = append(sent, r.Source)
		if !slices.Contains(planned.FolderRules, r) {
			fresh = append(fresh, r.Source)
		}
	}
	if len(fresh) == 0 {
		return false, nil
	}
	isFresh, freshArgs := db.UnderAny("fr.file_dir", fresh)
	ignored, ignoredArgs := db.UnderAny("fr.file_dir", now.IgnoredFolders())
	twinSent, sentArgs := db.UnderAny("twin.file_dir", sent)
	twinIgnored, twinArgs := db.UnderAny("twin.file_dir", now.IgnoredFolders())
	if err := database.SQL.GetContext(ctx, &missing, `SELECT EXISTS (
		SELECT 1 FROM file_registry fr JOIN file_metadata fm ON fm.file_id = fr.id
		WHERE fr.placed = 0 AND fr.id NOT IN (SELECT file_id FROM virtual_fs_entries)
		AND `+isFresh+` AND NOT `+ignored+` AND NOT EXISTS (
			SELECT 1 FROM file_metadata fm2 JOIN file_registry twin ON twin.id = fm2.file_id
			WHERE fm2.file_hash = fm.file_hash AND fm2.file_sha256 = fm.file_sha256 AND (twin.placed = 1
				OR (twin.id IN (SELECT file_id FROM virtual_fs_entries) AND `+twinSent+` AND NOT `+twinIgnored+`))))`,
		slices.Concat(freshArgs, ignoredArgs, sentArgs, twinArgs)...); err != nil {
		return false, fmt.Errorf("look for files missing from a folder copied as is: %w", err)
	}
	return missing, nil
}

// placedPaths is every library-relative path a placed file holds; new names
// never take one.
func placedPaths(ctx context.Context, q sqlx.QueryerContext) ([]string, error) {
	var paths []string
	if err := sqlx.SelectContext(ctx, q, &paths, `
		SELECT vfe.target_path FROM virtual_fs_entries vfe
		JOIN file_registry fr ON fr.id = vfe.file_id
		WHERE fr.placed = 1`); err != nil {
		return nil, fmt.Errorf("load placed paths: %w", err)
	}
	return paths, nil
}

// LibraryFolders is every library-relative folder ("2024/06_June") that holds a
// copied file or sits above one: what the review shows as already there.
func LibraryFolders(ctx context.Context, database *db.DB) (map[string]bool, error) {
	paths, err := placedPaths(ctx, database.SQL)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, p := range paths {
		// target paths are "/"-separated on every OS
		for dir, _ := splitLast(p); dir != "" && !out[dir]; dir, _ = splitLast(dir) {
			out[dir] = true
		}
	}
	return out, nil
}

// splitLast cuts p at its last "/": "a/b/c" is "a/b", "c"; "a" is "", "a".
func splitLast(p string) (dir, last string) {
	i := strings.LastIndexByte(p, '/')
	if i < 0 {
		return "", p
	}
	return p[:i], p[i+1:]
}

// masterColumns is what readFiles reads of a file.
const masterColumns = `
	SELECT fr.id, fr.volume_uuid, fr.file_dir, fr.file_name, fm.file_hash, fm.file_sha256, fr.media_type, fr.file_extension, fr.file_modified_at, fr.file_mtime_ns,
		fm.exif_image_width, fm.exif_image_height, fm.exif_orientation,
		fm.exif_gps_latitude, fm.exif_gps_longitude,
		fm.exif_make, fm.exif_model, fm.exif_date_time_original, fm.exif_create_date,
		fm.exif_creation_date, fm.exif_media_create_date, fm.is_screenshot, fm.live_photo_id
	FROM file_registry fr
	JOIN file_metadata fm ON fm.file_id = fr.id`

// readFiles is the files that where, an SQL tail, picks, with all captureTime needs.
func readFiles(ctx context.Context, q sqlx.QueryerContext, where string, args ...any) ([]masterFile, error) {
	var files []masterFile
	if err := sqlx.SelectContext(ctx, q, &files, masterColumns+where, args...); err != nil {
		return nil, err
	}
	dates := make([]Dates, len(files))
	for i := range files {
		dates[i] = files[i].dates()
	}
	if err := readZones(ctx, q, dates); err != nil {
		return nil, err
	}
	for i := range files {
		files[i].zone = dates[i].zone
	}
	return files, nil
}

// placedFiles is every dated placed file, but those copied as is: they were
// never sorted into an event.
func (v *VFS) placedFiles(ctx context.Context) ([]masterFile, error) {
	placed, err := readFiles(ctx, v.db.SQL, ` WHERE fr.placed = 1 AND fr.id NOT IN (
		SELECT vfe.file_id FROM virtual_fs_entries vfe JOIN folder_nodes fn ON fn.id = vfe.node_id
		WHERE fn.level = ?)`, LevelSendTo)
	if err != nil {
		return nil, fmt.Errorf("query placed files: %w", err)
	}
	var folders []struct {
		FileID int64 `db:"file_id"`
		Folder int64 `db:"node_id"`
	}
	if err := v.db.SQL.SelectContext(ctx, &folders, `SELECT file_id, node_id FROM virtual_fs_entries
		WHERE file_id IN (SELECT id FROM file_registry WHERE placed = 1)`); err != nil {
		return nil, fmt.Errorf("query placed files' folders: %w", err)
	}
	folderOf := make(map[int64]int64, len(folders))
	for _, f := range folders {
		folderOf[f.FileID] = f.Folder
	}
	for i := range placed {
		placed[i].placedIn = folderOf[placed[i].FileID]
	}
	return slices.DeleteFunc(placed, func(m masterFile) bool { return m.captureTime().IsZero() }), nil
}

// loadMasters reads every live, unplaced file with its metadata, but those
// under an ignored folder and those left out, and elects one copy per hash, in a
// folder copied as is if there is one. A hash group with a
// placed member is dropped in SQL: the placed file is that hash's master, so a
// re-imported card isn't copied again. Ordered by (file_dir, file_name, volume_uuid) so
// election, clustering and suffixes are deterministic.
func (v *VFS) loadMasters(ctx context.Context) ([]masterFile, error) {
	left, err := workOutLeftOut(ctx, v.db.SQL, v.cfg.folderRules(), v.putBack)
	if err != nil {
		return nil, err
	}
	v.leftOut = left
	skip := make(map[int64]bool, len(left.files)+len(left.passedOver))
	for _, id := range slices.Concat(left.files, left.passedOver) {
		skip[id] = true
	}
	ignored, args := db.UnderAny("fr.file_dir", v.cfg.Ignored)
	rows, err := readFiles(ctx, v.db.SQL, `
		WHERE fr.placed = 0 AND NOT `+ignored+` AND (fm.file_hash, fm.file_sha256) NOT IN (
			SELECT fm2.file_hash, fm2.file_sha256 FROM file_metadata fm2
			JOIN file_registry fr2 ON fr2.id = fm2.file_id
			WHERE fr2.placed = 1)
		ORDER BY fr.file_dir, fr.file_name, fr.volume_uuid`, args...)
	if err != nil {
		return nil, fmt.Errorf("query master files: %w", err)
	}
	all := slices.Clone(rows) // the photos left out too: a folder copied as is may have one
	rows = slices.DeleteFunc(rows, func(m masterFile) bool { return skip[m.FileID] })
	for i := range rows {
		rows[i].absPath = filepath.Join(rows[i].FileDir, rows[i].FileName)
		rows[i].sendTo = sendToFor(rows[i].FileDir, v.cfg.SendTo)
	}
	masters, groups := electMasters(rows)
	if groups > 0 {
		v.log.Info("Kept the best copy of "+human.Plural(groups, "file found more than once", "files found more than once"), logger.UserKey, true)
	}
	if len(masters) < len(all) {
		goWithCopies(ctx, all, masters)
	}
	return masters, nil
}

// goWithCopies points each video and sidecar of masters at the photo it goes
// with, when the plan takes that photo from another folder than the one the two
// are together in: files, every file the plan could take, says which are. One
// that would take a name there, but for a video with the photo's id, or that the
// two names wouldn't show to belong together once copied, stays as it is; so does
// a sidecar beside another photo of its capture, or in a folder copied as is.
func goWithCopies(ctx context.Context, files, masters []masterFile) {
	photoOf := groupCaptures(ctx, files, captureKey)
	photosOf := map[capture][]int{}
	for i := range files {
		if m := &files[i]; m.pairKey != "" && isPhoto(m) {
			c := capture{m.pairKey, m.VolumeUUID}
			photosOf[c] = append(photosOf[c], i)
		}
	}
	type place struct{ dir, volume, name string }
	planned := make(map[string]*masterFile, len(masters)) // by content
	names := make(map[place]bool, len(masters))
	for i := range masters {
		m := &masters[i]
		planned[m.contentID()] = m
		names[place{m.FileDir, m.VolumeUUID, nameKey(m.FileName)}] = true
	}
	// photo is the planned copy of the photo files[i] goes with
	photo := func(i int) *masterFile {
		m := &files[i]
		photos := slices.Clone(photosOf[capture{m.pairKey, m.VolumeUUID}])
		own := func(j int) bool { return sameStem(files[j].FileName, m.FileName) }
		if of, ok := photoOf[i]; ok {
			own = func(j int) bool { return j == of }
		}
		slices.SortStableFunc(photos, func(a, b int) int {
			switch {
			case own(a) && !own(b):
				return -1
			case own(b) && !own(a):
				return 1
			}
			return 0
		})
		for _, j := range photos {
			if p := planned[files[j].contentID()]; p != nil {
				return p
			}
		}
		return nil
	}
	beside := func(a, b *masterFile) bool { return a.FileDir == b.FileDir && a.VolumeUUID == b.VolumeUUID }
	settled := map[int64]bool{}
	for _, here := range []bool{true, false} { // a photo of its own folder first
		for i := range files {
			if files[i].pairKey == "" || isPhoto(&files[i]) {
				continue
			}
			m := planned[files[i].contentID()]
			if m == nil || settled[m.FileID] {
				continue
			}
			sidecar := m.MediaType == classifier.MediaTypeSidecar
			if here && sidecar {
				settled[m.FileID] = len(m.sendTo) > 0 || slices.ContainsFunc(photosOf[capture{files[i].pairKey, files[i].VolumeUUID}], func(j int) bool {
					p := planned[files[j].contentID()]
					return p != nil && beside(p, m)
				})
				continue
			}
			p := photo(i)
			if p == nil {
				continue
			}
			if here {
				settled[m.FileID] = beside(p, m)
				continue
			}
			at := place{p.FileDir, p.VolumeUUID, nameKey(m.FileName)}
			if names[at] && !sameLive(p, m) || !namedTogether(p, m) {
				continue
			}
			names[at], settled[m.FileID] = true, true
			m.with, m.photoDir, m.photoVolume = p.FileID, p.FileDir, p.VolumeUUID
		}
	}
}

// forgetIgnored forgets the unplaced files recorded under the folders the
// library ignores, in the plan's own transaction. A scan only stops walking
// them, so one that stops before its plan leaves the plan, and the Organise
// edits made on it, as they were. A placed file is the library's, whatever
// folder it came from.
func (v *VFS) forgetIgnored(ctx context.Context, tx *sqlx.Tx) error {
	ignored, args := db.UnderAny("file_dir", v.cfg.Ignored)
	var gone []int64
	if err := tx.SelectContext(ctx, &gone, `SELECT id FROM file_registry WHERE placed = 0 AND `+ignored, args...); err != nil {
		return fmt.Errorf("find files in ignored folders: %w", err)
	}
	if err := db.ForgetIn(ctx, tx, gone); err != nil {
		return fmt.Errorf("forget files in ignored folders: %w", err)
	}
	if len(gone) > 0 {
		v.log.Info("Removed files in ignored folders", "filesRemoved", len(gone))
	}
	return nil
}

// persist replaces the pending part of the plan in one synchronous
// transaction and leaves decided rows (placed, or TRANSFER error) alone, except
// a failed row whose file is no longer an elected master or that a folder rule
// saved since moves, and the files under ignored folders, which it forgets.
func (v *VFS) persist(ctx context.Context, masters []masterFile) (int, error) {
	oldRules, rulesWaited, err := config.PlanRules(ctx, v.db)
	if err != nil {
		return 0, err
	}
	err = v.db.Writer.WriteSync(ctx, func(ctx context.Context, tx *sqlx.Tx) error {
		if err := v.forgetIgnored(ctx, tx); err != nil {
			return err
		}
		if err := dropLeftOut(ctx, tx, v.leftOut.back); err != nil {
			return err
		}
		if err := writeLeftOut(ctx, tx, v.leftOut); err != nil {
			return err
		}
		if v.settings != nil {
			if err := config.WriteSettings(ctx, tx, *v.settings); err != nil {
				return err
			}
		}
		// A placed file's row is kept unconditionally. A failed row stays only
		// while its file is still the elected master of its hash and the folder
		// rules send it where they did.
		var failedIDs []int64
		if err := tx.SelectContext(ctx, &failedIDs, `
			SELECT file_id FROM virtual_fs_entries
			WHERE NOT `+db.PendingTransfer("file_id")+`
			AND file_id NOT IN (SELECT id FROM file_registry WHERE placed = 1)`); err != nil {
			return fmt.Errorf("load failed vfs entries: %w", err)
		}
		stays := make(map[int64]bool, len(masters))
		for i := range masters {
			m := &masters[i]
			stays[m.FileID] = !rulesWaited || CopiedAsIsTo(oldRules, m.FileDir) == strings.Join(m.sendTo, "/")
		}
		var stale []int64
		for _, id := range failedIDs {
			if !stays[id] {
				stale = append(stale, id)
			}
		}

		var keptIDs []int64
		if err := tx.SelectContext(ctx, &keptIDs, `
			SELECT file_id FROM virtual_fs_entries
			WHERE NOT `+db.PendingTransfer("file_id")); err != nil {
			return fmt.Errorf("load decided vfs entries: %w", err)
		}
		kept := make(map[int64]bool, len(keptIDs))
		for _, id := range keptIDs {
			kept[id] = true
		}
		for _, id := range stale {
			delete(kept, id)
		}

		if _, err := tx.ExecContext(ctx, `DELETE FROM virtual_fs_entries WHERE `+db.PendingTransfer("file_id")); err != nil {
			return fmt.Errorf("clear previous vfs proposal: %w", err)
		}
		if err := db.ExecIn(ctx, tx, `DELETE FROM virtual_fs_entries WHERE file_id IN (?)`, stale); err != nil {
			return fmt.Errorf("clear stale vfs entries: %w", err)
		}

		// split folders a stopped copy shares with placed files first, so the
		// new plan joins that chain instead of showing a twin
		if _, err := splitPlacedFolders(ctx, tx); err != nil {
			return err
		}
		folders, err := loadFolders(ctx, tx)
		if err != nil {
			return err
		}
		// folders still holding a decided file keep what they already hold on
		// top of what this plan adds; the rest mean only this plan's files
		occupied := map[int64]Bounds{}
		var used []folderRow
		if err := tx.SelectContext(ctx, &used, usedFoldersCTE+`
			SELECT id, bounds FROM folder_nodes WHERE id IN (SELECT id FROM used)`); err != nil {
			return fmt.Errorf("load occupied folders: %w", err)
		}
		for _, r := range used {
			occupied[r.ID] = r.Bounds
		}
		bounds := map[int64]Bounds{}
		for i := range masters {
			m := &masters[i]
			if kept[m.FileID] {
				continue
			}
			chain, err := folders.ensure(ctx, tx, m.dir)
			if err != nil {
				return err
			}
			m.nodeID, m.locationNodeID = chain[len(chain)-1], 0
			// a stop of a trip says nothing of the folder's own place
			if d := m.locationDepth(); d >= 0 && (m.trip == nil || m.stop == m.location) {
				m.locationNodeID = chain[d]
			}
			for d, id := range chain {
				b, ok := bounds[id]
				if !ok {
					b = occupied[id] // nil unless the folder holds a decided file
				}
				bounds[id] = b.Union(m.dir[d].bounds)
			}
		}
		// rewritten on every plan, reused folders included: a range folder a
		// new day joined must say so
		for id, b := range bounds {
			if _, err := tx.ExecContext(ctx, `UPDATE folder_nodes SET bounds = ? WHERE id = ?`, b, id); err != nil {
				return fmt.Errorf("store folder bounds: %w", err)
			}
		}

		// their ids are the order they are listed and copied in, a failed one's too
		var last int64
		if err := tx.GetContext(ctx, &last, `SELECT COALESCE(MAX(id), 0) FROM virtual_fs_entries`); err != nil {
			return fmt.Errorf("find the last vfs entry: %w", err)
		}
		ordered := byTime(masters, captureKey)
		for i, m := range ordered {
			m.entryID = last + 1 + int64(i)
			if !kept[m.FileID] {
				continue
			}
			if _, err := tx.ExecContext(ctx, `UPDATE virtual_fs_entries SET id = ? WHERE file_id = ?`, m.entryID, m.FileID); err != nil {
				return fmt.Errorf("order the vfs entry of file %d: %w", m.FileID, err)
			}
		}
		for chunk := range slices.Chunk(ordered, insertChunk) {
			stmt, args, n := insertStatement(chunk, kept)
			if n == 0 {
				continue
			}
			if _, err := tx.ExecContext(ctx, stmt, args...); err != nil {
				return fmt.Errorf("persist %d vfs entries from file %d: %w", n, chunk[0].FileID, err)
			}
		}
		return pruneFolders(ctx, tx)
	})
	if err != nil {
		return 0, fmt.Errorf("persist vfs proposal: %w", err)
	}
	// every live master now has exactly one entry: freshly proposed, or kept
	return len(masters), nil
}

// insertChunk is rows per INSERT; measured on 20k rows (1: 504ms, 50: 241ms,
// 500: 486ms).
const insertChunk = 50

// insertStatement builds one multi-row INSERT for a chunk, skipping masters
// in kept. n is the rows it inserts (0 = nothing to run).
func insertStatement(chunk []*masterFile, kept map[int64]bool) (stmt string, args []any, n int) {
	var b strings.Builder
	b.WriteString(`INSERT INTO virtual_fs_entries
		(id, file_id, source_path, node_id, target_path, cluster_id, location_node_id, with_photo)
		VALUES `)
	args = make([]any, 0, len(chunk)*8)
	for _, m := range chunk {
		if kept[m.FileID] {
			continue
		}
		if n > 0 {
			b.WriteString(",")
		}
		b.WriteString("(?,?,?,?,?,?,?,?)")
		args = append(args, m.entryID, m.FileID, wspath.ToSourcePath(m.absPath), m.nodeID, wspath.ToLibrary(m.targetPath),
			nullable(m.clusterID), nullableID(m.locationNodeID), nullableID(m.with))
		n++
	}
	return b.String(), args, n
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullableID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

// NodeFiles is every file proposed under node, as native paths ready to open.
// A merged node's files still live under the folded-away folders until
// Confirm rewrites them, so it looks under each. The Left out row's are the
// files left out. All in the order they were shot (byTime), a path once: of two
// cards at one path it opens the file of the one that is in.
func NodeFiles(ctx context.Context, database *db.DB, node Node) ([]string, error) {
	var paths []string
	var err error
	if node.ID == LeftOutID {
		paths, err = leftOutPaths(ctx, database)
	} else {
		paths, err = FilesUnder(ctx, node.ID, database, node.MergedIDs...)
	}
	files, seen := make([]string, 0, len(paths)), make(map[string]bool, len(paths))
	for _, p := range paths {
		if !seen[p] {
			seen[p] = true
			files = append(files, wspath.FromSourcePath(p))
		}
	}
	return files, err
}

// Listed is the SQL condition, with its arguments, for a file fr, its metadata fm,
// that NodeFiles lists under a folder of the plan or the Left out row.
func (w Waiting) Listed() (string, []any) {
	leftOut, args := w.leftOut()
	inReview, more := w.InReview("fr")
	return "(" + leftOut + ` OR fr.id IN (SELECT file_id FROM virtual_fs_entries) AND ` + inReview + ")", append(args, more...)
}
