package library

import (
	"context"
	"path/filepath"

	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
)

// LiveVideo is the video of a Live Photo.
type LiveVideo struct {
	Path    string // full: in the library once copied, else its source
	Content string // as LibraryFile.Content
}

// LiveVideos is the plan's Live Photos: the video that plays for each photo, by
// the photo's path, both paths as Files gives them. The two may be in different
// folders of the tree. It is the photo's own; an edit, RAW or JPG with none has
// the one of its shot (Shots). Edits change neither path. Worked out once for the
// review, so asking again costs nothing. Refused as Files is.
//
// In one folder's files, the video of a photo listed there is part of that
// photo; any other video is shown on its own.
func (r *Review) LiveVideos(ctx context.Context) (map[string]LiveVideo, error) {
	items, _, err := r.itemParts(ctx)
	if err != nil {
		return nil, err
	}
	return liveVideos(items, ""), nil
}

// Shots is the plan's shots of two files or more: a photo, its RAW or JPG, its
// edit (IMG_E…) and their Live Photo videos, by the path of each of them, as
// Files gives it. The files are in the order they are for: of those in a list, show
// the first (the edit, else the JPG or HEIC, else the RAW), its video by
// LiveVideos, and not the others. All of them are planned and copied. Read and
// refused as LiveVideos is.
func (r *Review) Shots(ctx context.Context) (map[string][]string, error) {
	items, _, err := r.itemParts(ctx)
	if err != nil {
		return nil, err
	}
	return shots(items, ""), nil
}

// ItemCounts is how many items a person sees in each folder of tree, this
// review's Tree, its subfolders included, by Node.ID: its files, those of a shot
// there once (Shots), and no sidecars. Every folder of tree is in it.
// Refused as Files is.
func (r *Review) ItemCounts(ctx context.Context, tree []vfs.Node) (map[int64]int, error) {
	items, sidecars, err := r.itemParts(ctx)
	if err != nil {
		return nil, err
	}
	return vfs.ItemCounts(tree, items.Shots, sidecars), nil
}

// itemParts is what of the plan the review was built over isn't an item of its
// own: its shots and each stored folder's sidecars. Read once.
func (r *Review) itemParts(ctx context.Context) (items vfs.Items, sidecars map[int64]int, err error) {
	ctx, cancel := r.s.bound(ctx)
	defer cancel()
	r.itemMu.Lock()
	defer r.itemMu.Unlock()
	done, err := r.work.StartOnLibrary()
	if err != nil {
		return items, nil, err
	}
	defer done()
	d := r.s.DB()
	if r.Stale() || d == nil {
		return items, nil, ErrStaleReview
	}
	if r.sidecars == nil { // set last, once both are read
		if items, err = vfs.PlannedItems(ctx, d); err != nil {
			return items, nil, err
		}
		if sidecars, err = vfs.PlannedSidecars(ctx, d); err != nil {
			return items, nil, err
		}
		r.items, r.sidecars = items, sidecars
	}
	return r.items, r.sidecars, nil
}

// CopiedShots is Review.Shots and Review.LiveVideos for the files copied into the
// library, opening it first, by their full paths, whichever folders they are in.
// A shot with a file still to copy is in it by its copied files alone. It reads
// every copied file, so keep the answer until the library changes; dir is as
// KnownFiles gives it.
func (s *Session) CopiedShots(ctx context.Context) (dir string, files map[string][]string, videos map[string]LiveVideo, err error) {
	dir, items, _, err := s.copiedItems(ctx)
	if err != nil {
		return "", nil, nil, err
	}
	return dir, shots(items, dir), liveVideos(items, dir), nil
}

// CopiedInOrder is every file copied into the library, by its full path, in the
// order a person sees them, as Review.Files orders a folder: as they were shot,
// the files of one shot together. Sort some of them, one person's photos, by their
// place in it. Read, kept and refused as CopiedShots is.
func (s *Session) CopiedInOrder(ctx context.Context) (dir string, files []string, err error) {
	dir, _, files, err = s.copiedItems(ctx)
	for i, f := range files {
		files[i] = filepath.Join(dir, f)
	}
	return dir, files, err
}

func (s *Session) copiedItems(ctx context.Context) (dir string, items vfs.Items, inOrder []string, err error) {
	ctx, cancel := s.bound(ctx)
	defer cancel()
	done, err := s.Work.StartOnLibrary()
	if err != nil {
		return "", items, nil, err
	}
	defer done()
	if err := s.openExisting(ctx); err != nil {
		return "", items, nil, err
	}
	if items, inOrder, err = vfs.CopiedItems(ctx, s.DB()); err != nil {
		return "", items, nil, err
	}
	return s.OutputDir(), items, inOrder, nil
}

// CopiedLiveVideos is the videos of CopiedShots.
func (s *Session) CopiedLiveVideos(ctx context.Context) (dir string, videos map[string]LiveVideo, err error) {
	dir, _, videos, err = s.CopiedShots(ctx)
	return dir, videos, err
}

// shots is the shots of items by each of their files, all under dir.
func shots(items vfs.Items, dir string) map[string][]string {
	out := map[string][]string{}
	for _, shot := range items.Shots {
		files := make([]string, len(shot.Files))
		for i, f := range shot.Files {
			files[i] = filepath.Join(dir, f)
			out[files[i]] = files
		}
	}
	return out
}

// liveVideos is the video each photo of items plays, by the photo, all under dir.
func liveVideos(items vfs.Items, dir string) map[string]LiveVideo {
	out := make(map[string]LiveVideo, len(items.Pairs))
	byPath := make(map[string]LiveVideo, len(items.Pairs))
	for _, p := range items.Pairs {
		video := LiveVideo{filepath.Join(dir, p.Video), p.VideoContent}
		out[filepath.Join(dir, p.Photo)], byPath[video.Path] = video, video
	}
	for _, shot := range items.Shots {
		var plays LiveVideo // the first, as Files orders them
		for _, f := range shot.Files {
			if video, ok := byPath[filepath.Join(dir, f)]; ok {
				plays = video
				break
			}
		}
		if plays.Path == "" {
			continue
		}
		for _, f := range shot.Files {
			f = filepath.Join(dir, f)
			_, video := byPath[f]
			if _, own := out[f]; !own && !video {
				out[f] = plays
			}
		}
	}
	return out
}
