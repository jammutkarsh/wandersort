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
	pairs, err := r.livePairs(ctx)
	if err != nil {
		return nil, err
	}
	videos := make(map[string]LiveVideo, len(pairs))
	for _, p := range pairs {
		videos[p.Photo] = LiveVideo{p.Video, p.VideoContent}
	}
	return videos, nil
}

// LiveCounts is how many Live Photos each folder of tree, this review's Tree,
// holds both files of, its subfolders included, by Node.ID. A folder's
// FileCount less this counts such a pair once. Refused as Files is.
func (r *Review) LiveCounts(ctx context.Context, tree []vfs.Node) (map[int64]int, error) {
	pairs, err := r.livePairs(ctx)
	if err != nil {
		return nil, err
	}
	return vfs.LiveCounts(tree, pairs), nil
}

// livePairs is the pairs of the plan the review was built over, read once.
func (r *Review) livePairs(ctx context.Context) ([]vfs.LivePair, error) {
	ctx, cancel := r.s.bound(ctx)
	defer cancel()
	r.liveMu.Lock()
	defer r.liveMu.Unlock()
	done, err := r.work.StartOnLibrary()
	if err != nil {
		return nil, err
	}
	defer done()
	d := r.s.DB()
	if r.Stale() || d == nil {
		return nil, ErrStaleReview
	}
	if !r.liveRead {
		if r.live, err = vfs.PlannedLivePairs(ctx, d); err != nil {
			return nil, err
		}
		r.liveRead = true
	}
	return r.live, nil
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
