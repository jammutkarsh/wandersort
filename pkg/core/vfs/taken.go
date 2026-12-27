package vfs

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
)

// Dates is what a file's capture time is worked out from.
type Dates struct {
	Original    *string  `db:"exif_date_time_original"`
	Creation    *string  `db:"exif_creation_date"` // iOS video; carries an offset
	Create      *string  `db:"exif_create_date"`
	MediaCreate *string  `db:"exif_media_create_date"`
	Longitude   *float64 `db:"exif_gps_longitude"`

	Name       string `db:"-"`
	Media      string `db:"-"` // a classifier media type
	Modified   string `db:"-"` // wall clock, as db.FormatTime writes it
	ModifiedNs int64  `db:"-"` // the same as Unix nanoseconds; 0 from a release that didn't record them

	// zone is the offset from UTC where it was shot, by files shot near it in
	// time, for a video that needs it: readZones sets it. nil: none tells; 0 also
	// when they disagree.
	zone *time.Duration
}

// CaptureTime is when the file was shot, as wall-clock time, by the one rule
// for the plan and for whoever shows files: the EXIF dates, else the stored file
// date; zero when it has none. Call readZones first.
func (d Dates) CaptureTime() time.Time {
	if t := firstTime(deref(d.Original), stripOffset(deref(d.Creation))); !t.IsZero() {
		return t
	}
	t := firstTime(deref(d.Create), deref(d.MediaCreate))
	switch {
	case t.IsZero():
		return firstTime(d.Modified)
	case d.Media != classifier.MediaTypeVideo:
		return t
	}
	at, inUTC := d.local(t)
	if !inUTC {
		return at
	}
	zone := d.zone
	if zone == nil { // the computer's, unless the video says it was far from it
		written := time.Unix(0, d.ModifiedNs).UTC()
		zone = new(firstTime(d.Modified).Sub(written).Round(15 * time.Minute))
	}
	if !zoneFits(*zone, d.Longitude) {
		return at
	}
	return at.Add(*zone)
}

func (m *masterFile) captureTime() time.Time { return m.dates().CaptureTime() }

func (m *masterFile) dates() Dates {
	return Dates{
		Original: m.DBDateTaken, Creation: m.DBCreationDate, Create: m.DBCreateDate, MediaCreate: m.DBMediaCreateDate,
		Name: m.FileName, Media: m.MediaType, Modified: m.ModifiedAt, ModifiedNs: m.ModifiedNs, Longitude: m.DBLon, zone: m.zone,
	}
}

// nameTime is a time of day in a file name: VID_20240604_033000.mp4, or
// "Video 2024-06-04 at 3.30.00 AM.mp4".
var nameTime = regexp.MustCompile(`(20\d\d)[-_.]?([01]\d)[-_.]?([0-3]\d)[-_ T]?(?:at )?(?:([0-2]\d)[-_.:]?|\b(\d)[-_.:])([0-5]\d)[-_.:]?([0-5]\d)(?:[\s\p{Zs}]?([AaPp])[Mm]\b)?`)

// timeInName is the time name has; false when it has none.
func timeInName(name string) (time.Time, bool) {
	m := nameTime.FindStringSubmatch(name)
	if m == nil {
		return time.Time{}, false
	}
	at, err := time.Parse("2006 01 02 15 04 05", strings.Join([]string{m[1], m[2], m[3], m[4] + m[5], m[6], m[7]}, " "))
	switch strings.ToUpper(m[8]) {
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
// same moment in another time zone. inUTC: the file was written at that moment,
// so created is UTC, of a zone still to find.
//
// The name's zone is a half hour's, or a name with another moment's time would
// often pass: Nepal's 5:45 goes by when the file was written.
func (d Dates) local(created time.Time) (at time.Time, inUTC bool) {
	if named, ok := timeInName(d.Name); ok {
		// a phone names a video as it starts and dates it as it ends
		ahead := named.Sub(created)
		zone := (ahead + 2*time.Minute).Round(30 * time.Minute)
		off := ahead - zone
		switch {
		case ahead.Abs() <= 5*time.Minute && !strings.HasPrefix(d.Name, "PXL_"): // a Pixel's names are in UTC
			return created, false
		case zone != 0 && zone >= -12*time.Hour && zone <= 14*time.Hour && off >= -5*time.Minute && off <= time.Minute:
			return named, false
		}
	}
	since := time.Unix(0, d.ModifiedNs).UTC().Sub(created)
	return created, since >= -time.Minute && since <= 10*time.Minute
}

// zoneFits reports whether the clocks at a longitude may be zone ahead of UTC:
// they are within three hours of the sun's. Without a longitude any may.
func zoneFits(zone time.Duration, longitude *float64) bool {
	if longitude == nil {
		return true
	}
	off := (zone - time.Duration(*longitude/15*float64(time.Hour))).Abs()
	return min(off, (24*time.Hour-off).Abs()) <= 3*time.Hour
}

// zoneWithin is how far in time a file may be from a video for its time zone to
// be the video's.
const zoneWithin = 12 * time.Hour

// zoneAt is the offset from UTC of a place and time a file was shot at.
type zoneAt struct {
	at   time.Time // UTC
	zone time.Duration
}

// readZones sets the zone of the videos among dates that are in UTC and don't
// say of which zone: the one shown by the files shot within zoneWithin of it, of
// all the library knows, but for any its own GPS is far from. When they show two
// its date stays. A video from an iPhone states its zone. A photo shows it by its
// local time against when it was written, if a clock there can have it: a camera's
// may be set to another place's.
func readZones(ctx context.Context, q sqlx.QueryerContext, dates []Dates) error {
	videos := map[int]time.Time{} // when each was shot, UTC
	var first, last time.Time
	for i, d := range dates {
		if d.Media != classifier.MediaTypeVideo || !firstTime(deref(d.Original), stripOffset(deref(d.Creation))).IsZero() {
			continue
		}
		created := firstTime(deref(d.Create), deref(d.MediaCreate))
		if created.IsZero() {
			continue
		}
		if _, inUTC := d.local(created); !inUTC {
			continue
		}
		videos[i] = created
		if first.IsZero() || created.Before(first) {
			first = created
		}
		if created.After(last) {
			last = created
		}
	}
	if len(videos) == 0 {
		return nil
	}
	var rows []struct {
		Dates
		WrittenNs int64 `db:"file_mtime_ns"`
	}
	if err := sqlx.SelectContext(ctx, q, &rows, `SELECT fr.file_mtime_ns, fm.exif_date_time_original, fm.exif_creation_date, fm.exif_gps_longitude
		FROM file_registry fr JOIN file_metadata fm ON fm.file_id = fr.id
		WHERE fm.exif_creation_date IS NOT NULL OR (fr.media_type IN (?, ?) AND fr.file_mtime_ns BETWEEN ? AND ?
			AND fm.exif_date_time_original IS NOT NULL AND fm.exif_gps_longitude IS NOT NULL)`,
		classifier.MediaTypeImage, classifier.MediaTypeRaw, first.Add(-zoneWithin).UnixNano(), last.Add(zoneWithin).UnixNano()); err != nil {
		return fmt.Errorf("read the time zones files show: %w", err)
	}
	var known []zoneAt
	for _, r := range rows {
		if stated, err := time.Parse("2006:01:02 15:04:05-07:00", deref(r.Creation)); err == nil {
			_, seconds := stated.Zone()
			known = append(known, zoneAt{stated.UTC(), time.Duration(seconds) * time.Second})
			continue
		}
		local, written := firstTime(deref(r.Original)), time.Unix(0, r.WrittenNs).UTC()
		if local.IsZero() || r.Longitude == nil {
			continue
		}
		ahead := local.Sub(written)
		if zone := ahead.Round(15 * time.Minute); (ahead-zone).Abs() <= 5*time.Second && zoneFits(zone, r.Longitude) {
			known = append(known, zoneAt{written, zone})
		}
	}
	slices.SortFunc(known, func(a, b zoneAt) int { return a.at.Compare(b.at) })
	for i, shot := range videos {
		from, _ := slices.BinarySearchFunc(known, shot.Add(-zoneWithin), func(k zoneAt, t time.Time) int { return k.at.Compare(t) })
		for _, k := range known[from:] {
			if k.at.Sub(shot) > zoneWithin {
				break
			}
			switch zone := dates[i].zone; {
			case !zoneFits(k.zone, dates[i].Longitude):
			case zone == nil:
				dates[i].zone = new(k.zone)
			case *zone != k.zone: // nothing says which: its date stays
				*zone = 0
			}
		}
	}
	return nil
}
