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

// LiveVideos is the plan's Live Photos: each photo's video, by the photo's
// path, both paths as Files gives them. The two may be in different folders of
// the tree. A photo in it has one video, a video one photo; any other file
// stands alone. Edits change neither path. Worked out once for the review, so
// asking again costs nothing. Refused as Files is.
//
// In one folder's files, the video of a photo listed there is part of that
// photo; any other video is shown on its own.
func (r *Review) LiveVideos(ctx context.Context) (map[string]LiveVideo, error) {
	pairs, _, err := r.itemParts(ctx)
	if err != nil {
		return nil, err
	}
	videos := make(map[string]LiveVideo, len(pairs))
	for _, p := range pairs {
		videos[p.Photo] = LiveVideo{p.Video, p.VideoContent}
	}
	return videos, nil
}

// ItemCounts is how many items a person sees in each folder of tree, this
// review's Tree, its subfolders included, by Node.ID: its files, a Live Photo
// with both files there once, and no sidecars. Every folder of tree is in it.
// Refused as Files is.
func (r *Review) ItemCounts(ctx context.Context, tree []vfs.Node) (map[int64]int, error) {
	pairs, sidecars, err := r.itemParts(ctx)
	if err != nil {
		return nil, err
	}
	return vfs.ItemCounts(tree, pairs, sidecars), nil
}

// itemParts is what of the plan the review was built over isn't an item of its
// own: its Live Photos and each stored folder's sidecars. Read once.
func (r *Review) itemParts(ctx context.Context) (pairs []vfs.LivePair, sidecars map[int64]int, err error) {
	ctx, cancel := r.s.bound(ctx)
	defer cancel()
	r.itemMu.Lock()
	defer r.itemMu.Unlock()
	done, err := r.work.StartOnLibrary()
	if err != nil {
		return nil, nil, err
	}
	defer done()
	d := r.s.DB()
	if r.Stale() || d == nil {
		return nil, nil, ErrStaleReview
	}
	if r.sidecars == nil { // set last, once both are read
		if pairs, err = vfs.PlannedLivePairs(ctx, d); err != nil {
			return nil, nil, err
		}
		if sidecars, err = vfs.PlannedSidecars(ctx, d); err != nil {
			return nil, nil, err
		}
		r.pairs, r.sidecars = pairs, sidecars
	}
	return r.pairs, r.sidecars, nil
}

// CopiedLiveVideos is the Live Photos copied into the library, opening it
// first: each photo's video, by the photo's full path, whichever folders they
// are in. One with a file still to copy is in neither this nor Review.LiveVideos
// until that file is copied. It reads every copied file, so keep the answer
// until the library changes; dir is as KnownFiles gives it.
func (s *Session) CopiedLiveVideos(ctx context.Context) (dir string, videos map[string]LiveVideo, err error) {
	ctx, cancel := s.bound(ctx)
	defer cancel()
	done, err := s.Work.StartOnLibrary()
	if err != nil {
		return "", nil, err
	}
	defer done()
	if err := s.openExisting(ctx); err != nil {
		return "", nil, err
	}
	pairs, err := vfs.CopiedLivePairs(ctx, s.DB())
	if err != nil {
		return "", nil, err
	}
	dir = s.OutputDir()
	videos = make(map[string]LiveVideo, len(pairs))
	for _, p := range pairs {
		videos[filepath.Join(dir, p.Photo)] = LiveVideo{filepath.Join(dir, p.Video), p.VideoContent}
	}
	return dir, videos, nil
}
