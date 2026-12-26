package vfs

// Live Photos as one item: which photo and which video belong together, for a
// front end that shows them so. Worked out when asked, by the plan's own rule
// (pairLiveVideos), and stored nowhere: on disk, in the plan and in FileCount
// they stay two files.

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
	// the stored folders holding them in the plan; 0 once copied
	photoFolder, videoFolder int64
}

// PlannedLivePairs is every Live Photo with both files in the plan's tree
// (BuildTree), in one folder of it or two, as source paths. A file left out, or
// whose copy failed, is in no pair.
func PlannedLivePairs(ctx context.Context, database *db.DB) ([]LivePair, error) {
	var files []masterFile
	if err := database.SQL.SelectContext(ctx, &files, masterColumns+`
		WHERE fr.id IN (SELECT file_id FROM virtual_fs_entries)
		AND `+db.PendingTransfer("fr.id")+` AND NOT `+db.LeftOut("fr.id")+`
		ORDER BY fr.file_dir, fr.file_name, fr.volume_uuid`); err != nil {
		return nil, fmt.Errorf("read the files planned: %w", err)
	}
	var entries []struct {
		FileID int64 `db:"file_id"`
		Folder int64 `db:"node_id"`
	}
	if err := database.SQL.SelectContext(ctx, &entries, `SELECT file_id, node_id FROM virtual_fs_entries`); err != nil {
		return nil, fmt.Errorf("read the planned files' folders: %w", err)
	}
	if err := readWith(ctx, database.SQL, files); err != nil {
		return nil, err
	}
	folderOf := make(map[int64]int64, len(entries))
	for _, e := range entries {
		folderOf[e.FileID] = e.Folder
	}
	pairs, err := livePairs(ctx, files, captureKey)
	if err != nil {
		return nil, err
	}
	for i, p := range pairs {
		pairs[i].photoFolder, pairs[i].videoFolder = folderOf[p.photoID], folderOf[p.videoID]
	}
	return pairs, nil
}

// CopiedLivePairs is every Live Photo with both files in the library, in one
// folder of it or two, as library-relative paths. The folder they were copied
// from isn't recorded any more, so a video's photo is looked for in the whole
// library, and a video with neither an id nor a capture time of its own is in no
// pair: two file dates could join two strangers of one name.
func CopiedLivePairs(ctx context.Context, database *db.DB) ([]LivePair, error) {
	var files []masterFile
	if err := database.SQL.SelectContext(ctx, &files, masterColumns+`
		WHERE fr.placed = 1 ORDER BY fr.file_dir, fr.file_name`); err != nil {
		return nil, fmt.Errorf("read the library's files: %w", err)
	}
	files = slices.DeleteFunc(files, func(m masterFile) bool {
		return m.MediaType == classifier.MediaTypeVideo && !m.hasExifTime() && m.liveID() == ""
	})
	return livePairs(ctx, files, func(_, name string) string { return captureStem(name) })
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
	fullPath := func(m *masterFile) string { return filepath.Join(wspath.FromSourcePath(m.FileDir), m.FileName) }
	var pairs []LivePair
	paired := map[int]bool{} // photos
	for _, v := range videos {
		photo, video := &files[photoOf[v]], &files[v]
		// two cards mounted in turn at one path hold different captures
		if _, volume := video.source(); paired[photoOf[v]] || photo.VolumeUUID != volume {
			continue
		}
		paired[photoOf[v]] = true
		pairs = append(pairs, LivePair{Photo: fullPath(photo), Video: fullPath(video), VideoContent: video.FileHash, photoID: photo.FileID, videoID: video.FileID})
	}
	return pairs, nil
}

// capture is one capture's files: a pairKey, of one volume, since two cards
// mounted in turn at one path hold different captures.
type capture struct{ key, volume string }

// capturesOf is which capture each file is in, as the plan groups them: a photo,
// its Live Photo video, edits and sidecars are one. A file on its own has none.
func capturesOf(ctx context.Context, q sqlx.QueryerContext, fileIDs []int64) (map[int64]capture, error) {
	list, err := json.Marshal(fileIDs)
	if err != nil {
		return nil, err
	}
	var files []masterFile
	if err := sqlx.SelectContext(ctx, q, &files, masterColumns+`
		WHERE fr.id IN (SELECT value FROM json_each(?))
		ORDER BY fr.file_dir, fr.file_name, fr.volume_uuid`, string(list)); err != nil {
		return nil, fmt.Errorf("read the files of one name: %w", err)
	}
	if err := readWith(ctx, q, files); err != nil {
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
var withPhoto = `file_registry photo ON photo.id = vfe.with_photo AND photo.placed = 0 AND NOT ` + db.LeftOut("photo.id")

// readWith gives files the photos of other folders that the plan has them go with.
func readWith(ctx context.Context, q sqlx.QueryerContext, files []masterFile) error {
	var rows []struct {
		FileID int64  `db:"file_id"`
		With   int64  `db:"with_photo"`
		Dir    string `db:"file_dir"`
		Volume string `db:"volume_uuid"`
	}
	if err := sqlx.SelectContext(ctx, q, &rows, `SELECT vfe.file_id, vfe.with_photo, photo.file_dir, photo.volume_uuid
		FROM virtual_fs_entries vfe JOIN `+withPhoto); err != nil {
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
// tree has itself, by its id, those left out or that failed to copy not counted.
func PlannedSidecars(ctx context.Context, database *db.DB) (map[int64]int, error) {
	var rows []struct {
		Folder int64 `db:"node_id"`
		Files  int   `db:"files"`
	}
	if err := database.SQL.SelectContext(ctx, &rows, `
		SELECT vfe.node_id, count(*) AS files
		FROM virtual_fs_entries vfe JOIN file_registry fr ON fr.id = vfe.file_id
		WHERE fr.media_type = ? AND `+db.PendingTransfer("vfe.file_id")+` AND NOT `+db.LeftOut("vfe.file_id")+`
		GROUP BY vfe.node_id`, classifier.MediaTypeSidecar); err != nil {
		return nil, fmt.Errorf("count the sidecars planned: %w", err)
	}
	sidecars := make(map[int64]int, len(rows))
	for _, r := range rows {
		sidecars[r.Folder] = r.Files
	}
	return sidecars, nil
}

// ItemCounts is how many items each folder of tree holds, its subfolders
// included, by Node.ID: its files, but for sidecars, with those of pairs whose
// two files are both there counted once. tree may carry any review edits.
func ItemCounts(tree []Node, pairs []LivePair, sidecars map[int64]int) map[int64]int {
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
	for _, p := range pairs {
		for _, id := range commonChain(chains[p.photoFolder], chains[p.videoFolder]) {
			counts[id]--
		}
	}
	return counts
}
