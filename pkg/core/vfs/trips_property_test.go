package vfs

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/install/installtest"
	wspath "github.com/jammutkarsh/wandersort/pkg/path"
)

// tripLibraries is how many made-up libraries TestRandomTrips plans.
const tripLibraries = 30

// Whatever two phones shot at home and away, whatever is copied, renamed and found
// in between: a plan made again is the same, a copied file stays, the files of a
// shot are in one folder, one that says so, a photo from home is in no trip, one
// without a place is where its own phone was, a trip is in the month it began, and a
// folder copied as is keeps its files.
func TestRandomTrips(t *testing.T) {
	ctx := context.Background()
	geo := installtest.Resolver(t)
	home := [2]float64{22.7196, 75.8577}
	away := []struct {
		name string
		gps  [2]float64
	}{{"Panjim, India", panji}, {"New Delhi", delhi}, {"Pune", [2]float64{18.51957, 73.85535}}}
	var tripNames []string // the folders of a trip
	for _, p := range away {
		tripNames = append(tripNames, wspath.SanitizeSegment(p.name))
	}
	type file struct {
		shot  int
		at    time.Time
		place string // "" unknown, "home"
		phone int
		away  bool // where it was really taken, whatever it says
		asIs  bool
		media string
	}
	for seed := range uint64(tripLibraries) {
		rng := rand.New(rand.NewPCG(seed, 11))
		h := newHarness(t)
		files := map[int64]file{}
		hashes := map[int64]string{}
		shots := 0
		start := time.Date(2023, 12, 18, 0, 0, 0, 0, time.UTC)
		// away on these days, by phone
		trips := [][2]int{{2 + rng.IntN(4), 8 + rng.IntN(5)}, {13 + rng.IntN(4), 18 + rng.IntN(4)}}
		var last time.Time
		shoot := func(n int) {
			for range n {
				shots++
				phone := rng.IntN(4) // 0 and 1 travel, 1 without GPS, 2 stays, 3 copied as is
				at := start.AddDate(0, 0, rng.IntN(24)).Add(time.Duration(7*60+rng.IntN(15*60)) * time.Minute)
				if !last.IsZero() && rng.IntN(2) == 0 { // near the one before, often another phone's
					at = last.Add(time.Duration(rng.IntN(100)-50) * time.Minute)
				}
				switch leaves := start.AddDate(0, 0, trips[1][0]); shots { // an evening at home, and off in the morning
				case 1:
					phone, at = 2, leaves.Add(-2*time.Hour)
				case 2:
					phone, at = 0, leaves.Add(8*time.Hour)
				}
				last = at
				day := int(at.Sub(start) / (24 * time.Hour))
				f := file{shot: shots, at: at, place: "home", phone: phone, asIs: phone == 3, media: classifier.MediaTypeImage}
				gps := home
				if phone < 2 && slices.ContainsFunc(trips, func(d [2]int) bool { return day >= d[0] && day <= d[1] }) {
					p := away[rng.IntN(len(away))]
					f.place, gps, f.away = p.name, p.gps, true
				}
				if phone == 1 || rng.IntN(6) == 0 {
					f.place, gps = "", [2]float64{}
				}
				meta := metaWith(at.Format("2006:01:02 15:04:05"), gps[0], gps[1], 3024, 4032)
				meta.Model = fmt.Sprintf("Phone %d", phone)
				dir := fmt.Sprintf("phone%d/", phone)
				if f.asIs {
					dir = "asis/sub/"
				}
				add := func(name, media string, meta classifier.CommonMetadata) {
					g := f
					g.media = media
					id := h.addFile(t, dir+name, media, meta)
					files[id], hashes[id] = g, fmt.Sprintf("hash-%d", id)
				}
				name := fmt.Sprintf("IMG_%04d", shots)
				add(name+".HEIC", classifier.MediaTypeImage, meta)
				if rng.IntN(4) == 0 {
					add(name+".AAE", classifier.MediaTypeSidecar, classifier.CommonMetadata{})
				}
				if rng.IntN(5) == 0 {
					raw := meta
					raw.GPSLatitude, raw.GPSLongitude = "", ""
					add(name+".DNG", classifier.MediaTypeRaw, raw)
				}
				if rng.IntN(5) == 0 {
					add(strings.Replace(name, "IMG_", "IMG_E", 1)+".HEIC", classifier.MediaTypeImage, meta)
				}
			}
		}
		cfg := DefaultConfig()
		cfg.Rules = [][]string{{RuleLocation}, {RuleDate, RuleLocation}, {RuleLocation, RuleDevice}, {RuleDevice, RuleLocation}}[rng.IntN(4)]
		cfg.SendTo = []config.FolderRule{{Source: "/src/asis", SendTo: "asis"}}
		cfg.SavedPlacesDateOnly = rng.IntN(2) == 0
		addHomeAnchor(&cfg, "Indore", home[0], home[1])

		placed, renamed := map[int64]string{}, false
		for round := range 3 {
			shoot(15 + rng.IntN(15))
			fail := func(format string, args ...any) {
				t.Helper()
				t.Errorf("library %d, round %d, %v: %s", seed, round, cfg.Rules, fmt.Sprintf(format, args...))
			}
			first := h.build(t, cfg, geo)
			rows := h.build(t, cfg, geo)
			var chains map[int64][]segment
			{
				folders, err := loadFolderRows(ctx, h.d.SQL)
				if err != nil {
					t.Fatal(err)
				}
				var nodes []struct {
					File int64 `db:"file_id"`
					Node int64 `db:"node_id"`
				}
				if err := h.d.SQL.Select(&nodes, `SELECT file_id, node_id FROM virtual_fs_entries`); err != nil {
					t.Fatal(err)
				}
				tree := &placedTree{rows: folders}
				chains = map[int64][]segment{}
				for _, n := range nodes {
					chains[n.File] = tree.chain(n.Node)
				}
			}
			var says []file // the photos that say where they are, by time
			for _, f := range files {
				if f.place != "" && f.media == classifier.MediaTypeImage {
					says = append(says, f)
				}
			}
			slices.SortFunc(says, func(a, b file) int { return a.at.Compare(b.at) })
			dirs := map[int]string{}
			for id, row := range rows {
				f := files[id]
				if first[id].TargetPath != row.TargetPath {
					fail("planned again file %d goes to %s, was %s", id, row.TargetPath, first[id].TargetPath)
				}
				if was, ok := placed[id]; ok {
					if row.TargetPath != was {
						fail("the copied file %d is at %s, was %s", id, row.TargetPath, was)
					}
					continue
				}
				dir := path.Dir(row.TargetPath)
				if f.asIs != strings.HasPrefix(dir, "asis/sub") {
					fail("file %d of a folder copied as is (%v) goes to %s", id, f.asIs, dir)
				}
				if other, ok := dirs[f.shot]; ok && other != dir {
					fail("a shot's files go to %s and %s", dir, other)
				}
				dirs[f.shot] = dir
				if f.asIs || f.media != classifier.MediaTypeImage {
					continue
				}
				inTrip := slices.ContainsFunc(chains[id], func(folder segment) bool {
					return folder.level == RuleLocation && slices.Contains(tripNames, folder.name)
				})
				// what its own phone says up to it, and from it on
				own := slices.DeleteFunc(slices.Clone(says), func(o file) bool { return o.phone != f.phone })
				after := slices.IndexFunc(own, func(o file) bool { return !o.at.Before(f.at) })
				before := after - 1
				if f.place == "" {
					if !renamed && before >= 0 && own[after].at.Sub(own[before].at) <= maxTripGap && own[before].away == own[after].away && inTrip != own[after].away {
						fail("a photo of %s without a place, between two of its phone (away: %v), goes to %s", f.at, own[after].away, dir)
					}
					continue
				}
				if round == 0 && f.away && cfg.Rules[0] != RuleDate {
					began, sure := f.at, true // of its trip
					for ; before >= 0 && own[before].away; before-- {
						sure = sure && began.Sub(own[before].at) <= maxTripGap
						began = own[before].at
					}
					// a night at home doesn't end a stay
					stay := began.Month() == time.January && slices.ContainsFunc(slices.Collect(maps.Values(files)), func(o file) bool {
						return o.away && o.at.Month() == time.December && o.at.Day() == 31
					})
					if sure && !stay && !strings.HasPrefix(dir, began.Format("2006/01_January")) {
						fail("a photo of %s, of a trip that began on %s, goes to %s", f.at, began, dir)
					}
				}
				said := Constraint{Year: []int{f.at.Year()}, Month: []int{int(f.at.Month())}, Date: []int{f.at.Day()}, Location: []string{f.place}}
				for _, folder := range chains[id] {
					if f.place == "home" {
						said.Location = []string{"Indore"}
						if folder.level == RuleLocation && folder.name != "Indore" && !renamed {
							fail("a photo from home goes to %s", dir)
						}
					}
					if folder.level != RuleDevice && !folder.bounds.Matches(said) {
						fail("%s of %s doesn't say it holds a photo of %s: %+v", folder.name, dir, said.Location, folder.bounds)
					}
				}
			}

			if ids := folderIDs(t, h.d); rng.IntN(2) == 0 {
				tree, err := BuildTree(ctx, h.d)
				if err != nil {
					t.Fatal(err)
				}
				names := []string{}
				for dir := range ids {
					if strings.Count(dir, "/") >= 2 && !strings.HasPrefix(dir, "asis") {
						names = append(names, dir)
					}
				}
				slices.Sort(names)
				to := Edit{Op: OpRename, Node: ids[names[rng.IntN(len(names))]], To: fmt.Sprintf("Name %d", round)}
				if tree, _, err = applyEdit(tree, to); err == nil {
					renamed = true
					if err := Confirm(ctx, h.d, tree); err != nil {
						t.Fatal(err)
					}
				}
			}
			var some []string // whole shots, as a copy takes them unless it is stopped
			for id, f := range files {
				if _, ok := placed[id]; !ok && f.shot%3 != round%3 {
					some = append(some, hashes[id])
				}
			}
			h.copyIn(t, some...)
			for id, row := range h.entries(t) {
				if row.Placed {
					placed[id] = row.TargetPath
				}
			}
		}
	}
}
