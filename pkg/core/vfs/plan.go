package vfs

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
	"github.com/jammutkarsh/wandersort/pkg/location"
	"github.com/jammutkarsh/wandersort/pkg/logger"
	"github.com/jammutkarsh/wandersort/pkg/path"
	"golang.org/x/text/unicode/norm"
)

// Plan sets every master's targetPath. It touches no database and no files:
// derive facts, resolve locations, then assignTargetPaths.
func Plan(ctx context.Context, masters []masterFile, cfg Config, geo *location.Resolver, log logger.Logger) error {
	for _, files := range [][]masterFile{masters, cfg.placed} {
		deriveAll(ctx, files, cfg)
		resolveLocations(ctx, files, cfg, geo, log)
	}
	assignTargetPaths(ctx, masters, cfg)
	if ctx.Err() != nil { // don't leave a half-built proposal for persist to write
		return ctx.Err()
	}
	return nil
}

// assignTargetPaths sets every master's targetPath from its derived facts.
// Each step edits masters in place and reads what earlier steps wrote, so the
// step order is the rule. Plan and PreviewPaths both run all of it.
func assignTargetPaths(ctx context.Context, all []masterFile, cfg Config) {
	hasLocationRule := slices.Contains(cfg.Rules, RuleLocation)

	// 0. A file under a copy-as-is rule takes no part in the layout: steps 1-6
	// see only the rest, and step 7 puts it in the rule's folders.
	masters := all[:setAsideSent(all, cfg.SendTo)]

	// 1. Title-case location and device names. Filenames are left alone.
	for _, files := range [][]masterFile{masters, cfg.placed} {
		forEachMaster(ctx, files, cfg.Workers, func(_ int, m *masterFile) {
			m.location = caseName(m.location)
			m.city = caseName(m.city)
			m.device = caseName(m.device)
		})
	}

	// 1b. A photo with no place goes with its neighbours in time.
	sortByCaptureTime(masters)
	line := timeline(masters, cfg.placed)
	own := ownDevices(line)
	if hasLocationRule {
		guessPlaces(line, own)
	}

	// 2. Cluster by capture time (one cluster ≈ one event).
	// Writes folderDate for short clusters, and clusterID + eventSegment for
	// clusters with nothing located. A file still without a place gets an
	// Unknown folder from step 5.
	gap := cfg.ClusterGap
	if gap <= 0 {
		gap = defaultClusterGap
	}
	placed := make([]time.Time, len(cfg.placed))
	for i := range cfg.placed {
		placed[i] = cfg.placed[i].takenAt
	}
	slices.SortFunc(placed, time.Time.Compare)

	// Placed files move a cluster's start and end, so a new file continuing a
	// placed evening gets its month, but they are never members.
	var clusters []cluster
	addToCluster := func(t time.Time, member int) {
		if len(clusters) == 0 || t.Sub(clusters[len(clusters)-1].end) > gap {
			clusters = append(clusters, cluster{start: t, end: t})
		}
		c := &clusters[len(clusters)-1]
		if member >= 0 {
			c.members = append(c.members, member)
		}
		c.end = t
	}
	p := 0
	for i := range masters {
		for ; p < len(placed) && placed[p].Before(masters[i].takenAt); p++ {
			addToCluster(placed[p], -1)
		}
		addToCluster(masters[i].takenAt, i)
	}
	for ; p < len(placed); p++ {
		addToCluster(placed[p], -1)
	}

	clusterNum := 0
	for ci := range clusters {
		c := &clusters[ci]

		// An evening running past midnight into the next month is one event in
		// one folder. Longer clusters (a trip) keep each file's own month.
		if c.end.Sub(c.start) <= maxFolderSpan {
			for _, i := range c.members {
				masters[i].folderDate = c.start
			}
		}

		located := 0
		for _, i := range c.members {
			if masters[i].location != "" {
				located++
			}
		}
		if len(c.members) == 0 || located > 0 {
			continue // only placed files, or something located: nothing to decide
		}

		clusterNum++
		id := fmt.Sprintf("c%d", clusterNum)
		// the new files' own days, not the placed ones around them
		seg := eventSegment(masters[c.members[0]].takenAt, masters[c.members[len(c.members)-1]].takenAt)
		for _, i := range c.members {
			masters[i].clusterID = id
			masters[i].eventSegment = seg
		}
	}

	// 3. skip = collapsible levels naming at most one folder library-wide.
	// Library-wide, not per branch, so the tree has one depth everywhere.
	var skip map[string]bool
	if cfg.CollapseLevels {
		seen := map[string]map[string]bool{}
		for _, level := range cfg.Rules {
			if collapsibleLevels[level] {
				seen[level] = map[string]bool{}
			}
		}
		for i := range masters {
			for level := range seen {
				if seg := segmentFor(&masters[i], level, cfg); seg != "" {
					seen[level][seg] = true
				}
			}
		}
		skip = map[string]bool{}
		for level, values := range seen {
			if len(values) <= 1 {
				skip[level] = true
			}
		}
	}

	// 3b. A stay that runs over a month's end keeps its first day's month. With
	// a day level step 6 does it, a day never leaving its date folder.
	dateIdx, locIdx := slices.Index(cfg.Rules, RuleDate), slices.Index(cfg.Rules, RuleLocation)
	daysMerge := dateIdx >= 0 && (locIdx < 0 || dateIdx <= locIdx)
	if cfg.MergeSameLocationDays && hasLocationRule && !daysMerge {
		keepStaysWhole(line)
	}
	// 3c. A trip is one folder, named after its main place.
	if cfg.MergeSameLocationDays && hasLocationRule && (len(cfg.Anchors) > 0 || slices.ContainsFunc(line, func(m *masterFile) bool { return m.atSavedPlace })) {
		for _, t := range findTrips(line, own) {
			t.gather(cfg.placedTree, !daysMerge)
		}
	}

	// 4. SavedPlacesDateOnly drops the city folder for everyday shots, unless
	// the same parent folder also holds files from elsewhere: then those
	// saved-place files keep their folder (keepLocationFolder) rather than
	// sit loose beside nested neighbours. Must run before step 5, which needs
	// the lifted city to decide on Unknown.
	if cfg.SavedPlacesDateOnly && hasLocationRule {
		mixed := map[string]bool{}
		for i := range masters {
			if m := &masters[i]; hasLocationLevel(m) && !m.atSavedPlace {
				mixed[locationParent(m, skip, cfg)] = true
			}
		}
		for i := range masters {
			m := &masters[i]
			if m.atSavedPlace && hasLocationLevel(m) && mixed[locationParent(m, skip, cfg)] {
				m.keepLocationFolder = true
			}
		}
	}

	// 5. An unlocated file whose parent folder also holds located files gets
	// location = Unknown, so step 6 merges its days like any other place. A
	// folder whose files are all unlocated gets no Unknown level.
	if hasLocationRule {
		located := map[string]bool{}
		for i := range masters {
			if m := &masters[i]; hasLocationLevel(m) && segmentFor(m, RuleLocation, cfg) != "" {
				located[locationParent(m, skip, cfg)] = true
			}
		}
		for i := range masters {
			m := &masters[i]
			// atSavedPlace under SavedPlacesDateOnly is deliberately suppressed, not unknown
			if !hasLocationLevel(m) || m.atSavedPlace || segmentFor(m, RuleLocation, cfg) != "" {
				continue
			}
			if located[locationParent(m, skip, cfg)] {
				m.location = UnknownLocation
			}
		}
	}

	// 6. Merge consecutive same-location days into one range folder
	// (08/{02,03,04}/<city> → 08/02_04/<city>). Days are calendar dates, so a
	// run may cross a month end; the whole run takes its first day's
	// Year/Month. Writes dayOverride and folderDate. Location must sit at or
	// above Date in Rules, or the range folder wouldn't contain the location.
	if cfg.MergeSameLocationDays && daysMerge {
		// location → calendar days present, and the trip each is of
		days := map[string]map[int]bool{}
		trips := map[string]map[int]*trip{}
		for i := range masters {
			m := &masters[i]
			if !hasLocationLevel(m) || m.location == "" {
				continue
			}
			if days[m.location] == nil {
				days[m.location], trips[m.location] = map[int]bool{}, map[int]*trip{}
			}
			days[m.location][calendarDay(m.takenAt)] = true
			if m.trip != nil {
				trips[m.location][calendarDay(m.takenAt)] = m.trip
			}
		}

		// dayRun is the folder a merged day lands in: its label, first and last day
		type dayRun struct {
			label       string
			first, last int
		}
		hasFile := map[int]bool{} // days, placed files' too
		for _, m := range line {
			hasFile[calendarDay(m.takenAt)] = true
		}

		// A day lives in exactly one date folder, so every file of a day must
		// agree on its run. A disagreeing day is dropped from merging and acts
		// as a break, which can change the runs around it, so repeat until no
		// new day breaks. Each pass only adds broken days, so it terminates.
		broken := map[int]bool{}
		var runs map[string]map[int]dayRun
		for {
			runs = map[string]map[int]dayRun{}
			for loc, set := range days {
				ds := make([]int, 0, len(set))
				for d := range set {
					if !broken[d] {
						ds = append(ds, d)
					}
				}
				sort.Ints(ds)
				// every day inside a run of 2 or more consecutive days, a day
				// of a trip without any file passed over
				next := func(a, b int) bool {
					for d := a + 1; d < b; d++ {
						if hasFile[d] {
							return false
						}
					}
					return b == a+1 || trips[loc][a] != nil && trips[loc][a] == trips[loc][b]
				}
				for start := 0; start < len(ds); {
					end := start
					for end+1 < len(ds) && next(ds[end], ds[end+1]) {
						end++
					}
					if end > start {
						lo, hi := ds[start], ds[end]
						r := dayRun{dayRange(dayStart(lo), dayStart(hi)), lo, hi}
						if runs[loc] == nil {
							runs[loc] = map[int]dayRun{}
						}
						for d := lo; d <= hi; d++ {
							runs[loc][d] = r
						}
					}
					start = end + 1
				}
			}

			// one run per day, or the day breaks; a file with no location
			// votes for "no run"
			seen := map[int]dayRun{}
			found := false
			for i := range masters {
				m := &masters[i]
				if !hasLocationLevel(m) {
					continue
				}
				d := calendarDay(m.takenAt)
				if broken[d] {
					continue
				}
				r := runs[m.location][d]
				if prev, ok := seen[d]; ok && prev != r {
					broken[d] = true
					found = true
					continue
				}
				seen[d] = r
			}
			if !found {
				break
			}
		}

		passedOver := map[dayRun]Bounds{}
		for i := range masters {
			m := &masters[i]
			if !hasLocationLevel(m) || m.location == "" || broken[calendarDay(m.takenAt)] {
				continue
			}
			if r, ok := runs[m.location][calendarDay(m.takenAt)]; ok {
				m.dayOverride, m.folderDate = r.label, dayStart(r.first)
				if _, done := passedOver[r]; !done {
					passedOver[r] = nil
					for d := r.first; d <= r.last; d++ {
						if !hasFile[d] {
							passedOver[r] = passedOver[r].Union(Bounds{fullDate(&masterFile{takenAt: dayStart(d)})})
						}
					}
				}
				m.passedOver = passedOver[r]
			}
		}
	}

	// 7. Build each targetPath: a directory per file, then a collision-free
	// file name in it.
	// Capture groups and Live Photo pairs span every file, sent ones too, so
	// a pair in a copy-as-is folder keeps one suffix. A group mixes the two only
	// where a sidecar or video goes with a photo of another folder (goWithCopies).
	masters = all
	for i := range masters {
		masters[i].orderTime, masters[i].orderHash = masters[i].takenAt, masters[i].contentID()
	}
	leaderOf := captureDirs(masters, skip, cfg)
	pairLiveVideos(masters, captureKey)

	// dirFor writes only its own master's dir, so directories fan out.
	forEachMaster(ctx, masters, cfg.Workers, func(i int, m *masterFile) {
		leader, grouped := leaderOf[i]
		switch {
		case len(m.sendTo) > 0:
			// never routed: every placed copy-as-is folder would match it
			m.dir = make([]segment, len(m.sendTo))
			for d, name := range m.sendTo {
				m.dir[d] = segment{name, LevelSendTo, Bounds{{}}}
			}
			return
		case grouped && leader != i: // it gets its leader's folder below
			return
		case grouped: // captureDirs gave it its folder
		case m.MediaType == classifier.MediaTypeSidecar:
			// an unpaired sidecar has nothing to derive a folder from
			m.dir = []segment{{OrphanDir, LevelOrphan, Bounds{{}}}}
		default:
			dirFor(m, skip, cfg)
		}
		// a placed folder of its trip, or one the file matches completely, wins
		// over the rules
		if !cfg.placedTree.joinTrip(m) {
			cfg.placedTree.route(m)
		}
	})
	// whatever day or place a member says itself, as a sidecar's file date
	for i, leader := range leaderOf {
		if len(masters[i].sendTo) == 0 {
			masters[i].dir = masters[leader].dir
		}
	}

	// Names are assigned sequentially: who gets the bare name and who gets _2
	// depends on the order files are reached. Seeded with placed files' names,
	// which a new file must never take.
	taken := make(map[string]bool, len(cfg.Placed)+len(masters))
	for _, p := range cfg.Placed {
		taken[nameKey(p)] = true
	}

	// Order by the capture group leader's time and hash, then the file's own
	// name, never by source path, so any folder layout gives the same
	// suffixes. A sidecar ranks with its photo, which Apple Photos pairs it
	// with by name. Files copied as is come first, then the sidecars put beside
	// them: only their own folder can take a name from them.
	broughtIn := func(m *masterFile) bool {
		return m.MediaType == classifier.MediaTypeSidecar && len(m.sendTo) > 0 && m.with != 0
	}
	rank := func(m *masterFile) int {
		switch {
		case broughtIn(m):
			return 1
		case len(m.sendTo) > 0:
			return 0
		}
		return 2
	}
	order := make([]int, len(masters))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		ma, mb := &masters[a], &masters[b]
		return cmp.Or(
			cmp.Compare(rank(ma), rank(mb)),
			ma.orderTime.Compare(mb.orderTime),
			strings.Compare(ma.orderHash, mb.orderHash),
			strings.Compare(ma.FileName, mb.FileName),
			strings.Compare(ma.absPath, mb.absPath),
		)
	})

	// A capture group takes one suffix: the lowest number free for all members.
	// Its part in a folder copied as is takes its own; a sidecar put beside that
	// takes the photo's, or the next one free.
	groupOf := func(m *masterFile) string {
		switch {
		case broughtIn(m):
			return ""
		case m.pairKey != "" && len(m.sendTo) > 0:
			return m.pairKey + "|as is"
		}
		return m.pairKey
	}
	groups := map[string][]int{}
	for _, i := range order {
		if k := groupOf(&masters[i]); k != "" {
			groups[k] = append(groups[k], i)
		}
	}
	numberOf := map[int64]string{} // "_2", of the files copied as is
	done := make([]bool, len(masters))
	for _, i := range order {
		if done[i] {
			continue
		}
		members := []int{i}
		if k := groupOf(&masters[i]); k != "" {
			members = groups[k]
		}
		paths := make([]string, len(members))
		for _, j := range members {
			done[j] = true
		}
		assignSuffix(taken, paths, func(k int) captureFile {
			m := &masters[members[k]]
			_, volume := m.source()
			name := path.SanitizeFileName(m.FileName)
			if broughtIn(m) {
				ext := filepath.Ext(name)
				name = strings.TrimSuffix(name, ext) + numberOf[m.with] + ext
			}
			return captureFile{dirPath(m.dir) + "/" + name, volume}
		})
		for k, j := range members {
			m := &masters[j]
			m.targetPath = paths[k]
			if len(m.sendTo) > 0 {
				name := path.SanitizeFileName(m.FileName)
				ext := filepath.Ext(name)
				numberOf[m.FileID] = strings.TrimSuffix(strings.TrimPrefix(m.targetPath, dirPath(m.dir)+"/"+strings.TrimSuffix(name, ext)), ext)
			}
		}
	}
}

// Sample is one synthetic file for PreviewPaths: the derived facts a master
// carries after Plan's first half.
type Sample struct {
	TakenAt      time.Time
	Location     string // resolved city; "" = unknown
	Device       string
	MediaType    string // classifier.MediaTypeVideo, else treated as a photo
	FileName     string
	Width        int64
	Height       int64
	AtSavedPlace bool
}

// PreviewPaths runs assignTargetPaths over made-up files, so a settings example
// is the real proposal. Paths come back in capture-time order.
func PreviewPaths(cfg Config, samples []Sample) []string {
	masters := mastersOf(samples)
	assignTargetPaths(context.Background(), masters, cfg)
	paths := make([]string, len(masters))
	for i := range masters {
		paths[i] = masters[i].targetPath
	}
	return paths
}

// mastersOf is samples as masters past Plan's first half, ready for assignTargetPaths.
func mastersOf(samples []Sample) []masterFile {
	masters := make([]masterFile, len(samples))
	for i, s := range samples {
		masters[i] = masterFile{
			FileName:     s.FileName,
			MediaType:    s.MediaType,
			takenAt:      s.TakenAt,
			location:     s.Location,
			atSavedPlace: s.AtSavedPlace,
			device:       s.Device,
			width:        s.Width,
			height:       s.Height,
		}
	}
	return masters
}

// forEachMaster runs fn over every master on `workers` goroutines (<= 1 runs
// the plain loop). fn may write only to its own master or slot i.
func forEachMaster(ctx context.Context, masters []masterFile, workers int, fn func(i int, m *masterFile)) {
	if workers <= 1 {
		for i := range masters {
			if ctx.Err() != nil {
				return
			}
			fn(i, &masters[i])
		}
		return
	}

	// Hand out contiguous runs, not single indices: one channel send per file
	// costs more than the work for cheap passes.
	const runSize = 512
	type run struct {
		base    int // index this run's first master sits at, for callers that need it
		masters []masterFile
	}
	runs := make(chan run, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for r := range runs {
				for i := range r.masters {
					fn(r.base+i, &r.masters[i])
				}
			}
		})
	}
	base := 0
	for chunk := range slices.Chunk(masters, runSize) {
		if ctx.Err() != nil {
			break
		}
		runs <- run{base, chunk}
		base += len(chunk)
	}
	close(runs)
	wg.Wait()
}

// deriveAll fills each master's derived fields from the stored metadata;
// files on disk are never read again.
func deriveAll(ctx context.Context, masters []masterFile, cfg Config) {
	forEachMaster(ctx, masters, cfg.Workers, func(_ int, m *masterFile) {
		m.takenAt = m.captureTime()
		if m.DBWidth != nil {
			m.width = *m.DBWidth
		}
		if m.DBHeight != nil {
			m.height = *m.DBHeight
		}
		// orientations 5-8 store the pixels rotated 90°/270°; swap so the
		// orientation level reflects how the shot is viewed
		if o := m.DBOrientation; o != nil && *o >= 5 && *o <= 8 {
			m.width, m.height = m.height, m.width
		}

		if m.DBLat != nil && m.DBLon != nil {
			m.hasGPS, m.lat, m.lon = true, *m.DBLat, *m.DBLon
		}

		m.device = deviceName(deref(m.DBMake), deref(m.DBModel))
	})
}

// resolveLocations reverse-geocodes every GPS-tagged master, then folds a
// city within range of a saved place into that place.
func resolveLocations(ctx context.Context, masters []masterFile, cfg Config, geo *location.Resolver, log logger.Logger) {
	if geo == nil {
		return
	}
	forEachMaster(ctx, masters, cfg.Workers, func(_ int, m *masterFile) {
		if !m.hasGPS {
			return
		}
		city, err := geo.Lookup(ctx, m.lat, m.lon)
		if err != nil {
			log.Debug("No location for coordinates", "lat", m.lat, "lon", m.lon, "error", err)
			return
		}
		m.location, m.city = city, city
		for _, a := range cfg.Anchors {
			dLat, dLon := m.lat-a.Lat, m.lon-a.Lon
			if dLat*dLat+dLon*dLon <= location.MaxDistSquared {
				m.location = a.FolderName
				m.atSavedPlace = true
				break
			}
		}
	})
}

// fallbackDir is the folder for files with no date at all.
const fallbackDir = "Unsorted"

// UnknownLocation is the location folder a file with no resolvable place gets
// when located siblings share its parent folder.
const UnknownLocation = "Unknown"

// hasLocationLevel reports whether dirFor emits a location level for m at all
// — an undated file goes straight to Fallback and a screenshot to Screenshots.
func hasLocationLevel(m *masterFile) bool {
	return !m.takenAt.IsZero() && !m.IsScreenshot
}

// locationParent is the folder path m's location level sits under: everything
// dirFor emits above it. Files sharing it are siblings at that level.
//
// computed pre-merge, so a located sibling that the day merge (step 6)
// later lifts into a day *range* leaves the Unknown behind alone in its day.
// Order the two passes properly if that shows up in practice.
func locationParent(m *masterFile, skip map[string]bool, cfg Config) string {
	parts := monthParts(m)
	for _, level := range cfg.Rules {
		if level == RuleLocation {
			break
		}
		if skip[level] {
			continue
		}
		if seg := segmentFor(m, level, cfg); seg != "" {
			parts = append(parts, path.SanitizeSegment(seg))
		}
	}
	return strings.Join(parts, "/")
}

// crossesFolderMonth reports whether m was shot in a different month from its
// folder's (a cluster or day run crossing a month end). Such a file gets a
// month-qualified day folder and its full date in its folders' bounds.
func crossesFolderMonth(m *masterFile) bool {
	t, f := m.takenAt, m.folderTime()
	return t.Year() != f.Year() || t.Month() != f.Month()
}

// calendarDay numbers t's date so consecutive dates are consecutive ints
// across a month or year end, which day-of-month is not.
func calendarDay(t time.Time) int {
	return int(time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC).Unix() / 86400)
}

// dayStart is the midnight calendarDay numbered d.
func dayStart(d int) time.Time {
	return time.Unix(int64(d)*86400, 0).UTC()
}

// dayRange names a merged run: "28_31" inside one month, eventSegment's
// cross-month shape ("Aug_28-Sep_04", "Dec_30-Jan_02") across one.
func dayRange(lo, hi time.Time) string {
	if lo.Year() == hi.Year() && lo.Month() == hi.Month() {
		return formatDayRange(lo.Day(), hi.Day())
	}
	return eventSegment(lo, hi)
}

// parseDayRange reads a Date folder name ("03" or "01_02") back into its days;
// ok is false for anything else.
func parseDayRange(name string) (lo, hi int, ok bool) {
	a, b, found := strings.Cut(name, "_")
	if !found {
		b = a
	}
	if len(a) != 2 || len(b) != 2 {
		return 0, 0, false
	}
	lo, errA := strconv.Atoi(a)
	hi, errB := strconv.Atoi(b)
	if errA != nil || errB != nil || lo < 1 || lo > 31 || hi < 1 || hi > 31 {
		return 0, 0, false
	}
	return lo, hi, true
}

// formatDayRange names a Date folder for days lo..hi of one month: "03", or
// "01_02" for a merged run. parseDayRange reads it back.
func formatDayRange(lo, hi int) string {
	if lo == hi {
		return fmt.Sprintf("%02d", lo)
	}
	return fmt.Sprintf("%02d_%02d", lo, hi)
}

// assignSuffix fills paths with each member's path, _N added before its
// extension, using the lowest N (1 = no suffix) free for all of them, and marks
// them taken. Members wanting one path take a suffix per capture. Shared by
// assignTargetPaths and Confirm so both agree on what a collision is.
func assignSuffix(taken map[string]bool, paths []string, member func(k int) captureFile) {
	all := make([]int, len(paths))
	for k := range all {
		all[k] = k
	}
	for _, capture := range splitCaptures(all, member, byVolume) {
		// a capture's paths differ from each other, with any suffix, so this
		// ends once N passes the names taken
		for n, free := 1, false; !free; n++ {
			suffix := ""
			if n > 1 {
				suffix = fmt.Sprintf("_%d", n)
			}
			free = true
			for _, k := range capture {
				p := member(k).path
				ext := filepath.Ext(p)
				paths[k] = strings.TrimSuffix(p, ext) + suffix + ext
				if taken[nameKey(paths[k])] {
					free = false
					break
				}
			}
		}
		for _, k := range capture {
			taken[nameKey(paths[k])] = true
		}
	}
}

// captureFile is what splitCaptures tells one capture's files from another's by.
type captureFile struct{ path, volume string }

// upperExt reports whether name's extension is all capitals: one capture's
// files are named in one style.
func upperExt(name string) bool {
	ext := filepath.Ext(name)
	return ext == strings.ToUpper(ext)
}

// splitBy is how splitCaptures parts files wanting one path, tried in order.
type splitBy int

const (
	byVolume splitBy = iota
	byExtensionCase
	byPath // the first file of each path, then the next: always parts them
)

// splitCaptures parts the files of one capture group until no two in a part
// want the same path: such files are different captures (two cards mounted in
// turn at one path, IMG_1.JPG beside IMG_1.jpg). A group with no such files
// comes back whole, however many volumes it spans.
func splitCaptures(members []int, file func(i int) captureFile, by splitBy) [][]int {
	if len(members) == 1 {
		return [][]int{members}
	}
	count := map[string]int{}
	clash := false
	parts := map[string][]int{}
	var order []string
	for _, i := range members {
		f := file(i)
		key := nameKey(f.path)
		clash = clash || count[key] > 0
		var part string
		switch by {
		case byVolume:
			part = f.volume
		case byExtensionCase:
			part = strconv.FormatBool(upperExt(f.path))
		case byPath:
			part = strconv.Itoa(count[key])
		}
		count[key]++
		if parts[part] == nil {
			order = append(order, part)
		}
		parts[part] = append(parts[part], i)
	}
	if !clash {
		return [][]int{members}
	}
	var out [][]int
	for _, part := range order {
		out = append(out, splitCaptures(parts[part], file, min(by+1, byPath))...)
	}
	return out
}

// pairLiveVideos puts a Live Photo's video in its photo's capture group for
// the suffix and ordering key only, never the folder (videos stay out of
// captureDirs). Files with one Live Photo id (liveID) are a pair whatever their
// names and times, and files with two never are (otherLiveIn). Without an id on
// both, a video goes to a photo of its name within liveVideoLead and
// liveVideoLag. Of several photos the closest in time wins, but where photos
// wanted one name a photo of the video's own volume comes first; of those
// equally close, the one with the video's own name, then the first by name. key
// says where a video's photo is looked for: captureKey, in its source folder, or
// captureStem alone for copied files, whose source folder is gone; the video's
// own folder then comes first. photoOf is each paired video's photo, by index.
func pairLiveVideos(masters []masterFile, key func(dir, name string) string) (photoOf map[int]int) {
	photoOf = map[int]int{}
	photos := map[string][]int{} // by name, and by id: no name is one
	for i := range masters {
		m := &masters[i]
		if !isPhoto(m) {
			continue
		}
		k := key(m.FileDir, m.FileName) // a photo's own folder is its source
		photos[k] = append(photos[k], i)
		if id := m.liveID(); id != "" {
			k := key(m.FileDir, id)
			photos[k] = append(photos[k], i)
		}
	}
	otherLive := otherLiveIn(masters)
	for i := range masters {
		v := &masters[i]
		if v.MediaType != classifier.MediaTypeVideo {
			continue
		}
		var best *masterFile
		var bestRank []int
		dir, volume := v.source()
		candidates := photos[key(dir, v.FileName)]
		if id := v.liveID(); id != "" {
			candidates = slices.Concat(photos[key(dir, id)], candidates)
		}
		for _, j := range candidates {
			p := &masters[j]
			lead := p.takenAt.Sub(v.takenAt) // how long before the photo the video began
			byName, otherFolder, otherVolume, otherCase := 0, 0, 0, 0
			if !sameLive(p, v) {
				byName = 1
				if otherLive(p, v) || lead > liveVideoLead || lead < -liveVideoLag || (v.device != "" && p.device != "" && v.device != p.device) {
					continue
				}
			}
			if p.FileDir != dir {
				otherFolder = 1
			}
			if p.nameClash && p.VolumeUUID != volume {
				otherVolume = 1
			}
			if p.nameClash && upperExt(p.FileName) != upperExt(v.FileName) {
				otherCase = 1
			}
			rank := []int{byName, otherFolder, otherVolume, int(lead.Abs()), otherCase}
			// by name before hash: an edit saves a photo and a video of its own,
			// taken at the very time of the first two
			if best == nil || cmp.Or(slices.Compare(rank, bestRank), cmp.Compare(otherName(p, v), otherName(best, v)),
				strings.Compare(p.FileName, best.FileName), strings.Compare(p.orderHash, best.orderHash)) < 0 {
				best, bestRank, photoOf[i] = p, rank, j
			}
		}
		if best == nil {
			continue
		}
		if best.pairKey == "" {
			best.pairKey = best.absPath // ungrouped photo: its own path names the pair
		}
		v.pairKey, v.orderTime, v.orderHash = best.pairKey, best.orderTime, best.orderHash
		v.liveOf = best.FileID
	}
	return photoOf
}

// liveID is the id Apple writes into both files of a Live Photo; "" when m has
// none, or was read before the scan asked for it.
func (m *masterFile) liveID() string { return deref(m.DBLiveID) }

// sameLive reports whether a and b have one Live Photo id.
func sameLive(a, b *masterFile) bool { return a.liveID() != "" && a.liveID() == b.liveID() }

// namedTogether reports whether a and b, once copied, still show to belong
// together: by one Live Photo id or by their names.
func namedTogether(a, b *masterFile) bool {
	return sameLive(a, b) || captureStem(a.FileName) == captureStem(b.FileName)
}

// otherLiveIn tells whether a photo and a video of files are two Live Photos by
// their ids. A photo without one, a RAW, goes by those of its capture group.
func otherLiveIn(files []masterFile) func(photo, video *masterFile) bool {
	ids := map[string][]string{} // by pairKey
	for i := range files {
		if m := &files[i]; isPhoto(m) && m.pairKey != "" && m.liveID() != "" {
			ids[m.pairKey] = append(ids[m.pairKey], m.liveID())
		}
	}
	return func(photo, video *masterFile) bool {
		if video.liveID() == "" {
			return false
		}
		if photo.liveID() != "" {
			return photo.liveID() != video.liveID()
		}
		return photo.pairKey != "" && len(ids[photo.pairKey]) > 0 && !slices.Contains(ids[photo.pairKey], video.liveID())
	}
}

// otherName is 0 when a and b have one name but for the extension, else 1.
func otherName(a, b *masterFile) int {
	if sameStem(a.FileName, b.FileName) {
		return 0
	}
	return 1
}

// sameStem reports whether two file names differ in their extension at most.
func sameStem(a, b string) bool {
	return strings.TrimSuffix(a, filepath.Ext(a)) == strings.TrimSuffix(b, filepath.Ext(b))
}

// nameKey is what two paths are compared by: NFC and case-folded, because
// Café in NFC and NFD, or IMG.JPG and img.jpg, are one name on macOS and Windows.
func nameKey(p string) string {
	return strings.ToLower(norm.NFC.String(p))
}

// editPrefix starts the name an iPhone gives the edited version of a photo.
const editPrefix = "IMG_E"

// variantPrefixes fold a phone's edited/original filename markers to the
// canonical form, so IMG_E1783 and IMG_O1783 group with IMG_1783.
var variantPrefixes = []struct{ variant, canonical string }{
	{editPrefix, "IMG_"},
	{"IMG_O", "IMG_"},
}

// captureAgreementWindow is how far apart two EXIF capture times may sit and
// still be one capture: an edit is written seconds after its original, while a
// reused filename counter is hours or days apart.
const captureAgreementWindow = 5 * time.Minute

// A Live Photo's video is dated when its recording began, before the shutter:
// up to three seconds of recording, and one because times are whole seconds.
// The lag is only for clocks that round.
const (
	liveVideoLead = 4 * time.Second
	liveVideoLag  = time.Second
)

// captureKey groups files that are one capture: same source folder, same
// captureStem. Shared by the planner and Confirm so both group alike.
func captureKey(dir, name string) string { return dir + "|" + captureStem(name) }

// captureStem normalizes a filename to the key used to group same-capture
// files: strip the extension, then fold a known variant prefix.
func captureStem(filename string) string {
	base := strings.TrimSuffix(filename, filepath.Ext(filename))
	for _, p := range variantPrefixes {
		if strings.HasPrefix(base, p.variant) {
			return p.canonical + base[len(p.variant):]
		}
	}
	return base
}

// hasExifTime reports whether m's takenAt came from a real EXIF tag rather
// than deriveAll's file-mtime fallback — exif never runs on a sidecar, so
// this is false for every .AAE regardless of what takenAt ended up holding.
func (m *masterFile) hasExifTime() bool {
	return deref(m.DBDateTaken) != "" || deref(m.DBCreationDate) != "" || deref(m.DBCreateDate) != "" || deref(m.DBMediaCreateDate) != ""
}

// captureDirs finds files that are one capture split across extensions
// (edit/sidecar bundle, RAW+JPG), gives each its leader's directory, and
// returns each grouped index with its leader's.
func captureDirs(masters []masterFile, skip map[string]bool, cfg Config) (leaderOf map[int]int) {
	type group struct{ members []int }
	groups := map[string]*group{}
	for i := range masters {
		// videos stay out so a Live Photo video isn't pushed across the
		// Photos/Videos split
		if masters[i].MediaType == classifier.MediaTypeVideo {
			continue
		}
		// candidate key: same source directory + same captureStem
		dir, _ := masters[i].source()
		key := captureKey(dir, masters[i].FileName)
		g := groups[key]
		if g == nil {
			g = &group{}
			groups[key] = g
		}
		g.members = append(g.members, i)
	}

	leaderOf = map[int]int{}
	captures := map[string]*group{}
	for key, g := range groups {
		if len(g.members) < 2 {
			continue
		}
		// A group needs its EXIF-timed members to agree on time (filename
		// counters get reused) and, where known, on device. A sidecar has no
		// EXIF time and rides along.
		var lo, hi time.Time
		device := ""
		deviceMismatch := false
		for _, i := range g.members {
			m := &masters[i]
			if !m.hasExifTime() {
				continue
			}
			switch t := m.takenAt; {
			case lo.IsZero():
				lo, hi = t, t
			case t.Before(lo):
				lo = t
			case t.After(hi):
				hi = t
			}
			if m.device != "" {
				switch {
				case device == "":
					device = m.device
				case device != m.device:
					deviceMismatch = true
				}
			}
		}
		if lo.IsZero() || hi.Sub(lo) > captureAgreementWindow || deviceMismatch {
			continue // can't safely anchor this group — leave members independent
		}

		parts := splitCaptures(g.members, func(i int) captureFile {
			_, volume := masters[i].source()
			return captureFile{path.SanitizeFileName(masters[i].FileName), volume}
		}, byVolume)
		if len(parts) == 1 {
			captures[key] = g
			continue
		}
		for n, members := range parts {
			partKey := fmt.Sprintf("%s|%d", key, n)
			for _, i := range members {
				masters[i].pairKey, masters[i].nameClash = partKey, true
			}
			// sidecars whose own photo is not here follow no other
			hasPhoto := slices.ContainsFunc(members, func(i int) bool { return masters[i].MediaType != classifier.MediaTypeSidecar })
			if hasPhoto && len(members) > 1 {
				captures[partKey] = &group{members}
			}
		}
	}

	for key, g := range captures {
		// leader: screenshot (Rules don't apply to it), then non-sidecar, then
		// located over unlocated, then canonical filename, then input order
		leader, bestScore := g.members[0], -1
		for _, i := range g.members {
			score := 0
			if masters[i].IsScreenshot {
				score += 8
			}
			if masters[i].MediaType != classifier.MediaTypeSidecar {
				score += 4
			}
			at := masters[i].location
			if masters[i].trip != nil { // location is its main place by now
				at = masters[i].stop
			}
			if at != "" && at != UnknownLocation {
				score += 2
			}
			name := masters[i].FileName
			if captureStem(name) == strings.TrimSuffix(name, filepath.Ext(name)) {
				score++
			}
			if score > bestScore {
				leader, bestScore = i, score
			}
		}
		dirFor(&masters[leader], skip, cfg)
		for _, i := range g.members {
			leaderOf[i] = leader
			// levels and bounds come with the directory, or the member has no
			// location folder (and no GPS for review renames)
			masters[i].dir = masters[leader].dir
			// a sidecar found elsewhere goes beside its photo in a folder copied as is
			if masters[i].with != 0 {
				masters[i].sendTo = masters[leader].sendTo
			}
			// the leader's time and hash also rank the member when names
			// collide, so a sidecar keeps its photo's suffix
			masters[i].orderTime = masters[leader].takenAt
			masters[i].orderHash = masters[leader].contentID()
			masters[i].pairKey = key
			// and its folder date, or a sidecar (file mtime only) lands in a
			// different month than its path
			//
			// an undated leader has no folder time to copy, so a dated
			// member still lands in its own Fallback folder. Give masterFile an
			// explicit folder time if that turns up.
			masters[i].folderDate = masters[leader].folderTime()
		}
	}
	return leaderOf
}

// monthParts is the Year and Month folder pair from folderTime, shared by
// dirFor and locationParent so they agree on a file's month.
func monthParts(m *masterFile) []string {
	t := m.folderTime()
	return []string{
		strconv.Itoa(t.Year()),
		// number-first so months sort chronologically in the review tree,
		// Finder and ls; bare names put December above November
		t.Format("01_January"),
	}
}

// dirFor sets m.dir from the Rules, in order. skip names the levels
// assignTargetPaths step 3 found nothing to say with.
func dirFor(m *masterFile, skip map[string]bool, cfg Config) {
	if m.takenAt.IsZero() {
		m.dir = []segment{{fallbackDir, LevelFallback, Bounds{{}}}}
		return
	}

	month := monthParts(m)
	dir := []segment{
		{month[0], LevelYear, Bounds{boundsFor(m, LevelYear)}},
		{month[1], LevelMonth, Bounds{boundsFor(m, LevelMonth)}},
	}

	// A screenshot has no location/device/orientation worth a folder of its
	// own — group every screenshot in the month together instead of letting
	// the configured Rules fragment them.
	if m.IsScreenshot {
		m.dir = append(dir, segment{"Screenshots", LevelScreenshots, Bounds{{}}})
		return
	}

	for _, level := range cfg.Rules {
		if skip[level] {
			continue
		}
		seg := segmentFor(m, level, cfg)
		if seg == "" {
			continue // level not derivable for this file — skip the folder
		}
		bounds := Bounds{boundsFor(m, level)}
		switch level {
		case RuleLocation:
			bounds = append(bounds, m.stopBounds()...)
		case RuleDate:
			bounds = append(bounds, m.passedOver...)
		}
		dir = append(dir, segment{path.SanitizeSegment(seg), level, bounds})
	}
	m.dir = dir
}

// stopBounds is what a stop on the way adds to its trip's folder: the place, on
// that day.
func (m *masterFile) stopBounds() Bounds {
	if m.trip == nil || m.stop == "" || m.stop == m.location {
		return nil
	}
	stop := fullDate(m)
	stop.Location = []string{m.stop}
	return Bounds{stop}
}

// boundsFor is the constraint one dirFor folder puts on m: the value the
// segment came from, not its name.
func boundsFor(m *masterFile, level string) Constraint {
	switch level {
	case LevelYear:
		if m.takenAt.Year() != m.folderTime().Year() {
			return fullDate(m)
		}
		return Constraint{Year: []int{m.folderTime().Year()}}
	case LevelMonth:
		if crossesFolderMonth(m) {
			return fullDate(m)
		}
		return Constraint{Month: []int{int(m.folderTime().Month())}}
	case RuleDate:
		return dayBounds(m)
	case RuleLocation:
		if m.location == "" {
			return dayBounds(m) // a dated event segment standing in for a place
		}
		places := []string{m.location}
		if m.city != "" && m.city != m.location {
			places = append(places, m.city)
			slices.Sort(places)
		}
		return Constraint{Location: places}
	case RuleDevice:
		return Constraint{Device: []string{m.device}}
	case RuleOrientation, RuleMedia:
		seg := segmentFor(m, level, Config{})
		if level == RuleOrientation {
			return Constraint{Orientation: []string{seg}}
		}
		return Constraint{Media: []string{seg}}
	}
	return Constraint{}
}

// dayBounds is the day m was shot, for a folder named after dates.
func dayBounds(m *masterFile) Constraint {
	if crossesFolderMonth(m) {
		return fullDate(m)
	}
	return Constraint{Date: []int{m.takenAt.Day()}}
}

// fullDate is the year+month+day alternative a file shot outside its folder's
// month adds to its folders' bounds; separate month and day sets would admit
// dates that were never there.
func fullDate(m *masterFile) Constraint {
	t := m.takenAt
	return Constraint{Year: []int{t.Year()}, Month: []int{int(t.Month())}, Date: []int{t.Day()}}
}

// segmentFor is the folder name one grouping level gives this file, or "" when
// the level isn't derivable for it (unknown device, no dimensions).
func segmentFor(m *masterFile, level string, cfg Config) string {
	switch level {
	case RuleLocation:
		// SavedPlacesDateOnly: an everyday place gets no location folder, just
		// the (possibly merged) date range — m.location itself stays real,
		// it's only the folder that's suppressed. Unless the day holds files
		// from elsewhere too; see assignTargetPaths step 4.
		if m.atSavedPlace && cfg.SavedPlacesDateOnly && !m.keepLocationFolder {
			return ""
		}
		// ladder: resolved city → dated event segment → nothing. No device
		// fallback: an unknown location says nothing rather than something false.
		switch {
		case m.location != "":
			return m.location
		// a Day level already carries the date; a second one beside it reads
		// as "…/03/03-05/"
		case m.eventSegment != "" && !slices.Contains(cfg.Rules, RuleDate):
			return m.eventSegment
		default:
			return ""
		}
	case RuleDate:
		if m.dayOverride != "" {
			return m.dayOverride // merged consecutive same-location day range
		}
		if crossesFolderMonth(m) {
			// the cluster filed this file under another month; a bare "02"
			// would read as that month's day and collide with it
			return m.takenAt.Format("Jan_02")
		}
		return formatDayRange(m.takenAt.Day(), m.takenAt.Day())
	case RuleDevice:
		return m.device
	case RuleOrientation:
		if m.width == 0 || m.height == 0 {
			return ""
		}
		if m.height > m.width {
			return "Portrait"
		}
		return "Landscape"
	case RuleMedia:
		if m.MediaType == classifier.MediaTypeVideo {
			return "Videos"
		}
		return "Photos"
	}
	return ""
}

// collapsibleLevels are worth dropping when they carry no information. Date
// and location never collapse — they're how a person recognizes a folder;
// [m] in the review TUI is the deliberate way to fold days together.
var collapsibleLevels = map[string]bool{
	RuleDevice:      true,
	RuleOrientation: true,
	RuleMedia:       true,
}

/* small parsing helpers — exiftool values arrive as strings */

// stripOffset removes a trailing timezone offset ("+05:30", "Z") so the value
// parses as the naive wall-clock every other capture-time tag is (see deriveAll).
// Exiftool dates use colons, so the offset is the only '+'/'-' in the string.
func stripOffset(s string) string {
	s = strings.TrimSuffix(s, "Z")
	if i := strings.LastIndexAny(s, "+-"); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}

// looseTimeLayouts is tried in order, so the plain exiftool shape leads: it is
// what almost every DateTimeOriginal parses as, and every layout ahead of it is
// a parse attempt that fails for the common case.
var looseTimeLayouts = []string{
	"2006:01:02 15:04:05",
	"2006:01:02 15:04:05.999999999-07:00",
	"2006:01:02 15:04:05-07:00",
	"2006:01:02 15:04:05.999999999",
	"2006-01-02T15:04:05.999999999", // db.TimeLayout: stored file dates
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02 15:04:05",
	"2006-01-02",
}

func parseTimeLoose(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range looseTimeLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			// Some devices write a bogus CreateDate (e.g. a QuickTime
			// epoch/offset bug landing pre-1970) that still parses cleanly;
			// reject it so firstTime falls through to the next candidate
			// (MediaCreateDate) instead of taking a wrong-but-valid date.
			if t.Year() < 1970 {
				return time.Time{}, false
			}
			return t, true
		}
	}
	return time.Time{}, false
}

// firstTime returns the first candidate that parses as a timestamp
func firstTime(candidates ...string) time.Time {
	for _, c := range candidates {
		if t, ok := parseTimeLoose(c); ok {
			return t
		}
	}
	return time.Time{}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// caseWhitelist are words whose mixed casing is already correct and must
// survive title-casing. Matched case-insensitively.
var caseWhitelist = map[string]string{
	"iphone": "iPhone",
}

// isWordDelim reports whether r separates words in a derived name.
func isWordDelim(r rune) bool {
	return r == ' ' || r == '_' || r == '-'
}

// caseName title-cases a derived name, preserving words in caseWhitelist.
func caseName(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	start := 0
	for i, r := range name {
		if !isWordDelim(r) {
			continue
		}
		b.WriteString(titleWord(name[start:i]))
		b.WriteRune(r)
		start = i + 1
	}
	b.WriteString(titleWord(name[start:]))
	return b.String()
}

// titleWord title-cases a single word unless it matches caseWhitelist. A
// model number ("700D") or a short all-caps word ("EOS", "DJI") keeps its
// letters as written.
func titleWord(w string) string {
	if exact, ok := caseWhitelist[strings.ToLower(w)]; ok {
		return exact
	}
	if w == "" {
		return ""
	}
	runes := []rune(w)
	keep := strings.ContainsAny(w, "0123456789") ||
		(len(runes) <= maxKeptCapsWord && strings.ToUpper(w) == w)
	runes[0] = unicode.ToUpper(runes[0])
	for i := 1; i < len(runes) && !keep; i++ {
		runes[i] = unicode.ToLower(runes[i])
	}
	return string(runes)
}

// maxKeptCapsWord is the longest all-caps word read as a short form and kept;
// longer ones ("CANON", "NIKON") are a maker shouting and get title-cased.
const maxKeptCapsWord = 3

// deviceName joins Make and Model, skipping the make when the model already
// starts with it.
func deviceName(mk, model string) string {
	switch {
	case model == "":
		return mk
	case mk == "" || strings.Contains(strings.ToLower(model), strings.ToLower(mk)):
		return model
	default:
		return mk + " " + model
	}
}
