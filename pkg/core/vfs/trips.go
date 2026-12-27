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

// saysWhere reports whether m says itself where its phone or camera was, and when.
// The date of a file sent or saved later does not.
func (m *masterFile) saysWhere() bool { return m.location != "" && !m.guessed && m.hasExifTime() }

// around is where a file's own device was before and after it: its nearest files
// that say it.
type around struct{ before, after *masterFile }

// wasAway reports whether the device was away when it last said where it was,
// however long before.
func (a around) wasAway() bool { return a.before != nil && !a.before.atSavedPlace }

// goesAway is wasAway for where it next says it is.
func (a around) goesAway() bool { return a.after != nil && !a.after.atSavedPlace }

// home reports whether the device was at home at that time, neither coming back nor
// leaving: what it said longer than maxTripGap before or after tells nothing.
func (a around) home(at time.Time) bool {
	near := func(m *masterFile) bool { return m != nil && m.takenAt.Sub(at).Abs() <= maxTripGap }
	return !a.wasAway() && !a.goesAway() && (near(a.before) || near(a.after))
}

// away reports whether the device was away all along: within maxTripGap it said so
// twice, before and after.
func (a around) away() bool {
	return a.wasAway() && a.goesAway() && a.after.takenAt.Sub(a.before.takenAt) <= maxTripGap
}

// ownDevices is around of each file of line, before any place is guessed. Two
// phones of one model are one device.
func ownDevices(line []*masterFile) []around {
	out := make([]around, len(line))
	last := map[string]*masterFile{}
	for i, m := range line {
		out[i].before = last[m.device]
		if m.saysWhere() {
			last[m.device] = m
		}
	}
	clear(last)
	for i, m := range slices.Backward(line) {
		out[i].after = last[m.device]
		if m.saysWhere() {
			last[m.device] = m
		}
	}
	return out
}

// guessPlaces gives a file that doesn't say where it was shot, as one sent from
// another phone, the place of its neighbours in time: of the nearest files that
// say it, before and after, when they agree, or of the only one within
// guessWithin; own is ownDevices of line, and home is not guessed for a file whose
// own device was away, nor a place away for one whose device was at home. It is for
// the folder alone and written nowhere. A file dated by when it was saved is not
// guessed and lends no place: that says when it was received.
func guessPlaces(line []*masterFile, own []around) {
	after := make([]*masterFile, len(line))
	var next *masterFile
	for i := len(line) - 1; i >= 0; i-- {
		if line[i].saysWhere() {
			next = line[i]
		}
		after[i] = next
	}
	var last *masterFile
	for i, m := range line {
		if m.saysWhere() {
			last = m
		}
		if m.location != "" || m.hasGPS || !m.hasExifTime() {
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
		if from.atSavedPlace && own[i].away() || !from.atSavedPlace && own[i].home(m.takenAt) {
			continue
		}
		m.location, m.city, m.atSavedPlace, m.guessed = from.location, from.city, from.atSavedPlace, true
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
		if day, ok := first[m.location][calendarDay(m.takenAt)]; ok {
			m.stayBegan = dayStart(day)
			if m.stayBegan.Before(m.folderTime()) {
				m.folderDate = m.stayBegan
			}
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

// findTrips finds the trips in line; own is ownDevices of it. It takes no stretch
// away longer than maxTripDays. A photo at home ends a trip only when its own
// device was away before it: one that stays at home, or leaves later, is not back
// from anywhere, and a guessed place proves nothing. Nor is a photo without a place of the trip when its device was at
// home then.
func findTrips(line []*masterFile, own []around) (trips []*trip) {
	var away []*masterFile
	known := 0 // away up to the last file at a known place
	end := func() {
		if known > 0 && away[known-1].takenAt.Sub(away[0].takenAt) <= maxTripDays*24*time.Hour {
			trips = append(trips, &trip{files: away[:known]})
		}
		away, known = nil, 0
	}
	var last time.Time
	for i, m := range line {
		atHome := m.location != "" && m.atSavedPlace
		if !m.hasExifTime() { // its date proves no photo: it goes along, no more
			if len(away) > 0 && !atHome {
				away = append(away, m)
			}
			continue
		}
		switch {
		case atHome && m.saysWhere() && own[i].wasAway():
			end()
			continue
		case atHome, m.location == "" && own[i].home(m.takenAt):
			continue
		}
		if m.takenAt.Sub(last) > maxTripGap {
			end()
		}
		last = m.takenAt
		if m.location != "" || len(away) > 0 {
			away = append(away, m)
		}
		if m.location != "" {
			known = len(away)
		}
	}
	end()
	return trips
}

// gather gives every file of the trip its main place: where most of its days
// were spent, by days with photos, then where most photos were taken. With
// oneMonth they take the month of its first photo too, or of the stay it is part of
// (keepStaysWhole).
func (t *trip) gather(placed *placedTree, oneMonth bool) {
	days, files := map[string]map[int]bool{}, map[string]int{}
	t.folders = map[string]map[int64]int{}
	began := t.files[0].takenAt // not folderTime: an evening at home may be one event with it
	for _, m := range t.files {
		m.trip, m.stop = t, m.location
		if !m.stayBegan.IsZero() && m.stayBegan.Before(began) {
			began = m.stayBegan
		}
		if m.location == "" {
			continue
		}
		if days[m.location] == nil {
			days[m.location], t.folders[m.location] = map[int]bool{}, map[int64]int{}
		}
		if m.hasExifTime() {
			days[m.location][calendarDay(m.takenAt)] = true
			files[m.location]++
		}
		if folder := placed.placeFolder(m.placedIn); folder != 0 {
			t.folders[m.location][folder]++
			if !slices.Contains(placed.trips[folder], t) {
				placed.trips[folder] = append(placed.trips[folder], t)
			}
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
			m.folderDate = began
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
