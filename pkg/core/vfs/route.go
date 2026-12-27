package vfs

// route places a new file in the deepest placed folder it matches completely
// (descend only where a complete match exists below). With no match, the file
// keeps its rule-built path. It only picks the path; persist still gives the
// file its own folder chain.

import (
	"maps"
	"slices"
)

// levelBit is one level a file states a value for, or a folder constrains.
type levelBit uint16

const (
	bitYear levelBit = 1 << iota
	bitMonth
	bitDate
	bitLocation
	bitDevice
	bitOrientation
	bitMedia
	// the folders that constrain nothing but still only take their own kind
	bitScreenshots
	bitFallback
	bitOrphan
)

// specialLevels are the folders whose bounds are [{}]: a file belongs in one
// only if the rules would have put it in one.
var specialLevels = map[string]levelBit{
	LevelScreenshots: bitScreenshots,
	LevelFallback:    bitFallback,
	LevelOrphan:      bitOrphan,
}

// placedTree is the placed folders, indexed for route. Read-only once built,
// so route runs on every assignTargetPaths worker at once.
type placedTree struct {
	rows map[int64]folderRow
	kids map[int64][]int64 // parent (0 = top) → children, in id order
	// trips is the trips with placed files in each place folder, set by gather
	// before any route.
	trips map[int64][]*trip
}

func newPlacedTree(rows []folderRow) *placedTree {
	t := &placedTree{rows: map[int64]folderRow{}, kids: map[int64][]int64{}, trips: map[int64][]*trip{}}
	for _, r := range rows {
		t.rows[r.ID] = r
	}
	// id order: the oldest of two matching folders wins, run after run
	for _, id := range slices.Sorted(maps.Keys(t.rows)) {
		p := t.rows[id].Parent
		t.kids[p] = append(t.kids[p], id)
	}
	return t
}

// route points m.dir at the placed folder m matches completely, if any
// placed folder holds everything m's own path says. Another trip's folder is not
// m's trip's, though to the same place, once it has a name of its own.
func (t *placedTree) route(m *masterFile) {
	if t == nil || len(t.rows) == 0 {
		return
	}
	file, want := statement(m)
	id := t.find(0, file, want, 0)
	if id == 0 {
		return
	}
	dir := t.chain(id)
	if of := t.trips[t.placeFolder(id)]; m.trip != nil && len(of) > 0 && !slices.Contains(of, m.trip) {
		return
	}
	for i := range dir {
		if dir[i].level == RuleLocation {
			dir[i].bounds = dir[i].bounds.Union(m.stopBounds())
		}
	}
	m.dir = dir
}

// chain is the segments from the top down to folder id.
func (t *placedTree) chain(id int64) []segment {
	var dir []segment
	for ; id != 0; id = t.rows[id].Parent {
		r := t.rows[id]
		dir = append([]segment{{r.Name, r.Level, r.Bounds}}, dir...)
	}
	return dir
}

// find is the deepest folder below parent that m matches completely: the
// first child (in id order) with a complete match beneath it, else parent
// itself if the chain down to it covers every level m states, else 0.
func (t *placedTree) find(parent int64, file Constraint, want, have levelBit) int64 {
	for _, id := range t.kids[parent] {
		covers, ok := t.matches(t.rows[id], file, want)
		if !ok {
			continue
		}
		if found := t.find(id, file, want, have|covers); found != 0 {
			return found
		}
	}
	if parent != 0 && have&want == want {
		return parent
	}
	return 0
}

// matches reports whether file fits folder r, and which levels the
// alternatives it fits constrain.
func (t *placedTree) matches(r folderRow, file Constraint, want levelBit) (levelBit, bool) {
	var covers levelBit
	if bit, ok := specialLevels[r.Level]; ok {
		if want&bit == 0 {
			return 0, false
		}
		covers = bit
	}
	ok := false
	for _, c := range r.Bounds {
		if (Bounds{c}).Matches(file) {
			ok = true
			covers |= constrained(c)
		}
	}
	return covers, ok
}

// statement is what m's planned path says about it: each level's value from
// the first folder stating it, and which levels those are.
func statement(m *masterFile) (Constraint, levelBit) {
	var file Constraint
	var want levelBit
	for _, s := range m.dir {
		if bit, ok := specialLevels[s.level]; ok {
			want |= bit
			continue
		}
		if len(s.bounds) == 0 {
			continue
		}
		c := s.bounds[0]
		fn, ft := file.levels()
		cn, ct := c.levels()
		for i := range fn {
			fill(fn[i].set, *cn[i].set)
		}
		for i := range ft {
			fill(ft[i].set, *ct[i].set)
		}
	}
	return file, want | constrained(file)
}

// fill sets dst from src unless an earlier folder already stated it.
func fill[T any](dst *[]T, src []T) {
	if *dst == nil {
		*dst = src
	}
}

// constrained is the levels c sets.
func constrained(c Constraint) levelBit {
	var b levelBit
	nums, texts := c.levels()
	for _, l := range nums {
		if *l.set != nil {
			b |= l.bit
		}
	}
	for _, l := range texts {
		if *l.set != nil {
			b |= l.bit
		}
	}
	return b
}

// placeFolder is the folder named after a place that folder id is, or is in; 0
// for none. The location level also makes Unknown and folders of days, which are
// no trip's.
func (t *placedTree) placeFolder(id int64) int64 {
	if t == nil {
		return 0
	}
	for ; id != 0; id = t.rows[id].Parent {
		if r := t.rows[id]; r.Level == RuleLocation && slices.ContainsFunc(r.Bounds, func(c Constraint) bool {
			return slices.ContainsFunc(c.Location, func(place string) bool { return place != UnknownLocation })
		}) {
			return id
		}
	}
	return 0
}

// joinTrip points m.dir at the folder that holds placed files of m's trip,
// whatever it is named by now. The folders below the place stay m's own. False
// when none is placed, or they are in a folder of other days, or of another
// camera or kind.
func (t *placedTree) joinTrip(m *masterFile) bool {
	at := m.locationDepth()
	if m.trip == nil || at < 0 {
		return false
	}
	folder := m.trip.folder(m.stop)
	if folder == 0 {
		return false
	}
	dir := t.chain(folder)
	for i := range dir {
		file := fullDate(m)
		if m.stop != "" {
			file.Location = []string{m.stop}
		}
		level := dir[i].level
		switch {
		case level == RuleDevice, level == RuleOrientation, level == RuleMedia:
			if !dir[i].bounds.Matches(boundsFor(m, level)) {
				return false
			}
			continue
		case dir[i].bounds.Matches(file), level == RuleLocation && m.stop == "":
			continue
		case level == RuleDate:
			return false
		case level != RuleLocation:
			file.Location = nil
		}
		dir[i].bounds = dir[i].bounds.Union(Bounds{file})
	}
	m.dir = append(dir, m.dir[at+1:]...)
	return true
}
