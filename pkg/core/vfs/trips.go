package vfs

// Days that belong together over a month's end or over several places.

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
	"github.com/jammutkarsh/wandersort/pkg/path"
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

// maxTripGap is the longest a trip goes on without any photo: longer, and the
// user may have been home without taking one.
const maxTripGap = 3 * 24 * time.Hour

// trip is everything shot between leaving home or work and being back, the
// stops on the way too.
type trip struct {
	files []*masterFile // by time, from the first at a known place to the last
	// folders is the location folders holding placed files of it, by the place
	// each file was shot, with how many
	folders map[string]map[int64]int
}

// findTrips finds the trips in line. It takes no stretch away longer than
// maxTripDays.
func findTrips(line []*masterFile) (trips []*trip) {
	var away []*masterFile
	known := 0 // away up to the last file at a known place
	end := func() {
		if known > 0 && away[known-1].takenAt.Sub(away[0].takenAt) <= maxTripDays*24*time.Hour {
			trips = append(trips, &trip{files: away[:known]})
		}
		away, known = nil, 0
	}
	var last time.Time
	for _, m := range line {
		if m.hasExifTime() { // the date of a file sent or saved later proves no photo
			if m.takenAt.Sub(last) > maxTripGap {
				end()
			}
			last = m.takenAt
		}
		switch {
		case m.location != "" && m.atSavedPlace:
			end()
		case m.location != "":
			away = append(away, m)
			known = len(away)
		case len(away) > 0:
			away = append(away, m)
		}
	}
	end()
	return trips
}

// gather gives every file of the trip its main place: where most of its days
// were spent, by days with photos, then where most photos were taken. With
// oneMonth they take the month the trip began in too.
func (t *trip) gather(placed *placedTree, oneMonth bool) {
	days, files := map[string]map[int]bool{}, map[string]int{}
	t.folders = map[string]map[int64]int{}
	for _, m := range t.files {
		m.trip, m.stop = t, m.location
		if m.location == "" {
			continue
		}
		if days[m.location] == nil {
			days[m.location], t.folders[m.location] = map[int]bool{}, map[int64]int{}
		}
		days[m.location][calendarDay(m.takenAt)] = true
		files[m.location]++
		if folder := placed.locationFolder(m.placedIn); folder != 0 {
			t.folders[m.location][folder]++
		}
	}
	main := slices.MaxFunc(slices.Sorted(maps.Keys(files)), func(a, b string) int {
		return cmp.Or(cmp.Compare(len(days[a]), len(days[b])), cmp.Compare(files[a], files[b]))
	})
	if folder := t.folder(""); folder != 0 { // it has its name already
		for place := range files {
			if path.SanitizeSegment(place) == placed.rows[folder].Name {
				main = place
			}
		}
	}
	for _, m := range t.files {
		m.location, m.city = main, main
		if oneMonth {
			m.folderDate = t.files[0].takenAt
		}
	}
}

// folder is the placed location folder for a file of the trip shot at place: the
// one with files of that place, else the one with the most; 0 when none is placed.
func (t *trip) folder(place string) int64 {
	held := t.folders[place]
	if len(held) == 0 {
		held = map[int64]int{}
		for _, folders := range t.folders {
			for id, files := range folders {
				held[id] += files
			}
		}
	}
	if len(held) == 0 {
		return 0
	}
	// of two alike the oldest
	return slices.MaxFunc(slices.Sorted(maps.Keys(held)), func(a, b int64) int { return held[a] - held[b] })
}
