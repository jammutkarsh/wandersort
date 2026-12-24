package vfs

// Files left out by content. left_out holds what the user said; db.LeftOut
// matches files against it, so no file of a listed content is ever missed.
// left_out_companions is the videos and sidecars that go with those photos,
// worked out here and nowhere else.

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/db"
	"github.com/jammutkarsh/wandersort/pkg/path"
)

// LevelLeftOut is the level of the review's one Left out row, LeftOutID its id.
// The row is no folder of the plan: it stands beside the tree, not in it.
const (
	LevelLeftOut       = "leftout"
	LeftOutID    int64 = -1
)

// ErrLeftOutRow refuses an edit to the review's Left out row.
var ErrLeftOutRow = errors.New("the files left out aren't a folder of the plan, so they can't be sorted; put them back first")

// errNotPlanned is a put-back whose files the plan no longer holds: it takes a
// new plan to bring them back.
var errNotPlanned = errors.New("the plan was made without these files")

// LeaveOut keeps every file of the given contents (file_hash) out of the
// library, saying why in label. added is those that were not left out before;
// one that was keeps its first label and date. unknown is those no file in the
// library's records has: they are not saved. The plan's folders stay as they
// are, so review edits do too. ignored is the folders the library ignores.
func LeaveOut(ctx context.Context, database *db.DB, ignored, contents []string, label string) (added, unknown []string, err error) {
	// one JSON value however many contents: SQLite bounds the variables of a statement
	list, err := json.Marshal(contents)
	if err != nil {
		return nil, nil, fmt.Errorf("leave files out: %w", err)
	}
	err = database.Writer.WriteSync(ctx, func(ctx context.Context, tx *sqlx.Tx) error {
		if err := tx.SelectContext(ctx, &unknown, `SELECT DISTINCT value FROM json_each(?)
			WHERE value NOT IN (SELECT file_hash FROM file_metadata) AND value NOT IN (SELECT file_hash FROM left_out)`, string(list)); err != nil {
			return fmt.Errorf("look for unknown contents: %w", err)
		}
		if err := tx.SelectContext(ctx, &added, `INSERT INTO left_out (file_hash, label, added_at)
			SELECT value, ?, ? FROM json_each(?) WHERE value IN (SELECT file_hash FROM file_metadata)
			ON CONFLICT (file_hash) DO NOTHING RETURNING file_hash`, label, db.FormatTime(time.Now()), string(list)); err != nil {
			return fmt.Errorf("record contents: %w", err)
		}
		if len(added) == 0 {
			return nil
		}
		left, err := workOutLeftOut(ctx, tx, ignored, nil)
		if err != nil {
			return err
		}
		return writeCompanions(ctx, tx, left.companions)
	})
	if err != nil {
		return nil, nil, fmt.Errorf("leave files out: %w", err)
	}
	return added, unknown, nil
}

// PutBack takes contents off the list of those left out. Their files are where
// the plan had them, review edits included; replan true means a plan made since
// has no place for some of them, and nothing was changed: Propose, given the
// contents, puts them back.
func PutBack(ctx context.Context, database *db.DB, ignored, contents []string) (replan bool, err error) {
	err = database.Writer.WriteSync(ctx, func(ctx context.Context, tx *sqlx.Tx) error {
		still, err := workOutLeftOut(ctx, tx, ignored, contents)
		if err != nil {
			return err
		}
		list, err := json.Marshal(still.files)
		if err != nil {
			return err
		}
		under, args := db.UnderAny("fr.file_dir", ignored)
		var unplanned bool
		if err := tx.GetContext(ctx, &unplanned, `SELECT EXISTS (
			SELECT 1 FROM file_registry fr JOIN file_metadata fm ON fm.file_id = fr.id
			WHERE fr.placed = 0 AND `+db.LeftOut("fr.id")+`
			AND fr.id NOT IN (SELECT value FROM json_each(?)) AND NOT `+under+`
			AND NOT EXISTS (
				SELECT 1 FROM file_metadata twin JOIN virtual_fs_entries ve ON ve.file_id = twin.file_id
				WHERE twin.file_hash = fm.file_hash AND twin.file_sha256 = fm.file_sha256))`,
			append([]any{string(list)}, args...)...); err != nil {
			return fmt.Errorf("look for the files in the plan: %w", err)
		}
		if unplanned {
			return errNotPlanned
		}
		if err := dropLeftOut(ctx, tx, contents); err != nil {
			return err
		}
		return writeCompanions(ctx, tx, still.companions)
	})
	if errors.Is(err, errNotPlanned) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("put files back: %w", err)
	}
	return false, nil
}

// dropLeftOut takes contents off left_out.
func dropLeftOut(ctx context.Context, tx *sqlx.Tx, contents []string) error {
	list, err := json.Marshal(contents)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM left_out WHERE file_hash IN (SELECT value FROM json_each(?))`, string(list)); err != nil {
		return fmt.Errorf("take contents off the left-out list: %w", err)
	}
	return nil
}

// SaveFolderRules writes settings, which differ from before in their folder
// rules alone, and works out again which companions go with the photos left out:
// one stays for a file of the same content elsewhere only while that file's
// folder isn't ignored. changed is whether any did. ignored is asked for only
// when something is left out.
func SaveFolderRules(ctx context.Context, database *db.DB, before, settings config.Settings, ignored func() []string) (changed bool, err error) {
	var any bool
	if err := database.SQL.GetContext(ctx, &any, `SELECT EXISTS (SELECT 1 FROM left_out)`); err != nil {
		return false, fmt.Errorf("read what is left out: %w", err)
	}
	var folders []string
	if any {
		folders = ignored()
	}
	err = database.Writer.WriteSync(ctx, func(ctx context.Context, tx *sqlx.Tx) error {
		if err := config.WriteFolderRules(ctx, tx, before, settings); err != nil || !any {
			return err
		}
		var was []int64
		if err := tx.SelectContext(ctx, &was, `SELECT file_id FROM left_out_companions ORDER BY file_id`); err != nil {
			return fmt.Errorf("read the companions left out: %w", err)
		}
		left, err := workOutLeftOut(ctx, tx, folders, nil)
		if err != nil {
			return err
		}
		slices.Sort(left.companions)
		if changed = !slices.Equal(was, left.companions); !changed {
			return nil
		}
		return writeCompanions(ctx, tx, left.companions)
	})
	return changed, err
}

// writeCompanions makes files, those still recorded, the companions left out.
func writeCompanions(ctx context.Context, tx *sqlx.Tx, files []int64) error {
	list, err := json.Marshal(files)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM left_out_companions`); err != nil {
		return fmt.Errorf("clear the companions left out: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO left_out_companions (file_id)
		SELECT value FROM json_each(?) WHERE value IN (SELECT id FROM file_registry)`, string(list)); err != nil {
		return fmt.Errorf("record the companions left out: %w", err)
	}
	return nil
}

// leftOut is the unplaced files left_out keeps out, whatever folder they are in.
type leftOut struct {
	files []int64 // all of them: every file of a listed content, and companions
	// companions is the Live Photo videos and sidecars out only for their photo
	companions []int64
	// passedOver is the companions that stay in because a file of the same
	// content stands on its own elsewhere: the plan takes that one
	passedOver []int64
}

// workOutLeftOut is what left_out, less the contents being put back, keeps out.
// A companion stays while another photo of its capture does or is in the library,
// or while a file of the same content stands on its own outside the ignored
// folders: a content is out everywhere or nowhere. A sidecar also stays where
// the plan shows it to be a copied photo's (withCopied).
func workOutLeftOut(ctx context.Context, q sqlx.QueryerContext, ignored, puttingBack []string) (left leftOut, err error) {
	var contents []string
	if err := sqlx.SelectContext(ctx, q, &contents, `SELECT file_hash FROM left_out`); err != nil {
		return left, fmt.Errorf("read what is left out: %w", err)
	}
	listed := make(map[string]bool, len(contents))
	for _, c := range contents {
		listed[c] = true
	}
	for _, c := range puttingBack {
		delete(listed, c)
	}
	if len(listed) == 0 {
		return left, nil
	}

	// ponytail: reads every file not copied yet, about 1 s for 100,000; read only
	// the folders holding a listed content if that bites
	//
	// before election: a companion sits beside its photo, whichever duplicate
	// of the photo the plan takes
	var files []masterFile
	if err := sqlx.SelectContext(ctx, q, &files, masterColumns+`
		WHERE fr.placed = 0 ORDER BY fr.file_dir, fr.file_name, fr.volume_uuid`); err != nil {
		return left, fmt.Errorf("read the files not copied yet: %w", err)
	}
	groupCaptures(ctx, files, captureKey)

	// two cards mounted in turn at one path hold different captures
	type capture struct{ key, volume string }
	captureOf := func(m *masterFile) capture { return capture{m.pairKey, m.VolumeUUID} }
	isPhoto := func(m *masterFile) bool {
		return m.MediaType != classifier.MediaTypeVideo && m.MediaType != classifier.MediaTypeSidecar
	}
	photoOut, photoStays := map[capture][]*masterFile{}, map[capture]bool{}
	for i := range files {
		if m := &files[i]; m.pairKey != "" && isPhoto(m) {
			if listed[m.FileHash] {
				photoOut[captureOf(m)] = append(photoOut[captureOf(m)], m)
			} else {
				photoStays[captureOf(m)] = true
			}
		}
	}
	copied, err := loadCopiedPhotos(ctx, q)
	if err != nil {
		return left, err
	}
	// one the library holds stays, on the list or not
	for c, photos := range photoOut {
		photoStays[c] = photoStays[c] || slices.ContainsFunc(photos, copied.hold)
	}
	planned, err := loadPlannedSidecars(ctx, q)
	if err != nil {
		return left, err
	}
	follows := func(m *masterFile) bool {
		c := captureOf(m)
		if isPhoto(m) || len(photoOut[c]) == 0 || photoStays[c] {
			return false
		}
		if m.MediaType == classifier.MediaTypeVideo {
			return !copied.hold(m)
		}
		return !planned.withCopied(m, photoOut[c], copied)
	}
	isIgnored := func(m *masterFile) bool {
		return slices.ContainsFunc(ignored, func(folder string) bool {
			return m.FileDir == folder || strings.HasPrefix(m.FileDir, strings.TrimSuffix(folder, "/")+"/")
		})
	}
	stays := map[string]bool{} // contents of a file that stands on its own
	for i := range files {
		if m := &files[i]; !listed[m.FileHash] && !follows(m) && !isIgnored(m) {
			stays[m.contentID()] = true
		}
	}
	for i := range files {
		switch m := &files[i]; {
		case listed[m.FileHash]:
			left.files = append(left.files, m.FileID)
		case follows(m) && stays[m.contentID()]:
			left.passedOver = append(left.passedOver, m.FileID)
		case follows(m):
			left.files, left.companions = append(left.files, m.FileID), append(left.companions, m.FileID)
		}
	}
	return left, nil
}

// groupCaptures gives each file the pairKey the plan would: a photo, its Live
// Photo video and its sidecars share one. key and photoOf are pairLiveVideos'.
// A cancelled ctx cuts it short: check ctx.Err() before using the answer.
func groupCaptures(ctx context.Context, files []masterFile, key func(dir, name string) string) (photoOf map[int]int) {
	deriveAll(ctx, files, Config{})
	for i := range files {
		m := &files[i]
		m.absPath = m.FileDir + "/" + m.FileName
		m.device = caseName(m.device)
		m.orderHash = m.contentID()
	}
	captureDirs(files, nil, Config{})
	return pairLiveVideos(files, key)
}

// copiedPhotos is the photos in the library, to tell which of them a file not
// copied yet was taken with. A copy forgets the folder a photo came from and
// keeps its name, but for a _N, and its metadata.
type copiedPhotos struct {
	contents map[string]bool
	byStem   map[string][]*masterFile
	places   map[string]bool // placeKey of each
}

func loadCopiedPhotos(ctx context.Context, q sqlx.QueryerContext) (copiedPhotos, error) {
	var files []masterFile
	if err := sqlx.SelectContext(ctx, q, &files, masterColumns+` WHERE fr.placed = 1 AND fr.media_type NOT IN (?, ?)`,
		classifier.MediaTypeVideo, classifier.MediaTypeSidecar); err != nil {
		return copiedPhotos{}, fmt.Errorf("read the photos in the library: %w", err)
	}
	deriveAll(ctx, files, Config{})
	c := copiedPhotos{contents: map[string]bool{}, byStem: map[string][]*masterFile{}, places: map[string]bool{}}
	for i := range files {
		m := &files[i]
		m.device = caseName(m.device)
		c.contents[m.contentID()] = true
		c.places[placeKey(m.FileDir+"/"+m.FileName)] = true
		// any _N may be the copy's or the camera's: take the name with and without
		stem := copiedStem(m.FileName)
		for {
			c.byStem[stem] = append(c.byStem[stem], m)
			cut := strings.LastIndexByte(stem, '_')
			if cut < 0 || strings.Trim(stem[cut+1:], "0123456789") != "" {
				break
			}
			stem = stem[:cut]
		}
	}
	return c, nil
}

// copiedStem is captureStem of name as a copy spells it.
func copiedStem(name string) string {
	return nameKey(captureStem(path.SanitizeFileName(name)))
}

// hold reports whether the library holds m itself or a photo of m's capture, by
// what captureDirs asks of one: name, and time and device where both are known.
// Taking one too many only copies a companion that could have stayed behind.
func (c copiedPhotos) hold(m *masterFile) bool {
	return c.contents[m.contentID()] || slices.ContainsFunc(c.byStem[copiedStem(m.FileName)], func(p *masterFile) bool {
		if m.device != "" && p.device != "" && m.device != p.device {
			return false
		}
		return !m.hasExifTime() || !p.hasExifTime() || m.takenAt.Sub(p.takenAt).Abs() <= captureAgreementWindow
	})
}

// placeKey is the captureKey of a library path: a photo and its sidecar share it.
func placeKey(p string) string {
	dir, name := splitLast(p)
	return nameKey(captureKey(dir, name))
}

// plannedSidecars is where the plan has the sidecars not copied yet, and the
// photos left out it still holds.
type plannedSidecars struct {
	target   map[int64]string // of sidecars; "" in the orphan folder
	photos   map[int64]bool
	contents map[string]bool // of photos
}

func loadPlannedSidecars(ctx context.Context, q sqlx.QueryerContext) (plannedSidecars, error) {
	var rows []struct {
		masterFile
		Target string `db:"target_path"`
		Level  string `db:"level"`
	}
	if err := sqlx.SelectContext(ctx, q, &rows, `
		SELECT fr.id, fr.media_type, fm.file_hash, fm.file_sha256, ve.target_path, fn.level
		FROM virtual_fs_entries ve JOIN folder_nodes fn ON fn.id = ve.node_id
		JOIN file_registry fr ON fr.id = ve.file_id JOIN file_metadata fm ON fm.file_id = fr.id
		WHERE fr.placed = 0 AND (fr.media_type = ? OR fm.file_hash IN (SELECT file_hash FROM left_out))`,
		classifier.MediaTypeSidecar); err != nil {
		return plannedSidecars{}, fmt.Errorf("read the sidecars planned: %w", err)
	}
	p := plannedSidecars{target: map[int64]string{}, photos: map[int64]bool{}, contents: map[string]bool{}}
	for _, r := range rows {
		switch {
		case r.MediaType != classifier.MediaTypeSidecar:
			p.photos[r.FileID], p.contents[r.contentID()] = true, true
		case r.Level == LevelOrphan:
			p.target[r.FileID] = ""
		default:
			p.target[r.FileID] = r.Target
		}
	}
	return p, nil
}

// withCopied reports whether the plan shows sidecar m, beside the left-out
// photos out, to go with a copied photo of that name taken at another time. Its
// folder can't tell any more: the copied photo has left it. The plan does, by
// having paired m with neither photo, or, made without out, with the copied one.
func (p plannedSidecars) withCopied(m *masterFile, out []*masterFile, copied copiedPhotos) bool {
	target, ok := p.target[m.FileID]
	if !ok {
		return false
	}
	if target != "" {
		// with a photo of out in the plan, it was paired with that one
		return copied.places[placeKey(target)] &&
			!slices.ContainsFunc(out, func(o *masterFile) bool { return p.photos[o.FileID] })
	}
	// a photo of out planned from another folder was never there to pair with
	return len(copied.byStem[copiedStem(m.FileName)]) > 0 &&
		!slices.ContainsFunc(out, func(o *masterFile) bool { return !p.photos[o.FileID] && p.contents[o.contentID()] })
}

// waitingLeftOut is the SQL condition for a file fr, its metadata fm, left out
// and not in the library, by another copy of it either.
var waitingLeftOut = `fr.placed = 0 AND ` + db.LeftOut("fr.id") + ` AND NOT EXISTS (
	SELECT 1 FROM file_metadata twin JOIN file_registry copied ON copied.id = twin.file_id AND copied.placed = 1
	WHERE twin.file_hash = fm.file_hash AND twin.file_sha256 = fm.file_sha256)`

// LeftOutFound counts the files scans after lastScan found that are left out:
// every copy and companion, as a scan counts files, but none the library holds.
func LeftOutFound(ctx context.Context, database *db.DB, lastScan int64) (n int, err error) {
	if err := database.SQL.GetContext(ctx, &n, `SELECT count(*)
		FROM file_registry fr JOIN file_metadata fm ON fm.file_id = fr.id
		WHERE fr.last_seen_scan > ? AND `+waitingLeftOut, lastScan); err != nil {
		return 0, fmt.Errorf("count the files left out: %w", err)
	}
	return n, nil
}

// leftOutPaths is every content left out and not in the library, one source
// path for each.
func leftOutPaths(ctx context.Context, database *db.DB) ([]string, error) {
	var paths []string
	if err := database.SQL.SelectContext(ctx, &paths, `
		SELECT MIN(fr.file_dir || '/' || fr.file_name) AS source_path
		FROM file_registry fr JOIN file_metadata fm ON fm.file_id = fr.id
		WHERE `+waitingLeftOut+`
		GROUP BY fm.file_hash, fm.file_sha256 ORDER BY source_path`); err != nil {
		return nil, fmt.Errorf("list the files left out: %w", err)
	}
	return paths, nil
}

// LeftOutRow is the review's Left out row: how many files are left out, each
// content once, with samples. NodeFiles lists them. FileCount 0 is no row.
func LeftOutRow(ctx context.Context, database *db.DB) (Node, error) {
	paths, err := leftOutPaths(ctx, database)
	if err != nil {
		return Node{}, err
	}
	return Node{
		ID: LeftOutID, Name: "Left out", Level: LevelLeftOut,
		FileCount: len(paths), Samples: paths[:min(len(paths), maxSamples)],
	}, nil
}

// Shown is tree without the folders that hold only files left out.
func Shown(tree []Node) []Node {
	tree = slices.DeleteFunc(tree, func(n Node) bool { return n.FileCount == 0 })
	for i := range tree {
		tree[i].Children = Shown(tree[i].Children)
	}
	return tree
}
