package vfs

// The files of one shot as one item, a Live Photo and its video too, for a front
// end that shows them so. Worked out when asked, by the plan's own rules
// (sameShot, pairLiveVideos), and stored nowhere: on disk, in the plan and in
// FileCount they stay files of their own.

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"github.com/jmoiron/sqlx"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
	"github.com/jammutkarsh/wandersort/pkg/db"
	wspath "github.com/jammutkarsh/wandersort/pkg/path"
)

// LivePair is a Live Photo's two files, as native paths. A photo is in one pair
// at most, and so is a video.
type LivePair struct {
	Photo, Video     string
	VideoContent     string // the video's file_hash
	photoID, videoID int64  // their file_registry ids
}

// Items is which files of a list a person sees as one item. A file in none of
// it is an item of its own, but for a sidecar, which is no item.
type Items struct {
	Pairs []LivePair
	Shots []Shot // Live Photos too
}

// Shot is the two files or more of one press of the shutter (sameShot): an
// original, its RAW or JPG, its edit, and their Live Photo videos.
type Shot struct {
	Files   []string // native paths, the one on show first (byShow)
	folders []int64  // the stored folder holding each in the plan; nil once copied
	ids     []int64
}

// PlannedItems is the items of the plan's tree (BuildTree), their files in one
// folder of it or more, as source paths. A file hidden (Waiting), or whose copy
// failed, is in none.
func PlannedItems(ctx context.Context, database *db.DB) (Items, error) {
	waiting, err := LoadWaiting(ctx, database)
	if err != nil {
		return Items{}, err
	}
	inReview, args := waiting.InReview("fr")
	files, err := readFiles(ctx, database.SQL, `
		WHERE fr.id IN (SELECT file_id FROM virtual_fs_entries)
		AND `+inReview+`
		ORDER BY fr.file_dir, fr.file_name, fr.volume_uuid`, args...)
	if err != nil {
		return Items{}, fmt.Errorf("read the files planned: %w", err)
	}
	var entries []struct {
		FileID int64 `db:"file_id"`
		Folder int64 `db:"node_id"`
	}
	if err := database.SQL.SelectContext(ctx, &entries, `SELECT file_id, node_id FROM virtual_fs_entries`); err != nil {
		return Items{}, fmt.Errorf("read the planned files' folders: %w", err)
	}
	if err := readWith(ctx, database.SQL, waiting, files); err != nil {
		return Items{}, err
	}
	folderOf := make(map[int64]int64, len(entries))
	for _, e := range entries {
		folderOf[e.FileID] = e.Folder
	}
	items, err := itemsOf(ctx, files, captureKey)
	if err != nil {
		return Items{}, err
	}
	for i, shot := range items.Shots {
		for _, id := range shot.ids {
			items.Shots[i].folders = append(items.Shots[i].folders, folderOf[id])
		}
	}
	return items, nil
}

// CopiedItems is the items of the library, their files in one folder of it or
// more, and every file of it in the order a person sees them (byTime), as
// library-relative paths. The folder they were copied from isn't
// recorded any more, so a file's shot is looked for in the whole
// library, and a video with neither an id nor a capture time of its own is in no
// pair: two file dates could join two strangers of one name.
func CopiedItems(ctx context.Context, database *db.DB) (items Items, inOrder []string, err error) {
	files, err := readFiles(ctx, database.SQL, `
		WHERE fr.placed = 1 ORDER BY fr.file_dir, fr.file_name`)
	if err != nil {
		return Items{}, nil, fmt.Errorf("read the library's files: %w", err)
	}
	var known, strays []masterFile
	for _, m := range files {
		if m.MediaType == classifier.MediaTypeVideo && !m.hasExifTime() && m.liveID() == "" {
			strays = append(strays, m)
		} else {
			known = append(known, m)
		}
	}
	key := func(_, name string) string { return captureStem(name) }
	if items, err = itemsOf(ctx, known, key); err != nil {
		return Items{}, nil, err
	}
	groupCaptures(ctx, strays, key) // alone, so with no photo
	if ctx.Err() != nil {
		return Items{}, nil, ctx.Err()
	}
	for _, m := range byTime(slices.Concat(known, strays), key) {
		inOrder = append(inOrder, nativePath(m))
	}
	return items, inOrder, nil
}

// itemsOf is the items of files, in path order; key is pairLiveVideos'.
func itemsOf(ctx context.Context, files []masterFile, key func(dir, name string) string) (Items, error) {
	pairs, err := livePairs(ctx, files, key)
	if err != nil {
		return Items{}, err
	}
	shot := shotOf(files, key)
	at := make(map[int64]int, len(files))
	members := map[int][]shown{} // by shot
	for i := range files {
		m := &files[i]
		at[m.FileID] = i
		if isPhoto(m) {
			members[shot[i]] = append(members[shot[i]], shown{m, m})
		}
	}
	for _, p := range pairs {
		photo := at[p.photoID]
		members[shot[photo]] = append(members[shot[photo]], shown{&files[at[p.videoID]], &files[photo]})
	}
	items := Items{Pairs: pairs}
	for _, i := range slices.Sorted(maps.Keys(members)) {
		if len(members[i]) < 2 {
			continue
		}
		slices.SortStableFunc(members[i], byShow)
		var s Shot
		for _, f := range members[i] {
			s.Files, s.ids = append(s.Files, nativePath(f.file)), append(s.ids, f.file.FileID)
		}
		items.Shots = append(items.Shots, s)
	}
	return items, nil
}

func nativePath(m *masterFile) string {
	return filepath.Join(wspath.FromSourcePath(m.FileDir), m.FileName)
}

// livePairs pairs the videos of files, in path order, with their photos by the
// plan's rule; key is pairLiveVideos'. Of several videos of one photo it takes
// one with the photo's id, then one in its own folder, then the one of its own
// name, then the first by name; the rest stand alone.
func livePairs(ctx context.Context, files []masterFile, key func(dir, name string) string) ([]LivePair, error) {
	photoOf := groupCaptures(ctx, files, key)
	if ctx.Err() != nil { // cut short, files are left with no time or device
		return nil, ctx.Err()
	}
	byName := func(video int) int {
		if sameLive(&files[photoOf[video]], &files[video]) {
			return 0
		}
		return 1
	}
	otherFolder := func(video int) int {
		if dir, _ := files[video].source(); dir == files[photoOf[video]].FileDir {
			return 0
		}
		return 1
	}
	videos := slices.Sorted(maps.Keys(photoOf))
	slices.SortStableFunc(videos, func(a, b int) int {
		return cmp.Or(cmp.Compare(byName(a), byName(b)), cmp.Compare(otherFolder(a), otherFolder(b)),
			cmp.Compare(otherName(&files[a], &files[photoOf[a]]), otherName(&files[b], &files[photoOf[b]])))
	})
	var pairs []LivePair
	paired := map[int]bool{} // photos
	for _, v := range videos {
		photo, video := &files[photoOf[v]], &files[v]
		// two cards mounted in turn at one path hold different captures
		if _, volume := video.source(); paired[photoOf[v]] || photo.VolumeUUID != volume {
			continue
		}
		paired[photoOf[v]] = true
		pairs = append(pairs, LivePair{Photo: nativePath(photo), Video: nativePath(video), VideoContent: video.FileHash, photoID: photo.FileID, videoID: video.FileID})
	}
	return pairs, nil
}

// capture is one capture's files: a pairKey, of one volume, since two cards
// mounted in turn at one path hold different captures.
type capture struct{ key, volume string }

// capturesOf is which capture each file is in, as the plan groups them: a photo,
// its Live Photo video, edits and sidecars are one. A file on its own has none.
func capturesOf(ctx context.Context, q sqlx.QueryerContext, waiting Waiting, fileIDs []int64) (map[int64]capture, error) {
	list, err := json.Marshal(fileIDs)
	if err != nil {
		return nil, err
	}
	files, err := readFiles(ctx, q, `
		WHERE fr.id IN (SELECT value FROM json_each(?))
		ORDER BY fr.file_dir, fr.file_name, fr.volume_uuid`, string(list))
	if err != nil {
		return nil, fmt.Errorf("read the files of one name: %w", err)
	}
	if err := readWith(ctx, q, waiting, files); err != nil {
		return nil, err
	}
	groupCaptures(ctx, files, captureKey)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	out := map[int64]capture{}
	for _, m := range files {
		if m.pairKey != "" {
			_, volume := m.source()
			out[m.FileID] = capture{m.pairKey, volume}
		}
	}
	return out, nil
}

// withPhoto is an SQL join of the photo of another folder that a planned file vfe
// goes with, as goWithCopies found, while that photo waits to be copied too.
func (w Waiting) withPhoto() (string, []any) {
	waits, args := w.Files("photo")
	return `file_registry photo ON photo.id = vfe.with_photo AND ` + waits, args
}

// readWith gives files the photos of other folders that the plan has them go with.
func readWith(ctx context.Context, q sqlx.QueryerContext, waiting Waiting, files []masterFile) error {
	withPhoto, args := waiting.withPhoto()
	var rows []struct {
		FileID int64  `db:"file_id"`
		With   int64  `db:"with_photo"`
		Dir    string `db:"file_dir"`
		Volume string `db:"volume_uuid"`
	}
	if err := sqlx.SelectContext(ctx, q, &rows, `SELECT vfe.file_id, vfe.with_photo, photo.file_dir, photo.volume_uuid
		FROM virtual_fs_entries vfe JOIN `+withPhoto, args...); err != nil {
		return fmt.Errorf("read the photos of other folders: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	at := make(map[int64]*masterFile, len(files))
	for i := range files {
		at[files[i].FileID] = &files[i]
	}
	for _, r := range rows {
		if m := at[r.FileID]; m != nil {
			m.with, m.photoDir, m.photoVolume = r.With, r.Dir, r.Volume
		}
	}
	return nil
}

// PlannedSidecars is how many edit sidecars each stored folder of the plan's
// tree has itself, by its id, those hidden (Waiting) or that failed to copy not counted.
func PlannedSidecars(ctx context.Context, database *db.DB) (map[int64]int, error) {
	waiting, err := LoadWaiting(ctx, database)
	if err != nil {
		return nil, err
	}
	inReview, args := waiting.InReview("fr")
	var rows []struct {
		Folder int64 `db:"node_id"`
		Files  int   `db:"files"`
	}
	if err := database.SQL.SelectContext(ctx, &rows, `
		SELECT vfe.node_id, count(*) AS files
		FROM virtual_fs_entries vfe JOIN file_registry fr ON fr.id = vfe.file_id
		WHERE fr.media_type = ? AND `+inReview+`
		GROUP BY vfe.node_id`, append([]any{classifier.MediaTypeSidecar}, args...)...); err != nil {
		return nil, fmt.Errorf("count the sidecars planned: %w", err)
	}
	sidecars := make(map[int64]int, len(rows))
	for _, r := range rows {
		sidecars[r.Folder] = r.Files
	}
	return sidecars, nil
}

// ItemCounts is how many items each folder of tree holds, its subfolders
// included, by Node.ID: its files, but for sidecars, with those of one shot that
// are there counted once. tree may carry any review edits.
func ItemCounts(tree []Node, shots []Shot, sidecars map[int64]int) map[int64]int {
	counts := map[int64]int{}
	chains := map[int64][]int64{} // stored folder → the tree's folders from the top down to where its files are
	var walk func(nodes []Node, above []int64)
	walk = func(nodes []Node, above []int64) {
		for _, n := range nodes {
			counts[n.ID] = n.FileCount
			chain := append(slices.Clone(above), n.ID)
			chains[n.ID] = chain
			for _, id := range n.MergedIDs {
				chains[id] = chain
			}
			walk(n.Children, chain)
		}
	}
	walk(tree, nil)
	for folder, files := range sidecars {
		for _, id := range chains[folder] {
			counts[id] -= files
		}
	}
	for _, shot := range shots {
		files := map[int64]int{} // of the shot, in each folder
		for _, folder := range shot.folders {
			for _, id := range chains[folder] {
				files[id]++
			}
		}
		for id, n := range files {
			counts[id] -= n - 1
		}
	}
	return counts
}
