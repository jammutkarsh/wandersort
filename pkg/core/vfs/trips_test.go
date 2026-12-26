package vfs

import (
	"fmt"
	"testing"
	"time"
)

// shot is a made-up file: when, and where if it says.
type shot struct {
	at, place string // "2024-01-01 10:00"; the place "" = no GPS
	home      bool
	want      string // its folder
}

// planShots plans shots, all of one phone, and checks each one's folder.
func planShots(t *testing.T, name string, cfg Config, shots []shot) {
	t.Helper()
	files := make([]masterFile, len(shots))
	want := map[string]string{}
	for i, s := range shots {
		at, err := time.Parse("2006-01-02 15:04", s.at)
		if err != nil {
			t.Fatal(err)
		}
		files[i] = masterFile{
			FileDir: "/src", FileName: fmt.Sprintf("%03d.jpg", i), FileHash: fmt.Sprint(i), MediaType: "IMAGE",
			DBDateTaken: new(at.Format("2006:01:02 15:04:05")), location: s.place, atSavedPlace: s.home,
		}
		want[files[i].FileName] = s.want
	}
	for _, m := range runPlan(t, files, cfg) {
		if got := m.targetPath; got != want[m.FileName]+"/"+m.FileName {
			t.Errorf("%s: the photo of %s (%s) goes to %s, want %s", name, m.takenAt.Format("2006-01-02 15:04"), m.location, got, want[m.FileName])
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
			{"2023-12-30 10:00", "Goa", false, dec}, {"2023-12-31 10:00", "Goa", false, dec},
			{"2024-01-01 22:00", "Goa", false, third}, {"2024-01-02 23:00", "Goa", false, fourth},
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
		{"2024-07-10 09:00", "Indore", true, "2024/07_July"},
		{"2024-07-10 09:30", "", false, "2024/07_July"}, // home, as if it said so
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
