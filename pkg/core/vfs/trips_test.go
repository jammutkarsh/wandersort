package vfs

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
	"github.com/jammutkarsh/wandersort/pkg/install/installtest"
)

// shot is a made-up file: when, and where if it says.
type shot struct {
	at, place string // "2024-01-01 10:00", after "saved " for a file with only a file date; the place "" = no GPS
	home      bool
	want      string // its folder
}

// planShots plans shots, all of one phone, and checks each one's folder.
func planShots(t *testing.T, name string, cfg Config, shots []shot) {
	t.Helper()
	planPhones(t, name, cfg, map[string][]shot{"": shots})
}

// planPhones is planShots for several phones.
func planPhones(t *testing.T, name string, cfg Config, phones map[string][]shot) {
	t.Helper()
	var files []masterFile
	want := map[string]string{}
	for phone, shots := range phones {
		for i, s := range shots {
			day, saved := strings.CutPrefix(s.at, "saved ")
			at, err := time.Parse("2006-01-02 15:04", day)
			if err != nil {
				t.Fatal(err)
			}
			f := masterFile{
				FileDir: "/src", FileName: fmt.Sprintf("%s%03d.jpg", phone, i), FileHash: fmt.Sprint(phone, i), MediaType: "IMAGE",
				DBDateTaken: new(at.Format("2006:01:02 15:04:05")), DBModel: new(phone), location: s.place, atSavedPlace: s.home,
			}
			if saved {
				f.DBDateTaken, f.ModifiedAt = nil, at.Format("2006-01-02T15:04:05.000000000")
			}
			files = append(files, f)
			want[f.FileName] = s.want
		}
	}
	for _, m := range runPlan(t, files, cfg) {
		if got := m.targetPath; got != want[m.FileName]+"/"+m.FileName {
			t.Errorf("%s: the photo %s of %s (%s) goes to %s, want %s", name, m.FileName, m.takenAt.Format("2006-01-02 15:04"), m.location, got, want[m.FileName])
		}
	}
}

func placeOnly() Config {
	cfg := DefaultConfig()
	cfg.Rules = []string{RuleLocation}
	return cfg
}

// With places and no days in the layout, days in a row at one place are one
// folder over a month's or a year's end, in the month they began.
func TestAStayOverAMonthEndIsOneFolder(t *testing.T) {
	apart := placeOnly()
	apart.MergeSameLocationDays = false
	const dec, jan = "2023/12_December/Goa", "2024/01_January/Goa"
	stay := func(third, fourth string) []shot {
		return []shot{
			{"2023-12-30 10:00", "Goa", false, dec},
			{"2023-12-31 10:00", "Goa", false, dec},
			{"2024-01-01 22:00", "Goa", false, third},
			{"2024-01-02 23:00", "Goa", false, fourth},
		}
	}
	planShots(t, "a stay", placeOnly(), stay(dec, dec))
	planShots(t, "the option off", apart, stay(jan, jan))
	planShots(t, "a day without a photo", placeOnly(), []shot{
		{"2023-12-30 10:00", "Goa", false, dec}, {"2023-12-31 10:00", "Goa", false, dec}, {"2024-01-02 10:00", "Goa", false, jan},
	})
	planShots(t, "at home", placeOnly(), []shot{
		{"2023-12-31 10:00", "Goa", true, "2023/12_December"}, {"2024-01-01 22:00", "Goa", true, "2024/01_January"},
	})
	// no home town set: weeks on end at one place are somebody's home
	var weeks []shot
	for day := time.Date(2023, 12, 1, 10, 0, 0, 0, time.UTC); len(weeks) < 40; day = day.AddDate(0, 0, 1) {
		weeks = append(weeks, shot{day.Format("2006-01-02 15:04"), "Goa", false, day.Format("2006/01_January") + "/Goa"})
	}
	planShots(t, "40 days", placeOnly(), weeks)
}

// A photo with no place goes with its neighbours in time: with both when they are
// at one place, with the only one near, with none when they differ or are far.
func TestAPhotoWithoutAPlaceGoesWithItsNeighbours(t *testing.T) {
	const goa, pune, unknown = "2024/06_June/Goa", "2024/06_June/Pune", "2024/06_June/Unknown"
	planShots(t, "a day", placeOnly(), []shot{
		{"2024-06-03 08:30", "", false, goa}, // only one after it
		{"2024-06-03 09:00", "Goa", false, goa},
		{"2024-06-03 09:50", "", false, goa},
		{"2024-06-03 10:40", "Goa", false, goa},
		{"2024-06-03 11:10", "", false, unknown}, // between two places
		{"2024-06-03 11:40", "Pune", false, pune},
		{"2024-06-03 12:30", "", false, pune},
		{"2024-06-03 13:20", "", false, unknown}, // near a guess only
	})
	planShots(t, "at home", placeOnly(), []shot{
		{"2024-07-10 09:00", "Indore", true, "2024/07_July"}, {"2024-07-10 09:30", "", false, "2024/07_July"},
	})
	for name, file := range map[string]masterFile{
		"a screenshot":        {FileName: "x.png", MediaType: "IMAGE", DBDateTaken: new("2024:06:03 09:10:00"), IsScreenshot: true},
		"dated by its file":   {FileName: "x.jpg", MediaType: "IMAGE", ModifiedAt: "2024-06-03T09:10:00.000000000"},
		"where no town is":    {FileName: "x.jpg", MediaType: "IMAGE", DBDateTaken: new("2024:06:03 09:10:00"), DBLat: new(1.5), DBLon: new(1.5)},
		"a sidecar by itself": {FileName: "x.aae", MediaType: "SIDECAR", ModifiedAt: "2024-06-03T09:10:00.000000000"},
	} {
		file.FileDir = "/src"
		files := runPlan(t, []masterFile{
			{FileDir: "/src", FileName: "a.jpg", MediaType: "IMAGE", DBDateTaken: new("2024:06:03 09:00:00"), location: "Goa"}, file,
		}, placeOnly())
		for _, m := range files {
			if m.FileName != "a.jpg" && m.location == "Goa" {
				t.Errorf("%s is sorted into %s", name, m.targetPath)
			}
		}
	}
}

// Everything between leaving home and being back is one folder, named after where
// most of the days were, in the month the trip began.
func TestATripIsOneFolder(t *testing.T) {
	const trip, home = "2023/12_December/Goa", "2023/12_December/Indore"
	at := func(day, place, want string) shot { return shot{day, place, false, want} }
	planShots(t, "over a year's end", placeOnly(), []shot{
		{"2023-12-27 09:00", "Indore", true, home},
		at("2023-12-27 14:00", "Dhule", trip), // on the way, the day of leaving
		at("2023-12-28 10:00", "Goa", trip),
		at("2023-12-29 10:00", "Hampi", trip), at("2023-12-29 11:00", "Hampi", trip), at("2023-12-29 12:00", "Hampi", trip), at("2023-12-29 13:00", "Hampi", trip),
		at("2023-12-30 03:00", "", trip), // hours from any other
		at("2023-12-31 10:00", "Goa", trip), at("2024-01-01 10:00", "Goa", trip),
		at("2024-01-02 10:00", "Dhule", trip),
		{"2024-01-02 20:00", "Indore", true, "2024/01_January/Indore"},
		at("2024-01-20 10:00", "Dhule", "2024/01_January/Dhule"), at("2024-01-20 12:00", "Nashik", "2024/01_January/Dhule"), at("2024-01-20 13:00", "Dhule", "2024/01_January/Dhule"),
		{"2024-01-20 20:00", "Indore", true, "2024/01_January/Indore"},
	})
	apart := placeOnly()
	apart.MergeSameLocationDays = false
	planShots(t, "the option off", apart, []shot{
		{"2024-03-01 09:00", "Indore", true, "2024/03_March/Indore"}, at("2024-03-01 14:00", "Dhule", "2024/03_March/Dhule"), at("2024-03-02 10:00", "Goa", "2024/03_March/Goa"),
	})
	planShots(t, "no home town", placeOnly(), []shot{
		at("2024-03-01 14:00", "Dhule", "2024/03_March/Dhule"), at("2024-03-02 10:00", "Goa", "2024/03_March/Goa"),
	})
	planShots(t, "days without a photo", placeOnly(), []shot{
		{"2024-03-01 09:00", "Indore", true, "2024/03_March/Indore"},
		at("2024-03-01 14:00", "Dhule", "2024/03_March/Goa"), at("2024-03-04 10:00", "Goa", "2024/03_March/Goa"), at("2024-03-04 11:00", "Goa", "2024/03_March/Goa"),
		at("2024-03-07 12:00", "Pune", "2024/03_March/Pune"), // home in between, for all that is known
	})
	planShots(t, "a night at home between two", placeOnly(), []shot{
		at("2024-03-01 14:00", "Goa", "2024/03_March/Goa"), {"2024-03-02 20:00", "Indore", true, "2024/03_March/Indore"}, at("2024-03-03 10:00", "Pune", "2024/03_March/Pune"),
	})
	living := []shot{{"2024-03-01 09:00", "Indore", true, "2024/03_March/Indore"}}
	for day := time.Date(2024, 3, 2, 10, 0, 0, 0, time.UTC); len(living) < 34; day = day.AddDate(0, 0, 1) {
		place := []string{"Goa", "Pune"}[len(living)%2]
		living = append(living, at(day.Format("2006-01-02 15:04"), place, day.Format("2006/01_January")+"/"+place))
	}
	planShots(t, "living elsewhere", placeOnly(), living)
	planShots(t, "with a day level", dateLocation(), []shot{
		{"2024-08-01 09:00", "Indore", true, "2024/08_August/01/Indore"},
		at("2024-08-01 20:00", "Dhule", "2024/08_August/01/Goa"), // a day is in one date folder
		at("2024-08-02 10:00", "Goa", "2024/08_August/02_05/Goa"),
		at("2024-08-03 10:00", "Hampi", "2024/08_August/02_05/Goa"),
		at("2024-08-05 10:00", "Goa", "2024/08_August/02_05/Goa"),
	})
	planShots(t, "with a day level, back in another month", dateLocation(), []shot{
		at("2024-08-31 10:00", "Goa", "2024/08_August/31/Goa"), at("2024-09-01 10:00", "Goa", "2024/09_September/01/Goa"),
		{"2024-09-01 20:00", "Indore", true, "2024/09_September/01/Indore"},
	})
}

// Being home is what a phone that was away says: one that stays at home neither
// ends somebody else's trip nor gives it its photos.
func TestATripIsNotEndedByAPhoneAtHome(t *testing.T) {
	const trip, home = "2023/12_December/Goa", "2023/12_December/Indore"
	travels := []shot{
		{"2023-12-27 09:00", "Indore", true, home},
		{"2023-12-28 10:00", "Dhule", false, trip},
		{"2023-12-30 10:00", "Goa", false, trip},
		{"2023-12-31 10:00", "Goa", false, trip},
		{"2024-01-01 10:00", "Goa", false, trip},
		{"2024-01-02 10:00", "Goa", false, trip},
		{"2024-01-02 20:00", "Indore", true, "2024/01_January/Indore"},
		{"2024-01-03 10:00", "Dhule", false, "2024/01_January/Dhule"}, // the next one
	}
	planPhones(t, "two phones", placeOnly(), map[string][]shot{
		"travels": travels,
		"stays": {
			{"2023-12-26 10:00", "Indore", true, home},
			{"2023-12-29 20:00", "Indore", true, home},
			{"2023-12-30 20:00", "", false, "2023/12_December/Unknown"},
			{"2023-12-31 20:00", "Indore", true, home},
			{"2024-01-05 20:00", "Indore", true, "2024/01_January/Indore"},
		},
		"before": {{"2023-12-28 20:00", "Indore", true, home}, {"2023-12-30 22:30", "", false, "2023/12_December/Unknown"}},
		"after":  {{"2023-12-30 22:30", "", false, "2023/12_December/Unknown"}, {"2024-01-01 20:00", "Indore", true, "2024/01_January/Indore"}},
		"camera": {{"2023-12-30 20:00", "", false, trip}},                                             // never says where it is
		"rarely": {{"2023-12-01 20:00", "Indore", true, home}, {"2023-12-30 21:00", "", false, trip}}, // nor lately
	})
	// one that leaves a day later doesn't end it, one that is back first does
	const goa, pune = "2023/12_December/Goa", "2023/12_December/Pune"
	first := func(goa string) []shot {
		return []shot{
			{"2023-12-27 10:00", "Goa", false, goa},
			{"2023-12-27 23:00", "Goa", false, goa},
			{"2023-12-29 10:00", "Pune", false, pune},
			{"2023-12-30 10:00", "Pune", false, pune},
		}
	}
	planPhones(t, "leaves a day later", placeOnly(), map[string][]shot{
		"first": first(pune), "later": {
			{"2023-12-28 10:00", "Indore", true, home},
			{"2023-12-28 22:00", "", false, pune}, // on the way
			{"2023-12-29 12:00", "Pune", false, pune},
		},
	})
	planPhones(t, "back first", placeOnly(), map[string][]shot{
		"first": first(goa), "back": {
			{"2023-12-27 12:00", "Goa", false, goa},
			{"2023-12-27 20:00", "", false, goa},
			{"2023-12-28 10:00", "Indore", true, home},
		},
	})
	planPhones(t, "with a day level", dateLocation(), map[string][]shot{
		"travels": {
			{"2024-08-01 09:00", "Indore", true, "2024/08_August/01"},
			{"2024-08-02 10:00", "Goa", false, "2024/08_August/02/Goa"},
			{"2024-08-04 10:00", "Goa", false, "2024/08_August/04_06/Goa"},
			{"2024-08-06 10:00", "Goa", false, "2024/08_August/04_06/Goa"},
		},
		"stays": {{"2024-08-03 10:00", "Indore", true, "2024/08_August/03"}}, // a day is in one date folder
	})
	const dec = "2023/12_December/Goa"
	planShots(t, "home for a night within a stay", placeOnly(), []shot{
		{"2023-12-30 10:00", "Goa", false, dec},
		{"2023-12-31 10:00", "Goa", false, dec},
		{"2023-12-31 20:00", "Indore", true, home},
		{"2024-01-01 09:00", "Dhule", false, dec},
		{"2024-01-01 10:00", "Goa", false, dec},
		{"2024-01-02 10:00", "Goa", false, dec},
	})
}

// Near somebody else's photo, one without a place is at that place only when its own
// phone could have been, and never ends a trip.
func TestAGuessedPlaceIsWhereItsOwnPhoneWas(t *testing.T) {
	const trip, home, unknown = "2023/12_December/Goa", "2023/12_December/Indore", "2023/12_December/Unknown"
	planPhones(t, "beside a phone at home", placeOnly(), map[string][]shot{
		"travels": {
			{"2023-12-10 10:00", "Goa", false, trip},
			{"2023-12-11 09:00", "Pune", false, trip},
			{"2023-12-11 14:00", "", false, trip},
			{"2023-12-12 10:00", "Goa", false, trip},
			{"2023-12-13 10:00", "Goa", false, trip},
		},
		"stays": {
			{"2023-12-09 10:00", "Indore", true, home},
			{"2023-12-11 14:20", "Indore", true, home},
			{"2023-12-12 10:10", "", false, unknown}, // beside one of the trip
		},
	})
	// not when its phone leaves only later, or was away weeks before and after
	planPhones(t, "at home beside a phone at home", placeOnly(), map[string][]shot{
		"leaves": {{"2023-12-11 10:00", "Indore", true, home}, {"2023-12-11 14:00", "", false, home}, {"2023-12-12 10:00", "Goa", false, trip}},
		"seldom": {
			{"2023-11-20 10:00", "Pune", false, "2023/11_November/Pune"},
			{"2023-12-11 14:10", "", false, home},
			{"2024-01-20 10:00", "Pune", false, "2024/01_January/Pune"},
		},
		"returns": {{"2023-12-10 10:00", "Goa", false, trip}, {"2023-12-11 14:05", "", false, home}, {"2023-12-11 20:00", "Indore", true, home}},
		"stays":   {{"2023-12-11 14:20", "Indore", true, home}},
	})
	// back with no photo of its own that says so: at home, and the other one's trip goes on
	planPhones(t, "back beside a phone at home", placeOnly(), map[string][]shot{
		"travels": {{"2023-12-10 10:00", "Pune", false, trip}, {"2023-12-12 10:00", "Goa", false, trip}, {"2023-12-13 10:00", "Goa", false, trip}},
		"back":    {{"2023-12-10 11:00", "Pune", false, trip}, {"2023-12-11 14:00", "", false, home}},
		"stays":   {{"2023-12-11 14:20", "Indore", true, home}},
	})
}

// A trip is in the month of its first photo: an evening at home just before it is one
// event with it, but not of the trip.
func TestATripBeginsWithItsOwnFirstPhoto(t *testing.T) {
	const trip = "2024/01_January/Goa"
	planShots(t, "after an evening at home", placeOnly(), []shot{
		{"2023-12-31 22:00", "Indore", true, "2023/12_December"},
		{"2024-01-01 08:00", "Goa", false, trip},
		{"2024-01-02 10:00", "Goa", false, trip},
		{"2024-01-03 10:00", "Goa", false, trip},
	})
}

// The date of a file sent or saved later says nothing of where anybody was then.
func TestAFileDateEndsNoTripAndLendsNoPlace(t *testing.T) {
	const trip = "2024/05_May/Goa"
	planPhones(t, "a file from home", placeOnly(), map[string][]shot{
		"phone": {
			{"2024-05-31 10:00", "Dhule", false, trip},
			{"saved 2024-06-01 12:00", "Indore", true, "2024/06_June/Indore"},
			{"2024-06-01 18:00", "Goa", false, trip},
			{"2024-06-02 10:00", "Goa", false, trip},
			{"saved 2024-06-01 09:00", "Dhule", false, trip},
			{"saved 2024-06-02 08:00", "Dhule", false, trip}, // days of Dhule only by these
			{"saved 2024-06-02 09:00", "Pune", false, trip},
			{"saved 2024-06-04 09:00", "Pune", false, "2024/06_June/Pune"},
		},
		"camera": {{"2024-06-01 12:20", "", false, trip}},
	})
}

// Photos of a trip added after a part of it was copied go to the folder that is
// there, renamed or not, and the copied ones stay; a plan made again is the same.
func TestATripJoinsItsCopiedPart(t *testing.T) {
	const home, on = "2023:12:27 09:00:00", "2023:12:27 14:00:00"
	indore, delhi, panji := [2]float64{22.7196, 75.8577}, delhi, panji
	for _, renamed := range []string{"", "Holiday"} {
		h := newHarness(t)
		add := func(name, at string, gps [2]float64) int64 {
			return h.addFile(t, "phone/"+name, "IMAGE", metaWith(at, gps[0], gps[1], 3024, 4032))
		}
		add("home.JPG", home, indore)
		add("way.JPG", on, delhi)
		gone := add("one.JPG", "2023:12:29 10:00:00", panji)
		add("two.JPG", "2023:12:30 10:00:00", panji)
		cfg := placeOnly()
		addHomeAnchor(&cfg, "Indore", indore[0], indore[1])
		geo := installtest.Resolver(t)
		h.build(t, cfg, geo)
		folder := "Panjim-India"
		if renamed != "" {
			tree, err := BuildTree(context.Background(), h.d)
			if err != nil {
				t.Fatal(err)
			}
			node := folderIDs(t, h.d)["2023/12_December/"+folder]
			if tree, _, err = applyEdit(tree, Edit{Op: OpRename, Node: node, To: renamed}); err != nil {
				t.Fatal(err)
			}
			if err := Confirm(context.Background(), h.d, tree); err != nil {
				t.Fatal(err)
			}
			folder = renamed
		}
		// a photo deleted from its card isn't copied, and stays planned
		h.copyIn(t, "hash-1", "hash-2", "hash-4")
		// two more days on the way: the other place would be the main one now
		late := []int64{add("late1.JPG", "2023:12:28 10:00:00", delhi), add("late2.JPG", "2024:01:01 10:00:00", delhi), add("late3.JPG", "2023:12:31 10:00:00", [2]float64{18.51957, 73.85535})}
		back := add("back.JPG", "2024:01:02 10:00:00", indore)
		first := h.build(t, cfg, geo)
		for id, row := range h.build(t, cfg, geo) {
			if row.TargetPath != first[id].TargetPath {
				t.Errorf("planned again: %s, was %s", row.TargetPath, first[id].TargetPath)
			}
			dir := path.Dir(row.TargetPath)
			if want := "2023/12_December/" + folder; (slices.Contains(late, id) || id == gone) && dir != want {
				t.Errorf("a photo not copied yet goes to %s, want %s", dir, want)
			}
			if id == back && !strings.HasPrefix(dir, "2024/01_January") {
				t.Errorf("home again goes to %s", dir)
			}
		}
		tree, err := BuildTree(context.Background(), h.d)
		if err != nil {
			t.Fatal(err)
		}
		file := Constraint{Year: []int{2024}, Month: []int{1}, Date: []int{1}, Location: []string{"New Delhi"}}
		if node := FindNode(tree, folderIDs(t, h.d)["2023/12_December/"+folder]); node == nil || !node.Bounds.Matches(file) {
			t.Errorf("the folder doesn't say it holds the late photo of the stop: %+v", node)
		}
		if row := first[2]; !row.Placed || path.Dir(row.TargetPath) != "2023/12_December/"+folder {
			t.Errorf("the copied photo is recorded at %s", row.TargetPath)
		}
	}
}

// Of a trip whose places were copied into folders of their own, a late photo goes
// to its own place's, one from elsewhere to the one with the most photos.
func TestATripCopiedInPartsKeepsItsFolders(t *testing.T) {
	h := newHarness(t)
	add := func(name, at string, gps [2]float64) int64 {
		return h.addFile(t, "phone/"+name, "IMAGE", metaWith(at, gps[0], gps[1], 3024, 4032))
	}
	pune := [2]float64{18.51957, 73.85535}
	cfg := placeOnly()
	addHomeAnchor(&cfg, "Indore", 22.7196, 75.8577)
	cfg.MergeSameLocationDays = false
	geo := installtest.Resolver(t)
	add("way.JPG", "2023:12:27 14:00:00", delhi)
	add("one.JPG", "2023:12:28 10:00:00", panji)
	add("two.JPG", "2023:12:29 10:00:00", panji)
	h.build(t, cfg, geo)
	h.copyIn(t)
	cfg.MergeSameLocationDays = true
	want := map[int64]string{
		add("late1.JPG", "2023:12:30 10:00:00", delhi): "2023/12_December/New-Delhi",
		add("late2.JPG", "2023:12:30 14:00:00", pune):  "2023/12_December/Panjim-India",
	}
	for id, row := range h.build(t, cfg, geo) {
		if w, late := want[id]; late && path.Dir(row.TargetPath) != w {
			t.Errorf("a late photo goes to %s, want %s", path.Dir(row.TargetPath), w)
		}
	}
}

// What is copied already decides where the rest of a trip goes: into the folder of
// its place, but never one that says no place, of another camera, or of another trip.
func TestWhatIsFoundLaterOfATrip(t *testing.T) {
	type photo struct {
		name, at string
		gps      [2]float64
	}
	var none [2]float64
	indore := [2]float64{22.7196, 75.8577}
	const dec = "2023/12_December/"
	for name, tc := range map[string]struct {
		rules        []string
		copied, late []photo
		rename       string // the folder renamed Holiday before the copy
		want         map[string]string
	}{
		"beside Unknown": {
			rules:  []string{RuleLocation},
			copied: []photo{{"one.JPG", "2023:12:10 09:00:00", panji}, {"CANON1.JPG", "2023:12:10 12:00:00", none}, {"CANON2.JPG", "2023:12:10 12:10:00", none}},
			late:   []photo{{"two.JPG", "2023:12:10 12:05:00", panji}, {"three.JPG", "2023:12:11 10:00:00", panji}},
			want:   map[string]string{"CANON1.JPG": dec + "Unknown", "two.JPG": dec + "Panjim-India", "three.JPG": dec + "Panjim-India"},
		},
		"after the card of a camera without GPS": {
			rules:  []string{RuleLocation},
			copied: []photo{{"CANON1.JPG", "2023:12:10 12:00:00", none}, {"CANON2.JPG", "2023:12:11 12:00:00", none}},
			late:   []photo{{"one.JPG", "2023:12:10 12:05:00", panji}, {"two.JPG", "2023:12:11 11:30:00", panji}, {"three.JPG", "2023:12:12 10:00:00", panji}},
			want:   map[string]string{"one.JPG": dec + "Panjim-India", "two.JPG": dec + "Panjim-India", "three.JPG": dec + "Panjim-India"},
		},
		"an edit file saved later": {
			rules:  []string{RuleDate, RuleLocation},
			copied: []photo{{"one.JPG", "2023:12:10 09:00:00", panji}},
			rename: dec + "10/Panjim-India",
			late:   []photo{{"IMG_7.JPG", "2023:12:10 12:00:00", delhi}, {"IMG_7.AAE", "", none}},
			want:   map[string]string{"IMG_7.JPG": dec + "10/Holiday", "IMG_7.AAE": dec + "10/Holiday"},
		},
		"the day of leaving, with a folder of its own": {
			rules:  []string{RuleDate, RuleLocation},
			copied: []photo{{"home.JPG", "2023:12:10 07:00:00", indore}, {"one.JPG", "2023:12:10 09:00:00", panji}, {"two.JPG", "2023:12:11 09:00:00", panji}, {"three.JPG", "2023:12:12 09:00:00", panji}},
			rename: dec + "10/Panjim-India",
			late:   []photo{{"late.JPG", "2023:12:10 12:00:00", panji}},
			want:   map[string]string{"late.JPG": dec + "10/Holiday"},
		},
		"a day inside the range": {
			rules:  []string{RuleDate, RuleLocation},
			copied: []photo{{"one.JPG", "2023:12:03 09:00:00", panji}, {"two.JPG", "2023:12:05 09:00:00", panji}},
			late:   []photo{{"late.JPG", "2023:12:04 12:00:00", panji}, {"stop.JPG", "2023:12:04 15:00:00", delhi}, {"after.JPG", "2023:12:07 15:00:00", panji}},
			want:   map[string]string{"one.JPG": dec + "03_05/Panjim-India", "late.JPG": dec + "03_05/Panjim-India", "stop.JPG": dec + "03_05/Panjim-India", "after.JPG": dec + "07/Panjim-India"},
		},
		"a day inside the range, after the year's end": {
			rules:  []string{RuleDate, RuleLocation},
			copied: []photo{{"one.JPG", "2023:12:31 09:00:00", panji}, {"two.JPG", "2024:01:02 09:00:00", panji}},
			late:   []photo{{"late.JPG", "2024:01:01 12:00:00", panji}},
			want:   map[string]string{"late.JPG": dec + "Dec_31-Jan_02/Panjim-India"},
		},
		"of another camera": {
			rules:  []string{RuleDevice, RuleLocation},
			copied: []photo{{"one.JPG", "2023:12:10 09:00:00", panji}, {"CANON0.JPG", "2023:12:01 09:00:00", indore}},
			late:   []photo{{"two.JPG", "2023:12:10 12:00:00", delhi}, {"CANON1.JPG", "2023:12:10 13:00:00", delhi}},
			want:   map[string]string{"two.JPG": dec + "Apple-iPhone-15-Pro/Panjim-India", "CANON1.JPG": dec + "Canon/Panjim-India"},
		},
		"another trip there": {
			rules:  []string{RuleLocation},
			copied: []photo{{"one.JPG", "2023:12:03 09:00:00", panji}, {"home.JPG", "2023:12:05 09:00:00", indore}},
			rename: dec + "Panjim-India",
			late:   []photo{{"two.JPG", "2023:12:04 09:00:00", panji}, {"again.JPG", "2023:12:20 09:00:00", panji}, {"again2.JPG", "2023:12:21 09:00:00", panji}, {"stop.JPG", "2023:12:21 12:00:00", delhi}},
			want:   map[string]string{"two.JPG": dec + "Holiday", "again.JPG": dec + "Panjim-India", "stop.JPG": dec + "Panjim-India"},
		},
	} {
		h := newHarness(t)
		ids := map[string]int64{}
		add := func(photos []photo) {
			for _, p := range photos {
				media, meta := "IMAGE", metaWith(p.at, p.gps[0], p.gps[1], 3024, 4032)
				if strings.HasPrefix(p.name, "CANON") {
					meta.Make, meta.Model = "", "Canon"
				}
				if strings.HasSuffix(p.name, ".AAE") {
					media, meta = "SIDECAR", classifier.CommonMetadata{}
				}
				ids[p.name] = h.addFile(t, "phone/"+p.name, media, meta)
			}
		}
		cfg := DefaultConfig()
		cfg.Rules = tc.rules
		addHomeAnchor(&cfg, "Indore", indore[0], indore[1])
		geo := installtest.Resolver(t)
		add(tc.copied)
		h.build(t, cfg, geo)
		if tc.rename != "" {
			tree, err := BuildTree(context.Background(), h.d)
			if err != nil {
				t.Fatal(err)
			}
			if tree, _, err = applyEdit(tree, Edit{Op: OpRename, Node: folderIDs(t, h.d)[tc.rename], To: "Holiday"}); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if err := Confirm(context.Background(), h.d, tree); err != nil {
				t.Fatal(err)
			}
		}
		h.copyIn(t)
		add(tc.late)
		h.build(t, cfg, geo)
		got := h.build(t, cfg, geo)
		for file, want := range tc.want {
			if dir := path.Dir(got[ids[file]].TargetPath); dir != want {
				t.Errorf("%s: %s goes to %s, want %s", name, file, dir, want)
			}
		}
	}
}

// The main place of a trip stays the one its copied part is named after, for the
// folders of its other days too.
func TestATripKeepsTheNameItWasCopiedUnder(t *testing.T) {
	h := newHarness(t)
	add := func(name, at string, gps [2]float64) int64 {
		return h.addFile(t, "phone/"+name, "IMAGE", metaWith(at, gps[0], gps[1], 3024, 4032))
	}
	cfg := dateLocation()
	addHomeAnchor(&cfg, "Indore", 22.7196, 75.8577)
	geo := installtest.Resolver(t)
	add("one.JPG", "2023:12:10 10:00:00", panji)
	h.build(t, cfg, geo)
	h.copyIn(t)
	add("late1.JPG", "2023:12:11 10:00:00", delhi)
	late := add("late2.JPG", "2023:12:12 10:00:00", delhi)
	if got := h.build(t, cfg, geo)[late].TargetPath; path.Base(path.Dir(got)) != "Panjim-India" {
		t.Errorf("a later day of the trip goes to %s", got)
	}
}

// A trip's folder says what it holds: its main place, and each stop on its days
// only, so a later visit to a stop is not taken for the trip.
func TestATripsFolderHoldsItsStopsOnTheirDays(t *testing.T) {
	h := newHarness(t)
	indore := [2]float64{22.7196, 75.8577}
	for name, at := range map[string]struct {
		at  string
		gps [2]float64
	}{
		"home.JPG": {"2024:03:01 09:00:00", indore}, "way.JPG": {"2024:03:01 14:00:00", delhi}, "early.JPG": {"2024:03:01 13:40:00", panji},
		"one.JPG": {"2024:03:02 10:00:00", panji}, "two.JPG": {"2024:03:03 10:00:00", panji}, "back.JPG": {"2024:03:04 10:00:00", indore},
	} {
		// its RAW doesn't say where
		h.addFile(t, "phone/"+strings.Replace(name, "JPG", "DNG", 1), "RAW", metaWith(at.at, 0, 0, 3024, 4032))
		h.addFile(t, "phone/"+name, "IMAGE", metaWith(at.at, at.gps[0], at.gps[1], 3024, 4032))
	}
	cfg := placeOnly()
	addHomeAnchor(&cfg, "Indore", indore[0], indore[1])
	geo := installtest.Resolver(t)
	h.build(t, cfg, geo)
	tree, err := BuildTree(context.Background(), h.d)
	if err != nil {
		t.Fatal(err)
	}
	trip := FindNode(tree, folderIDs(t, h.d)["2024/03_March/Panjim-India"])
	if trip == nil || trip.FileCount != 8 {
		t.Fatalf("no folder with the trip: %+v", tree)
	}
	if trip.Lat == nil || *trip.Lat != panji[0] {
		t.Errorf("the folder's place is %v, want the main one's", trip.Lat)
	}
	for day, want := range map[int]bool{1: true, 20: false} {
		file := Constraint{Year: []int{2024}, Month: []int{3}, Date: []int{day}, Location: []string{"New Delhi"}}
		if got := trip.Bounds.Matches(file); got != want {
			t.Errorf("a photo of the stop on day %d matches: %v, want %v (%+v)", day, got, want, trip.Bounds)
		}
	}
	h.copyIn(t)
	again := h.addFile(t, "phone/again.JPG", "IMAGE", metaWith("2024:03:20 10:00:00", delhi[0], delhi[1], 3024, 4032))
	if got := h.build(t, cfg, geo)[again].TargetPath; path.Dir(got) != "2024/03_March/New-Delhi" {
		t.Errorf("the stop visited again goes to %s", got)
	}
}

// A folder routed to by its day says which stop it holds too.
func TestARoutedPhotoOfAStopIsInItsFoldersBounds(t *testing.T) {
	h := newHarness(t)
	add := func(name, at string, gps [2]float64) {
		h.addFile(t, "phone/"+name, "IMAGE", metaWith(at, gps[0], gps[1], 3024, 4032))
	}
	cfg := dateLocation()
	addHomeAnchor(&cfg, "Indore", 22.7196, 75.8577)
	geo := installtest.Resolver(t)
	add("home.JPG", "2023:12:10 08:00:00", [2]float64{22.7196, 75.8577}) // so the 10th is a folder of its own
	add("one.JPG", "2023:12:10 10:00:00", panji)
	add("two.JPG", "2023:12:10 11:00:00", panji)
	add("three.JPG", "2023:12:11 10:00:00", panji)
	h.build(t, cfg, geo)
	h.copyIn(t)
	add("stop.JPG", "2023:12:11 12:00:00", delhi)
	h.build(t, cfg, geo)
	tree, err := BuildTree(context.Background(), h.d)
	if err != nil {
		t.Fatal(err)
	}
	file := Constraint{Year: []int{2023}, Month: []int{12}, Date: []int{11}, Location: []string{"New Delhi"}}
	if node := FindNode(tree, folderIDs(t, h.d)["2023/12_December/11/Panjim-India"]); node == nil || !node.Bounds.Matches(file) {
		t.Errorf("the folder doesn't say it holds the photo of the stop: %+v", node)
	}
}
