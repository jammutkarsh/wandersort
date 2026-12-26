package vfs

import (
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
