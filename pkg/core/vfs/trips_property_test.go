package vfs

import (
	"context"
	"fmt"
	"math/rand/v2"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/install/installtest"
)

// tripLibraries is how many made-up libraries TestRandomTrips plans.
const tripLibraries = 30

// Whatever two phones shot at home and away, whatever is copied, renamed and found
// in between: a plan made again is the same, a copied file stays, the files of a
// shot are in one folder, one that says so, a photo from home is in no trip, and a
// folder copied as is keeps its files.
func TestRandomTrips(t *testing.T) {
	ctx := context.Background()
	geo := installtest.Resolver(t)
	home := [2]float64{22.7196, 75.8577}
	away := []struct {
		name string
		gps  [2]float64
	}{{"Panjim, India", panji}, {"New Delhi", delhi}, {"Pune", [2]float64{18.51957, 73.85535}}}
	type file struct {
		shot  int
		at    time.Time
		place string // "" unknown, "home"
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
		trips := [][2]int{{2 + rng.IntN(4), 8 + rng.IntN(5)}, {15 + rng.IntN(3), 18 + rng.IntN(4)}}
		shoot := func(n int) {
			for range n {
				shots++
				day, phone := rng.IntN(24), rng.IntN(4) // 0 and 1 travel, 1 without GPS, 2 stays, 3 copied as is
				at := start.AddDate(0, 0, day).Add(time.Duration(7*60+rng.IntN(15*60)) * time.Minute)
				f := file{shot: shots, at: at, place: "home", asIs: phone == 3, media: classifier.MediaTypeImage}
				gps := home
				if phone < 2 && slices.ContainsFunc(trips, func(d [2]int) bool { return day >= d[0] && day <= d[1] }) {
					p := away[rng.IntN(len(away))]
					f.place, gps = p.name, p.gps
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
				if f.asIs || f.media != classifier.MediaTypeImage || f.place == "" {
					continue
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
