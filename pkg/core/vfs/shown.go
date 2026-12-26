package vfs

// The order a front end shows a list of files in.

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

// byTime is files in the order a person sees them: as they were shot, by the
// plan's captureTime, never by folder or device, an undated one last. The files
// of one shot come together, the original first, then its edit, its Live Photo
// videos and its sidecars. files are grouped as the plan groups them
// (groupCaptures, or planned).
func byTime(files []masterFile) []*masterFile {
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
	shot := shotOf(files, captureKey)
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
		case len(with) > 0: // the photo of its own name first
			of = with[max(slices.IndexFunc(with, func(p int) bool { return sameStem(files[p].FileName, m.FileName) }), 0)]
			of = original[shot[of]]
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
