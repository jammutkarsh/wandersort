package vfs

// What a front end shows of a list of files: the order they come in, and the
// files of one shot as one item.

import (
	"cmp"
	"slices"
	"strings"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
)

// shotOf is the shot each photo is of, as the index of one photo of it, by
// sameShot over the photos of one name (captureKey, or captureStem once copied:
// key is pairLiveVideos') and volume. Any other file is on its own.
func shotOf(files []masterFile, key func(dir, name string) string) []int {
	shot := make([]int, len(files))
	first := func(i int) int {
		for shot[i] != i {
			i = shot[i]
		}
		return i
	}
	type name struct{ key, volume string }
	named := map[name][]int{}
	for i := range files {
		shot[i] = i
		m := &files[i]
		if !isPhoto(m) {
			continue
		}
		k := name{key(m.FileDir, m.FileName), m.VolumeUUID}
		for _, o := range named[k] {
			if sameShot(&files[o], m) {
				shot[first(i)] = first(o)
			}
		}
		named[k] = append(named[k], i)
	}
	for i := range shot {
		shot[i] = first(i)
	}
	return shot
}

// isEdit reports whether m is named as the edited version of a photo.
func isEdit(m *masterFile) bool { return strings.HasPrefix(m.FileName, editPrefix) }

// shown is a file of a shot, with the photo of it that places it: itself, or for
// a Live Photo video its photo.
type shown struct{ file, photo *masterFile }

// byShow orders the files of a shot for the eye, the one on show first: the
// edit, else the JPG or HEIC, else the RAW, then the Live Photo videos in the
// order of their photos, so the one that plays is the edit's if it has one.
func byShow(a, b shown) int {
	rank := func(s shown) int {
		r := 1
		switch {
		case isEdit(s.photo):
			r = 0
		case s.photo.MediaType == classifier.MediaTypeRaw:
			r = 2
		}
		if s.file != s.photo {
			r += 3
		}
		return r
	}
	return cmp.Or(cmp.Compare(rank(a), rank(b)),
		strings.Compare(a.photo.FileName, b.photo.FileName), strings.Compare(a.photo.absPath, b.photo.absPath))
}

// byTime is files in the order a person sees them: as they were shot, by the
// plan's captureTime, never by folder or device, an undated one last. The files
// of one shot come together, the original first, then its edit, its Live Photo
// videos and its sidecars. files are grouped as the plan groups them
// (groupCaptures, or planned); key is shotOf's.
func byTime(files []masterFile, key func(dir, name string) string) []*masterFile {
	type place struct {
		of   *masterFile // the shot's original: its time and name place the whole shot
		part int
		file *masterFile
	}
	part := func(m *masterFile) int {
		switch {
		case m.MediaType == classifier.MediaTypeVideo:
			return 1
		case m.MediaType == classifier.MediaTypeSidecar:
			return 2
		}
		return 0
	}
	original := map[int]int{} // by shot
	shot := shotOf(files, key)
	for i := range files {
		if !isPhoto(&files[i]) {
			continue
		}
		best, ok := original[shot[i]]
		if !ok || files[i].FileName < files[best].FileName { // IMG_1 before IMG_E1
			original[shot[i]] = i
		}
	}
	photos := map[string][]int{} // by pairKey
	for i := range files {
		if m := &files[i]; isPhoto(m) && m.pairKey != "" {
			photos[m.pairKey] = append(photos[m.pairKey], i)
		}
	}
	places := make([]place, len(files))
	for i := range files {
		m, of := &files[i], i
		switch with := photos[m.pairKey]; {
		case isPhoto(m):
			of = original[shot[i]]
		case len(with) > 0: // the photo a video was paired with, else the one of its own name
			own := slices.IndexFunc(with, func(p int) bool { return m.liveOf != 0 && files[p].FileID == m.liveOf })
			if own < 0 {
				own = max(slices.IndexFunc(with, func(p int) bool { return sameStem(files[p].FileName, m.FileName) }), 0)
			}
			of = original[shot[with[own]]]
		}
		places[i] = place{&files[of], part(m), m}
	}
	slices.SortStableFunc(places, func(a, b place) int {
		if undated := a.of.takenAt.IsZero(); undated != b.of.takenAt.IsZero() {
			if undated {
				return 1
			}
			return -1
		}
		return cmp.Or(
			a.of.takenAt.Compare(b.of.takenAt),
			strings.Compare(a.of.FileName, b.of.FileName),
			strings.Compare(a.of.absPath, b.of.absPath),
			cmp.Compare(a.part, b.part),
			strings.Compare(a.file.FileName, b.file.FileName),
			strings.Compare(a.file.absPath, b.file.absPath),
		)
	})
	out := make([]*masterFile, len(places))
	for i, p := range places {
		out[i] = p.file
	}
	return out
}
