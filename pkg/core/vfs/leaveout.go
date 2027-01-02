package vfs

// Files left out by content. left_out holds what the user said, and the other
// photos of the same shot (sameShot), which go and come back together; db.LeftOut
// matches files against it, so no file of a listed content is ever missed.
// left_out_companions is the videos and sidecars that go with those photos, and
// left_out_as_is the files of a listed content that are copied all the same, as
// their folder is copied as is: both worked out here and nowhere else.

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

// LeaveOutAnswer is what LeaveOut did with the contents it was given.
type LeaveOutAnswer struct {
	// Added is the contents not left out before, what an undo puts back: those
	// asked for and the other photos of their shots.
	Added []string
	// Unknown is those no file in the library's records has. They are not saved.
	Unknown []string
	// AsIs is those that are copied all the same: a file with one waits in a
	// folder copied as is, which is copied whole. One found nowhere else is not
	// saved; one that is keeps the files elsewhere out, and is in Added too.
	AsIs []string
}

// LeaveOut keeps every file of the given contents (file_hash), and of the other
// photos of their shots, out of the library, but those in folders copied as is,
// saying why in label. A content left out before keeps its first label and
// date. The plan's folders stay as they are, so review edits do too. rules is
// the library's folder rules.
func LeaveOut(ctx context.Context, database *db.DB, rules []config.FolderRule, contents []string, label string) (answer LeaveOutAnswer, err error) {
	err = database.Writer.WriteSync(ctx, func(ctx context.Context, tx *sqlx.Tx) error {
		answer = LeaveOutAnswer{}
		asIs, only, err := waitingAsIs(ctx, tx, rules, contents)
		if err != nil {
			return err
		}
		answer.AsIs = asIs
		// one JSON value however many contents: SQLite bounds the variables of a statement
		list, err := json.Marshal(slices.DeleteFunc(slices.Clone(contents), func(c string) bool { return only[c] }))
		if err != nil {
			return err
		}
		if err := tx.SelectContext(ctx, &answer.Unknown, `SELECT DISTINCT value FROM json_each(?)
			WHERE value NOT IN (SELECT file_hash FROM file_metadata) AND value NOT IN (SELECT file_hash FROM left_out)`, string(list)); err != nil {
			return fmt.Errorf("look for unknown contents: %w", err)
		}
		if err := tx.SelectContext(ctx, &answer.Added, `INSERT INTO left_out (file_hash, label, added_at)
			SELECT value, ?, ? FROM json_each(?) WHERE value IN (SELECT file_hash FROM file_metadata)
			ON CONFLICT (file_hash) DO NOTHING RETURNING file_hash`, label, db.FormatTime(time.Now()), string(list)); err != nil {
			return fmt.Errorf("record contents: %w", err)
		}
		if len(answer.Added) == 0 {
			return nil
		}
		left, err := workOutLeftOut(ctx, tx, rules, nil)
		if err != nil {
			return err
		}
		// the others of the shots asked for: one left out in part by an earlier
		// version is completed on the list, but no undo of this call is for it
		var others []string
		added, asked := map[string]bool{}, map[string]bool{}
		for _, c := range answer.Added {
			added[c] = true
		}
		for _, p := range left.shots {
			if added[p.Content] {
				asked[p.Shot] = true
			}
		}
		for _, p := range left.shots {
			if p.isNew && asked[p.Shot] {
				others = append(others, p.Content)
			}
		}
		othersAsIs, _, err := waitingAsIs(ctx, tx, rules, others)
		if err != nil {
			return err
		}
		answer.Added, answer.AsIs = append(answer.Added, others...), append(answer.AsIs, othersAsIs...)
		return writeLeftOut(ctx, tx, left)
	})
	if err != nil {
		return LeaveOutAnswer{}, fmt.Errorf("leave files out: %w", err)
	}
	return answer, nil
}

// waitingAsIs is which contents, none of them in the library yet, have a file in
// a folder copied as is; only is those with a file nowhere else.
func waitingAsIs(ctx context.Context, tx *sqlx.Tx, rules []config.FolderRule, contents []string) (asIs []string, only map[string]bool, err error) {
	list, err := json.Marshal(contents)
	if err != nil {
		return nil, nil, err
	}
	var files []struct {
		Content string `db:"file_hash"`
		Dir     string `db:"file_dir"`
	}
	if err := tx.SelectContext(ctx, &files, `SELECT DISTINCT fm.file_hash, fr.file_dir
		FROM file_metadata fm JOIN file_registry fr ON fr.id = fm.file_id
		WHERE fm.file_hash IN (SELECT value FROM json_each(?)) AND NOT EXISTS (
			SELECT 1 FROM file_metadata twin JOIN file_registry copied ON copied.id = twin.file_id AND copied.placed = 1
			WHERE twin.file_hash = fm.file_hash)
		ORDER BY fm.file_hash`, string(list)); err != nil {
		return nil, nil, fmt.Errorf("look for files in folders copied as is: %w", err)
	}
	copiedAsIs := asIsFolders(rules)
	only = map[string]bool{}
	for _, f := range files {
		if copiedAsIs(f.Dir) && !slices.Contains(asIs[max(len(asIs)-1, 0):], f.Content) {
			asIs = append(asIs, f.Content)
			only[f.Content] = true
		}
	}
	for _, f := range files {
		if !copiedAsIs(f.Dir) {
			delete(only, f.Content)
		}
	}
	return asIs, only, nil
}

// AsIsWaits reports whether a photo left out, that stays as its folder is copied
// as is, has no place in the plan: a scan stopped before its plan found it, or
// the plan took a copy elsewhere, hidden now. A copy would bring in neither; the
// next plan takes this one, from the records alone.
func AsIsWaits(ctx context.Context, database *db.DB) (waits bool, err error) {
	if err := database.SQL.GetContext(ctx, &waits, `SELECT EXISTS (
		SELECT 1 FROM left_out_as_is stays
		JOIN file_registry fr ON fr.id = stays.file_id AND fr.placed = 0
		JOIN file_metadata fm ON fm.file_id = fr.id
		WHERE fr.id NOT IN (SELECT file_id FROM virtual_fs_entries) AND NOT EXISTS (
			SELECT 1 FROM file_metadata fm2 JOIN file_registry twin ON twin.id = fm2.file_id
			WHERE fm2.file_hash = fm.file_hash AND fm2.file_sha256 IS fm.file_sha256 AND (twin.placed = 1
				OR (twin.id IN (SELECT file_id FROM left_out_as_is) AND twin.id IN (SELECT file_id FROM virtual_fs_entries)))))`); err != nil {
		return false, fmt.Errorf("look for photos copied as is without a place in the plan: %w", err)
	}
	return waits, nil
}

// asIsFolders tells whether rules copy the files right in a folder as is: under
// a copy-as-is rule and no ignored folder.
func asIsFolders(rules []config.FolderRule) func(dir string) bool {
	settings := config.Settings{FolderRules: rules}
	known := map[string]bool{}
	return func(dir string) bool {
		is, ok := known[dir]
		if !ok {
			is = CopiedAsIsTo(rules, dir) != "" && !under(dir, settings.IgnoredFolders())
			known[dir] = is
		}
		return is
	}
}

// under reports whether dir is one of folders or inside one.
func under(dir string, folders []string) bool {
	return slices.ContainsFunc(folders, func(folder string) bool {
		return dir == folder || strings.HasPrefix(dir, strings.TrimSuffix(folder, "/")+"/")
	})
}

// PutBack takes contents, and the other photos of their shots, off the list of
// those left out. Their files are where the plan had them, review edits
// included; replan true means a plan made since has no place for some of them,
// and nothing was changed: Propose, given the contents, puts them back.
func PutBack(ctx context.Context, database *db.DB, rules []config.FolderRule, contents []string) (replan bool, err error) {
	err = database.Writer.WriteSync(ctx, func(ctx context.Context, tx *sqlx.Tx) error {
		still, err := workOutLeftOut(ctx, tx, rules, contents)
		if err != nil {
			return err
		}
		list, err := json.Marshal(still.files)
		if err != nil {
			return err
		}
		ignored, args := db.UnderAny("fr.file_dir", config.Settings{FolderRules: rules}.IgnoredFolders())
		var unplanned bool
		if err := tx.GetContext(ctx, &unplanned, `SELECT EXISTS (
			SELECT 1 FROM file_registry fr JOIN file_metadata fm ON fm.file_id = fr.id
			WHERE fr.placed = 0 AND `+db.LeftOut("fr.id")+`
			AND fr.id NOT IN (SELECT value FROM json_each(?)) AND NOT `+ignored+`
			AND NOT EXISTS (
				SELECT 1 FROM file_metadata twin JOIN virtual_fs_entries ve ON ve.file_id = twin.file_id
				WHERE twin.file_hash = fm.file_hash AND twin.file_sha256 = fm.file_sha256))`,
			append([]any{string(list)}, args...)...); err != nil {
			return fmt.Errorf("look for the files in the plan: %w", err)
		}
		if unplanned {
			return errNotPlanned
		}
		if err := dropLeftOut(ctx, tx, still.back); err != nil {
			return err
		}
		return writeLeftOut(ctx, tx, still)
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
// rules alone, and works out again what they decide of the files left out: a
// folder copied as is brings its own, and a companion stays for a file of the
// same content elsewhere only while that file's folder isn't ignored. changed is
// whether a review shows other files for it: those, or the files of a folder
// ignored or no longer ignored (Waiting). rules, the ones to match folders by, is
// asked for only when something is left out.
func SaveFolderRules(ctx context.Context, database *db.DB, before, settings config.Settings, rules func() []config.FolderRule) (changed bool, err error) {
	var any bool
	if err := database.SQL.GetContext(ctx, &any, `SELECT EXISTS (SELECT 1 FROM left_out)`); err != nil {
		return false, fmt.Errorf("read what is left out: %w", err)
	}
	var folders []config.FolderRule
	if any {
		folders = rules()
	}
	err = database.Writer.WriteSync(ctx, func(ctx context.Context, tx *sqlx.Tx) error {
		was, err := WaitingUnder(before).keptOut(ctx, tx)
		if err != nil {
			return err
		}
		if err := config.WriteFolderRules(ctx, tx, before, settings); err != nil {
			return err
		}
		if any {
			left, err := workOutLeftOut(ctx, tx, folders, nil)
			if err != nil {
				return err
			}
			if err := writeLeftOut(ctx, tx, left); err != nil {
				return err
			}
		}
		is, err := WaitingUnder(settings).keptOut(ctx, tx)
		changed = !slices.Equal(was, is)
		return err
	})
	return changed, err
}

// keptOut is what the folder rules keep out of the review, to compare: what
// writeLeftOut wrote, and the files to copy or left out that are in an ignored folder.
func (w Waiting) keptOut(ctx context.Context, tx *sqlx.Tx) (rows []string, err error) {
	ignored, args := w.inIgnored("fr")
	if err := tx.SelectContext(ctx, &rows, `SELECT 'companion ' || file_id AS written FROM left_out_companions
		UNION ALL SELECT 'as is ' || file_id FROM left_out_as_is
		UNION ALL SELECT 'content ' || file_hash FROM left_out
		UNION ALL SELECT 'ignored ' || fr.id FROM file_registry fr WHERE fr.placed = 0 AND `+ignored+`
			AND (fr.id IN (SELECT file_id FROM virtual_fs_entries) OR `+db.LeftOut("fr.id")+`)
		ORDER BY written`, args...); err != nil {
		return nil, fmt.Errorf("read what is kept out of the review: %w", err)
	}
	return rows, nil
}

// writeLeftOut records left's shots, and its companions and files copied as is,
// those still in the library's records.
func writeLeftOut(ctx context.Context, tx *sqlx.Tx, left leftOut) error {
	shots, err := json.Marshal(left.shots)
	if err != nil {
		return err
	}
	// a photo new to the list says what the one it goes with does
	if _, err := tx.ExecContext(ctx, `INSERT INTO left_out (file_hash, label, added_at, shot)
		SELECT photo.value ->> 'content', lo.label, lo.added_at, photo.value ->> 'shot'
		FROM json_each(?) photo JOIN left_out lo ON lo.file_hash = photo.value ->> 'with'
		WHERE true ON CONFLICT (file_hash) DO UPDATE SET shot = excluded.shot`, string(shots)); err != nil {
		return fmt.Errorf("record the shots left out: %w", err)
	}
	for table, files := range map[string][]int64{"left_out_companions": left.companions, "left_out_as_is": left.asIs} {
		list, err := json.Marshal(files)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table); err != nil {
			return fmt.Errorf("clear %s: %w", table, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO `+table+` (file_id)
			SELECT value FROM json_each(?) WHERE value IN (SELECT id FROM file_registry)`, string(list)); err != nil {
			return fmt.Errorf("record %s: %w", table, err)
		}
	}
	return nil
}

// leftOut is the unplaced files left_out keeps out, whatever folder they are in.
type leftOut struct {
	files []int64 // all of them: every file of a listed content but asIs, and companions
	// companions is the Live Photo videos and sidecars out only for their photo,
	// every copy of them
	companions []int64
	// passedOver is the companions that stay in because a file of the same
	// content stands on its own elsewhere: the plan takes that one
	passedOver []int64
	// shots is every listed photo that is one of several of its shot
	shots []shotPhoto
	// back is what a put-back takes off the list: what was asked for and the rest
	// of the shots
	back []string
	// asIs is the files of a listed content in a folder copied as is: they stay
	asIs []int64
}

// shotPhoto is one photo of a shot left out.
type shotPhoto struct {
	Content string `json:"content"`
	Shot    string `json:"shot"` // names the shot: the same for all its photos
	With    string `json:"with"` // a photo of the shot that was on the list
	isNew   bool   // Content was not
}

// workOutLeftOut is what left_out, less the contents being put back, keeps out:
// the photos of one shot all or none, but one the library holds already. A
// video goes with its own photo, unless another photo of the capture stays that
// has no video, or one is in the library. A sidecar stays while any other photo
// of its capture does or is in the library, and where the plan shows it to be a
// copied photo's (withCopied). Both stay while a file of the same content stands
// on its own outside the ignored folders: a content is out everywhere or
// nowhere. One found alone doesn't stand on its own when the plan would have it
// go with the photo left out (leftAlone). A folder copied as is is copied whole:
// every file in it stays.
func workOutLeftOut(ctx context.Context, q sqlx.QueryerContext, rules []config.FolderRule, puttingBack []string) (left leftOut, err error) {
	var list []listedContent
	if err := sqlx.SelectContext(ctx, q, &list, `SELECT file_hash, COALESCE(shot, '') AS shot FROM left_out ORDER BY rowid`); err != nil {
		return left, fmt.Errorf("read what is left out: %w", err)
	}
	back, tiedToBack := map[string]bool{}, map[string]bool{}
	for _, c := range puttingBack {
		back[c] = true
	}
	for _, l := range list {
		if back[l.Content] && l.Shot != "" {
			tiedToBack[l.Shot] = true
		}
	}
	if !slices.ContainsFunc(list, func(l listedContent) bool { return !back[l.Content] && !tiedToBack[l.Shot] }) {
		for _, l := range list {
			left.back = append(left.back, l.Content)
		}
		return left, nil // nothing is left out any more: no file to read
	}

	// ponytail: reads every file not copied yet, about 1 s for 100,000; read only
	// the folders holding a listed content if that bites
	//
	// before election: a companion sits beside its photo, whichever duplicate
	// of the photo the plan takes
	files, err := readFiles(ctx, q, `
		WHERE fr.placed = 0 ORDER BY fr.file_dir, fr.file_name, fr.volume_uuid`)
	if err != nil {
		return left, fmt.Errorf("read the files not copied yet: %w", err)
	}
	photoOf := groupCaptures(ctx, files, captureKey)
	if ctx.Err() != nil {
		return left, ctx.Err()
	}

	captureOf := func(m *masterFile) capture { return capture{m.pairKey, m.VolumeUUID} }
	copied, err := loadCopiedPhotos(ctx, q)
	if err != nil {
		return left, err
	}
	copiedAsIs := asIsFolders(rules)
	// a file copied as is, or of a photo the library holds, stays: it takes no
	// other photo out with it
	shots := wholeShots(list, files, func(m *masterFile) bool {
		return isPhoto(m) && !copiedAsIs(m.FileDir) && !copied.contents[m.contentID()]
	})
	// by the files too: photos left out one by one may not be tied yet
	shotsBack := map[string]bool{}
	for _, p := range shots {
		if back[p.Content] {
			shotsBack[p.Shot] = true
		}
	}
	listed := map[string]bool{}
	for _, l := range list {
		listed[l.Content] = !back[l.Content]
	}
	for _, p := range shots {
		if listed[p.Content] = !shotsBack[p.Shot]; listed[p.Content] {
			left.shots = append(left.shots, p)
		}
	}
	for _, l := range list {
		if !listed[l.Content] {
			left.back = append(left.back, l.Content)
		}
	}
	asIsContents := map[string]bool{}
	for i := range files {
		if m := &files[i]; listed[m.FileHash] && copiedAsIs(m.FileDir) {
			left.asIs = append(left.asIs, m.FileID)
			asIsContents[m.contentID()] = true
		}
	}
	isListed := func(m *masterFile) bool { return listed[m.FileHash] && !copiedAsIs(m.FileDir) }
	photoOut, photoStays := map[capture][]*masterFile{}, map[capture]bool{}
	for i := range files {
		if m := &files[i]; m.pairKey != "" && isPhoto(m) {
			if isListed(m) {
				photoOut[captureOf(m)] = append(photoOut[captureOf(m)], m)
			} else {
				photoStays[captureOf(m)] = true
			}
		}
	}
	// a video goes with its own photo, unless another of the capture stays that
	// has none; one the library holds, or will from a folder copied as is, stays
	hasVideo := map[int]bool{}
	for _, photo := range photoOf {
		hasVideo[photo] = true
	}
	otherLive := otherLiveIn(files)
	photosOf := map[capture][]int{}
	for i := range files {
		if m := &files[i]; m.pairKey != "" && isPhoto(m) && (!isListed(m) || asIsContents[m.contentID()] || copied.contents[m.contentID()]) {
			photosOf[captureOf(m)] = append(photosOf[captureOf(m)], i)
		}
	}
	keepsVideo := func(i int) bool {
		v := &files[i]
		return copied.hold(v) || slices.ContainsFunc(photosOf[captureOf(v)], func(photo int) bool {
			own, ok := photoOf[i]
			return ok && photo == own || !hasVideo[photo] && !otherLive(&files[photo], v)
		})
	}
	// one the library holds, or will from a folder copied as is, stays, on the
	// list or not
	for c, photos := range photoOut {
		photoStays[c] = photoStays[c] || slices.ContainsFunc(photos, func(m *masterFile) bool {
			return asIsContents[m.contentID()] || copied.hold(m)
		})
	}
	planned, err := loadPlannedSidecars(ctx, q)
	if err != nil {
		return left, err
	}
	follows := func(i int) bool {
		m := &files[i]
		c := captureOf(m)
		if isPhoto(m) || len(photoOut[c]) == 0 {
			return false
		}
		if m.MediaType == classifier.MediaTypeVideo {
			return !keepsVideo(i)
		}
		return !photoStays[c] && !planned.withCopied(m, photoOut[c], copied)
	}
	ignored := config.Settings{FolderRules: rules}.IgnoredFolders()
	goesWith := map[string][]*masterFile{} // the photos left out, by the content of what follows them
	for i := range files {
		if m := &files[i]; follows(i) {
			goesWith[m.contentID()] = append(goesWith[m.contentID()], photoOut[captureOf(m)]...)
		}
	}
	joined := joinedByPlan(files, goesWith, ignored)
	// leftAlone is a copy with no photo beside it, of a content the plan would
	// have go with a photo left out, unless it is a copied photo's
	leftAlone := func(m *masterFile) bool {
		id := m.contentID()
		if !joined[id] || under(m.FileDir, ignored) || copiedAsIs(m.FileDir) || photoStays[captureOf(m)] {
			return false
		}
		if m.MediaType == classifier.MediaTypeVideo {
			return !copied.hold(m)
		}
		return !planned.withCopied(m, goesWith[id], copied)
	}
	stays := map[string]bool{} // contents of a file that stands on its own
	for i := range files {
		if m := &files[i]; !isListed(m) && !follows(i) && !leftAlone(m) && !under(m.FileDir, ignored) {
			stays[m.contentID()] = true
		}
	}
	for i := range files {
		switch m := &files[i]; {
		case isListed(m):
			left.files = append(left.files, m.FileID)
		case follows(i) && stays[m.contentID()]:
			left.passedOver = append(left.passedOver, m.FileID)
		case follows(i) || leftAlone(m) && !stays[m.contentID()]:
			left.files, left.companions = append(left.files, m.FileID), append(left.companions, m.FileID)
		}
	}
	return left, nil
}

// joinedByPlan is the contents of goesWith that the plan would have go with one
// of their photos, whichever copies of the two it takes: goWithCopies' rule.
func joinedByPlan(files []masterFile, goesWith map[string][]*masterFile, ignored []string) map[string]bool {
	either := map[string]bool{}
	for id, photos := range goesWith {
		either[id] = true
		for _, p := range photos {
			either[p.contentID()] = true
		}
	}
	var copies []masterFile
	for i := range files {
		if m := &files[i]; either[m.contentID()] && !under(m.FileDir, ignored) {
			copies = append(copies, *m)
		}
	}
	masters, _ := electMasters(copies)
	taken := make(map[string]*masterFile, len(masters))
	for i := range masters {
		taken[masters[i].contentID()] = &masters[i]
	}
	joined := map[string]bool{}
	for id, photos := range goesWith {
		m := taken[id]
		joined[id] = m != nil && slices.ContainsFunc(photos, func(photo *masterFile) bool {
			p := taken[photo.contentID()]
			return p != nil && namedTogether(p, m)
		})
	}
	return joined
}

func isPhoto(m *masterFile) bool {
	return m.MediaType != classifier.MediaTypeVideo && m.MediaType != classifier.MediaTypeSidecar
}

// listedContent is a row of left_out; Shot is "" for a photo known alone.
type listedContent struct {
	Content string `db:"file_hash"`
	Shot    string `db:"shot"`
}

// wholeShots is every shot of several photos that list has one of, by the files
// that count and by what earlier calls found, their files gone since.
func wholeShots(list []listedContent, files []masterFile, counts func(*masterFile) bool) (shots []shotPhoto) {
	with := map[string][]string{} // a content's others
	join := func(a, b string) {
		with[a], with[b] = append(with[a], b), append(with[b], a)
	}
	first := map[string]string{}
	for _, l := range list {
		if of, ok := first[l.Shot]; ok && l.Shot != "" {
			join(of, l.Content)
		} else {
			first[l.Shot] = l.Content
		}
	}
	named := map[string][]*masterFile{}
	for i := range files {
		if m := &files[i]; counts(m) {
			key := captureKey(m.FileDir, m.FileName)
			for _, o := range named[key] {
				if o.FileHash != m.FileHash && sameShot(o, m) {
					join(o.FileHash, m.FileHash)
				}
			}
			named[key] = append(named[key], m)
		}
	}
	wasListed, seen := map[string]bool{}, map[string]bool{}
	for _, l := range list {
		wasListed[l.Content] = true
	}
	for _, l := range list {
		if seen[l.Content] || len(with[l.Content]) == 0 {
			continue
		}
		seen[l.Content] = true
		photos := []string{l.Content}
		for i := 0; i < len(photos); i++ {
			for _, o := range with[photos[i]] {
				if !seen[o] {
					seen[o] = true
					photos = append(photos, o)
				}
			}
		}
		for _, p := range photos {
			shots = append(shots, shotPhoto{Content: p, Shot: slices.Min(photos), With: l.Content, isNew: !wasListed[p]})
		}
	}
	return shots
}

// shotWindow is how far apart the times of one shot's photos may be stored.
const shotWindow = time.Second

// sameShot reports whether two photos of one captureKey are one press of the
// shutter: a RAW, its JPG, an edited version. The planner's capture group won't
// do: it takes a photo of unknown time along and allows minutes between two,
// where leaving out a photo nobody asked for is worse than parting two, and it
// parts a RAW from its JPG over a third photo of the name.
func sameShot(a, b *masterFile) bool {
	return a.hasExifTime() && b.hasExifTime() && a.device == b.device && a.takenAt.Sub(b.takenAt).Abs() <= shotWindow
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
	liveIDs  map[string]bool
	byStem   map[string][]*masterFile
	places   map[string]bool // placeKey of each
}

func loadCopiedPhotos(ctx context.Context, q sqlx.QueryerContext) (copiedPhotos, error) {
	files, err := readFiles(ctx, q, ` WHERE fr.placed = 1 AND fr.media_type NOT IN (?, ?)`,
		classifier.MediaTypeVideo, classifier.MediaTypeSidecar)
	if err != nil {
		return copiedPhotos{}, fmt.Errorf("read the photos in the library: %w", err)
	}
	deriveAll(ctx, files, Config{})
	c := copiedPhotos{contents: map[string]bool{}, liveIDs: map[string]bool{}, byStem: map[string][]*masterFile{}, places: map[string]bool{}}
	for i := range files {
		m := &files[i]
		m.device = caseName(m.device)
		c.contents[m.contentID()] = true
		if id := m.liveID(); id != "" {
			c.liveIDs[id] = true
		}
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
// For a video the Live Photo id decides, where both have one.
// Taking one too many only copies a companion that could have stayed behind.
func (c copiedPhotos) hold(m *masterFile) bool {
	video := m.MediaType == classifier.MediaTypeVideo
	return c.contents[m.contentID()] || video && c.liveIDs[m.liveID()] || slices.ContainsFunc(c.byStem[copiedStem(m.FileName)], func(p *masterFile) bool {
		if video && m.liveID() != "" && p.liveID() != "" && m.liveID() != p.liveID() {
			return false
		}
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
			!slices.ContainsFunc(out, func(o *masterFile) bool { return p.contents[o.contentID()] })
	}
	// a photo of out planned from another folder was never there to pair with
	return len(copied.byStem[copiedStem(m.FileName)]) > 0 &&
		!slices.ContainsFunc(out, func(o *masterFile) bool { return !p.photos[o.FileID] && p.contents[o.contentID()] })
}

// leftOut is the SQL condition, with its arguments, for a file fr, its metadata
// fm, that the Left out row shows: left out and not in the library, nor on its way
// there from a folder copied as is, by another copy of it either. None in an
// ignored folder: the review shows nothing of it.
func (w Waiting) leftOut() (string, []any) {
	ignored, args := w.inIgnored("fr")
	return `(fr.placed = 0 AND ` + db.LeftOut("fr.id") + ` AND NOT ` + ignored + ` AND NOT EXISTS (
	SELECT 1 FROM file_metadata twin JOIN file_registry kept ON kept.id = twin.file_id
		AND (kept.placed = 1 OR kept.id IN (SELECT file_id FROM left_out_as_is))
	WHERE twin.file_hash = fm.file_hash AND twin.file_sha256 = fm.file_sha256))`, args
}

// LeftOutFound counts the files scans after lastScan found that are left out:
// every copy and companion, as a scan counts files, but none the library holds.
func LeftOutFound(ctx context.Context, database *db.DB, lastScan int64) (n int, err error) {
	waiting, err := LoadWaiting(ctx, database)
	if err != nil {
		return 0, err
	}
	leftOut, args := waiting.leftOut()
	if err := database.SQL.GetContext(ctx, &n, `SELECT count(*)
		FROM file_registry fr JOIN file_metadata fm ON fm.file_id = fr.id
		WHERE fr.last_seen_scan > ? AND `+leftOut, append([]any{lastScan}, args...)...); err != nil {
		return 0, fmt.Errorf("count the files left out: %w", err)
	}
	return n, nil
}

// leftOutPaths is every content left out and not in the library, one source
// path for each, as they were shot (byTime).
func leftOutPaths(ctx context.Context, database *db.DB) ([]string, error) {
	waiting, err := LoadWaiting(ctx, database)
	if err != nil {
		return nil, err
	}
	leftOut, args := waiting.leftOut()
	files, err := readFiles(ctx, database.SQL, ` WHERE `+leftOut+`
		ORDER BY fr.file_dir, fr.file_name, fr.volume_uuid`, args...)
	if err != nil {
		return nil, fmt.Errorf("list the files left out: %w", err)
	}
	groupCaptures(ctx, files, captureKey)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var paths []string
	listed := map[string]bool{}
	for _, m := range byTime(files, captureKey) {
		if !listed[m.contentID()] {
			listed[m.contentID()] = true
			paths = append(paths, m.absPath)
		}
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

// Shown is tree without the folders that hold only hidden files (Waiting).
func Shown(tree []Node) []Node {
	tree = slices.DeleteFunc(tree, func(n Node) bool { return n.FileCount == 0 })
	for i := range tree {
		tree[i].Children = Shown(tree[i].Children)
	}
	return tree
}
