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
