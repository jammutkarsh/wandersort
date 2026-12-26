package vfs

import (
	"regexp"
	"strings"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
)

// Dates is what a file's capture time is worked out from.
type Dates struct {
	Original    *string `db:"exif_date_time_original"`
	Creation    *string `db:"exif_creation_date"` // iOS video; carries an offset
	Create      *string `db:"exif_create_date"`
	MediaCreate *string `db:"exif_media_create_date"`

	Name       string `db:"-"`
	Media      string `db:"-"` // a classifier media type
	Modified   string `db:"-"` // wall clock, as db.FormatTime writes it
	ModifiedNs int64  `db:"-"` // the same as Unix nanoseconds; 0 from a release that didn't record them
}

// CaptureTime is when the file was shot, as wall-clock time, by the one rule
// for the plan and for whoever shows files: the EXIF dates, else the stored file
// date; zero when it has none.
func (d Dates) CaptureTime() time.Time {
	if t := firstTime(deref(d.Original), stripOffset(deref(d.Creation))); !t.IsZero() {
		return t
	}
	t := firstTime(deref(d.Create), deref(d.MediaCreate))
	switch {
	case t.IsZero():
		return firstTime(d.Modified)
	case d.Media == classifier.MediaTypeVideo:
		return d.local(t)
	}
	return t
}

func (m *masterFile) captureTime() time.Time {
	return Dates{
		Original: m.DBDateTaken, Creation: m.DBCreationDate, Create: m.DBCreateDate, MediaCreate: m.DBMediaCreateDate,
		Name: m.FileName, Media: m.MediaType, Modified: m.ModifiedAt, ModifiedNs: m.ModifiedNs,
	}.CaptureTime()
}

// nameTime is a time of day in a file name: VID_20240604_033000.mp4, or
// "Video 2024-06-04 at 3.30.00 AM.mp4".
var nameTime = regexp.MustCompile(`(20\d\d)[-_.]?([01]\d)[-_.]?([0-3]\d)[-_ T]?(?:at )?([0-2]\d|\b\d)[-_.:]?([0-5]\d)[-_.:]?([0-5]\d)(?:[\s\p{Zs}]?([AaPp])[Mm]\b)?`)

// timeInName is the time name has; false when it has none.
func timeInName(name string) (time.Time, bool) {
	m := nameTime.FindStringSubmatch(name)
	if m == nil {
		return time.Time{}, false
	}
	at, err := time.Parse("2006 01 02 15 04 05", strings.Join(m[1:7], " "))
	switch strings.ToUpper(m[7]) {
	case "A":
		if at.Hour() == 12 {
			at = at.Add(-12 * time.Hour)
		}
	case "P":
		if at.Hour() < 12 {
			at = at.Add(12 * time.Hour)
		}
	}
	return at, err == nil
}

// local is created, a video's QuickTime date, as local time. That date is UTC by
// the standard, and local time from some cameras, so it moves only on evidence:
// not when the time in the file's name is the same, to that time when it is the
// same moment in another time zone, or
// else by the computer's own offset when the file was written at that moment.
//
// The name's zone is a half hour's, or a name with another moment's time would
// often pass: Nepal's 5:45 goes by when the file was written.
func (d Dates) local(created time.Time) time.Time {
	if named, ok := timeInName(d.Name); ok {
		// a phone names a video as it starts and dates it as it ends
		ahead := named.Sub(created)
		zone := (ahead + 2*time.Minute).Round(30 * time.Minute)
		off := ahead - zone
		switch {
		case ahead.Abs() <= 5*time.Minute && !strings.HasPrefix(d.Name, "PXL_"): // a Pixel's names are in UTC
			return created
		case zone != 0 && zone >= -12*time.Hour && zone <= 14*time.Hour && off >= -5*time.Minute && off <= time.Minute:
			return named
		}
	}
	written := time.Unix(0, d.ModifiedNs).UTC()
	if since := written.Sub(created); since < -time.Minute || since > 10*time.Minute {
		return created
	}
	return created.Add(firstTime(d.Modified).Sub(written).Round(15 * time.Minute))
}
