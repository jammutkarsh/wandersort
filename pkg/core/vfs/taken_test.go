package vfs

import (
	"fmt"
	"path"
	"testing"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
)

// A video's CreateDate is UTC by the standard and local time from some cameras:
// it is moved only when the file's name or its last write shows by how much.
func TestCaptureTimeOfAVideoDatedInUTC(t *testing.T) {
	const utc = "2024:06:03 22:00:00"
	written := func(at string) (string, int64) { // on a computer at +05:30
		u, err := time.Parse(time.DateTime, at)
		if err != nil {
			t.Fatal(err)
		}
		return u.Add(5*time.Hour + 30*time.Minute).Format("2006-01-02T15:04:05.000000000"), u.UnixNano()
	}
	atOnce, atOnceNs := written("2024-06-03 22:03:00")
	later, laterNs := written("2024-06-05 09:00:00")
	hours, hoursNs := written("2024-06-04 03:33:00")
	str := func(s string) *string { return &s }
	for name, tc := range map[string]struct {
		dates Dates
		want  string
	}{
		"the name has the local time":                   {Dates{Name: "VID_20240604_033000.mp4"}, "2024-06-04 03:30:00"},
		"the name has the start, the date the end":      {Dates{Name: "20240604_032630.mp4"}, "2024-06-04 03:26:30"},
		"the name's zone before the computer's":         {Dates{Name: "20240604_020000.mp4", Modified: atOnce, ModifiedNs: atOnceNs}, "2024-06-04 02:00:00"},
		"the name's time is no zone's":                  {Dates{Name: "20240604_034500.mp4"}, "2024-06-03 22:00:00"},
		"the name's time is another day's":              {Dates{Name: "20240611_033000.mp4"}, "2024-06-03 22:00:00"},
		"written as it was shot":                        {Dates{Name: "C0001.MP4", Modified: atOnce, ModifiedNs: atOnceNs}, "2024-06-04 03:30:00"},
		"a name in UTC, written as it was shot":         {Dates{Name: "PXL_20240603_215950.mp4", Modified: atOnce, ModifiedNs: atOnceNs}, "2024-06-04 03:30:00"},
		"the name agrees, written as it was shot":       {Dates{Name: "VID_20240603_215955.mp4", Modified: atOnce, ModifiedNs: atOnceNs}, "2024-06-03 22:00:00"},
		"the name agrees, written hours later":          {Dates{Name: "20240603_220000.mp4", Modified: hours, ModifiedNs: hoursNs}, "2024-06-03 22:00:00"},
		"a name with PM that agrees":                    {Dates{Name: "Video 2024-06-03 at 10.00.00 PM.mp4", Modified: atOnce, ModifiedNs: atOnceNs}, "2024-06-03 22:00:00"},
		"a name with PM, its space a narrow one":        {Dates{Name: "Video 2024-06-03 at 11.00.00\u202fPM.mp4"}, "2024-06-03 23:00:00"},
		"a name with AM":                                {Dates{Name: "Video 2024-06-04 at 3.30.00 AM.mp4"}, "2024-06-04 03:30:00"},
		"a number after a date is no time":              {Dates{Name: "2024-06-04 33000.mp4"}, "2024-06-03 22:00:00"},
		"a name with 12 AM":                             {Dates{Name: "Video 2024-06-04 at 12.30.00 AM.mp4"}, "2024-06-04 00:30:00"},
		"a name with 12 PM":                             {Dates{Name: "Video 2024-06-04 at 12.00.00 PM.mp4"}, "2024-06-04 12:00:00"},
		"written later":                                 {Dates{Name: "MVI_0001.MOV", Modified: later, ModifiedNs: laterNs}, "2024-06-03 22:00:00"},
		"written when, a release before did not record": {Dates{Name: "C0001.MP4", Modified: atOnce}, "2024-06-03 22:00:00"},
		"a date that says its zone":                     {Dates{Name: "VID_20240604_033000.mp4", Creation: str("2024:06:04 00:00:00+02:00")}, "2024-06-04 00:00:00"},
		"a photo's CreateDate is local":                 {Dates{Name: "20240604_033000.jpg", Media: classifier.MediaTypeImage}, "2024-06-03 22:00:00"},
	} {
		tc.dates.Create = str(utc)
		if tc.dates.Media == "" {
			tc.dates.Media = classifier.MediaTypeVideo
		}
		if got := tc.dates.CaptureTime().Format(time.DateTime); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
}

// A video dated in UTC, by when it was written, has the time zone the files shot
// near it show, on a computer of another zone too. When they show two it keeps its
// date: which of them is right nothing says.
func TestAVideoInUTCHasTheZoneOfWhatWasShotNearIt(t *testing.T) {
	// a file written at, on a computer at +05:30; a photo's local time is zone from
	// it, or, on a card that keeps local times, from what the computer makes of them
	type file struct {
		name, at string // UTC, on a day of June 2024
		zone     time.Duration
		says     string // the zone CreationDate states
		lon      float64
	}
	const london, seattle, dubai, delhi = -0.12, -122.3, 55.3, 77.2
	for name, tc := range map[string]struct {
		video string // when it was shot, UTC
		lon   float64
		near  []file
		want  string // the day it is sorted into
	}{
		"nothing near":                      {"10 22:00", 0, nil, "11"},
		"a photo shot at +0":                {"10 22:00", 0, []file{{"a.JPG", "10 20:00", 0, "", london}}, "10"},
		"a photo shot at -8":                {"10 04:00", 0, []file{{"a.JPG", "10 08:00", -8 * time.Hour, "", seattle}}, "09"},
		"a video that states +4":            {"10 19:00", 0, []file{{"a.MOV", "10 12:00", 0, "+04:00", 0}}, "10"},
		"another day's photo":               {"10 22:00", 0, []file{{"a.JPG", "10 09:00", 0, "", london}, {"b.JPG", "11 11:00", 0, "", london}}, "11"},
		"a camera's clock left at home":     {"10 23:30", 0, []file{{"a.MOV", "10 23:20", 0, "+00:00", 0}, {"b.JPG", "10 23:28", time.Hour, "", london}}, "10"},
		"a card that keeps local times":     {"10 23:30", 0, []file{{"a.MOV", "10 20:00", 0, "+00:00", 0}, {"b.JPG", "10 22:28", time.Hour, "", london}}, "10"},
		"somebody at home":                  {"10 23:30", 0, []file{{"a.MOV", "10 23:00", 0, "+00:00", 0}, {"b.MOV", "10 23:29", 0, "+05:30", 0}}, "10"},
		"the flight there":                  {"10 23:30", 0, []file{{"a.MOV", "10 14:00", 0, "+05:30", 0}, {"b.MOV", "10 23:00", 0, "+00:00", 0}}, "10"},
		"the flight home":                   {"10 23:30", 0, []file{{"a.MOV", "10 20:30", 0, "+00:00", 0}, {"b.MOV", "11 02:00", 0, "+05:30", 0}}, "10"},
		"a camera's clock in another zone":  {"10 04:00", 0, []file{{"a.JPG", "10 04:10", -8 * time.Hour, "", delhi}}, "10"},
		"a photo that doesn't say where":    {"10 22:00", 0, []file{{"a.JPG", "10 20:00", 0, "", 0}}, "11"},
		"a photo written later":             {"10 22:00", 0, []file{{"a.JPG", "10 20:00", -7 * time.Minute, "", london}}, "11"},
		"shot far from the computer's zone": {"10 22:00", london, nil, "10"},
		"not the zone of where it was shot": {"10 00:30", london, []file{{"a.JPG", "10 00:00", 5*time.Hour + 30*time.Minute, "", delhi}, {"b.JPG", "09 14:00", -time.Hour, "", london}}, "09"},
		"where it was shot is a zone near":  {"10 19:00", dubai, []file{{"a.MOV", "10 12:00", 0, "+04:00", 0}}, "10"},
	} {
		h := newHarness(t)
		add := func(f file, media string, meta classifier.CommonMetadata) int64 {
			at, err := time.Parse("2006-01-02 15:04", "2024-06-"+f.at)
			if err != nil {
				t.Fatal(err)
			}
			if media == classifier.MediaTypeImage {
				meta.DateTimeOriginal = at.Add(f.zone).Format("2006:01:02 15:04:05")
			} else {
				meta.CreateDate = at.Format("2006:01:02 15:04:05")
			}
			if f.says != "" {
				zone, err := time.Parse("-07:00", f.says)
				if err != nil {
					t.Fatal(err)
				}
				meta.CreationDate = at.In(zone.Location()).Format("2006:01:02 15:04:05-07:00")
			}
			if f.lon != 0 {
				meta.GPSLatitude, meta.GPSLongitude = "40", fmt.Sprint(f.lon)
			}
			id := h.addFile(t, "phone/"+f.name, media, meta)
			if _, err := h.d.SQL.Exec(`UPDATE file_registry SET file_modified_at = ?, file_mtime_ns = ? WHERE id = ?`,
				at.Add(5*time.Hour+30*time.Minute).Format("2006-01-02T15:04:05.000000000"), at.UnixNano(), id); err != nil {
				t.Fatal(err)
			}
			return id
		}
		video := add(file{name: "C0001.MP4", at: tc.video, lon: tc.lon}, classifier.MediaTypeVideo, classifier.CommonMetadata{})
		for _, f := range tc.near {
			media := classifier.MediaTypeImage
			if f.says != "" {
				media = classifier.MediaTypeVideo
			}
			add(f, media, classifier.CommonMetadata{})
		}
		cfg := DefaultConfig()
		cfg.Rules, cfg.MergeSameLocationDays = []string{RuleDate}, false
		if got := h.build(t, cfg, nil)[video].TargetPath; path.Dir(got) != "2024/06_June/"+tc.want {
			t.Errorf("%s: the video goes to %s, want day %s", name, got, tc.want)
		}
	}
}
