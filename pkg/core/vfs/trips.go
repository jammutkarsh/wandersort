package vfs

// Days that belong together over a month's end or over several places.

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
)

// maxTripDays is the longest stay away that is kept together. Longer is
// somebody living there: without a home town set, their own home would chain
// every month into the one before.
const maxTripDays = 30

// guessWithin is how far in time a photo may be from one that says where it was
// shot, for the two to be at one place.
const guessWithin = time.Hour

// timeline is where the user was, as far as files tell: the new ones and those
// placed before, in the order they were shot. No undated file, screenshot or
// sidecar, which say nothing of a place.
func timeline(masters, placed []masterFile) []*masterFile {
	line := make([]*masterFile, 0, len(masters)+len(placed))
	for _, files := range [][]masterFile{masters, placed} {
		for i := range files {
			if m := &files[i]; hasLocationLevel(m) && m.MediaType != classifier.MediaTypeSidecar {
				line = append(line, m)
			}
		}
	}
	slices.SortStableFunc(line, func(a, b *masterFile) int { return a.takenAt.Compare(b.takenAt) })
	return line
}

// guessPlaces gives a file that doesn't say where it was shot, as one sent from
// another phone, the place of its neighbours in time: of the nearest files that
// say it, before and after, when they agree, or of the only one within
// guessWithin. It is for the folder alone and written nowhere. A file dated by
// when it was saved is not guessed: that says where it was received.
func guessPlaces(line []*masterFile) {
	after := make([]*masterFile, len(line))
	var next *masterFile
	for i := len(line) - 1; i >= 0; i-- {
		if line[i].location != "" {
			next = line[i]
		}
		after[i] = next
	}
	var last *masterFile
	for i, m := range line {
		if m.location != "" {
			last = m
			continue
		}
		if m.hasGPS || !m.hasExifTime() {
			continue
		}
		before, after := last, after[i]
		if before != nil && m.takenAt.Sub(before.takenAt) > guessWithin {
			before = nil
		}
		if after != nil && after.takenAt.Sub(m.takenAt) > guessWithin {
			after = nil
		}
		from := cmp.Or(before, after)
		if from == nil || before != nil && after != nil && before.location != after.location {
			continue
		}
		m.location, m.city, m.atSavedPlace = from.location, from.city, from.atSavedPlace
	}
}

// keepStaysWhole gives consecutive days at one place, but home and work, the
// Year and Month folders of the first of them.
func keepStaysWhole(line []*masterFile) {
	stays := func(m *masterFile) bool { return m.location != "" && !m.atSavedPlace }
	days := map[string]map[int]bool{} // by location
	for _, m := range line {
		if stays(m) {
			if days[m.location] == nil {
				days[m.location] = map[int]bool{}
			}
			days[m.location][calendarDay(m.takenAt)] = true
		}
	}
	first := map[string]map[int]int{} // by location and day: the first day of its stay
	for location, set := range days {
		first[location] = map[int]int{}
		var stay []int
		for _, day := range append(slices.Sorted(maps.Keys(set)), -1) { // -1 ends the last one
			if len(stay) > 0 && day != stay[len(stay)-1]+1 {
				if len(stay) <= maxTripDays {
					for _, d := range stay {
						first[location][d] = stay[0]
					}
				}
				stay = nil
			}
			stay = append(stay, day)
		}
	}
	for _, m := range line {
		if !stays(m) {
			continue
		}
		if day, ok := first[m.location][calendarDay(m.takenAt)]; ok && dayStart(day).Before(m.folderTime()) {
			m.folderDate = dayStart(day)
		}
	}
}
