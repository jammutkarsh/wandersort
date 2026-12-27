package vfs

import (
	"slices"
	"strings"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/location"
)

// Rules names for Config.Rules — the configurable levels below <YEAR>/<MONTH>
const (
	RuleLocation    = "location"
	RuleDate        = "date"
	RuleDevice      = "device"
	RuleOrientation = "orientation"
	RuleMedia       = "media"
)

// Levels of the fixed folders around Rules, stored as folder_nodes.level next
// to the Rules names above.
const (
	LevelYear        = "year"
	LevelMonth       = "month"
	LevelScreenshots = "screenshots"
	LevelFallback    = "fallback"
	LevelOrphan      = "orphan"
)

// defaultClusterGap is the capture-time gap that starts a new event cluster
const defaultClusterGap = 12 * time.Hour

// Config controls the shape of the proposed hierarchy
type Config struct {
	// placedTree is the folders placed files sit in, loaded by Run; route
	// sends a new file into one it matches completely.
	placedTree *placedTree
	Rules      []string // ordered levels below <YEAR>/<MONTH>; see Rules* constants
	// Anchors are saved places resolved to GPS coordinates, built by Propose
	// from the library's settings. Nil when no saved places are configured or
	// the resolver isn't ready.
	Anchors []location.Anchor
	// SavedPlaces is the same places as the names the user typed, before
	// resolution — what the settings hold and what a save is compared against.
	SavedPlaces []string
	// SendTo is the copy-as-is rules (SendTo set): their files skip the
	// layout and keep their folders; see setAsideSent.
	SendTo []config.FolderRule
	// Ignored is the folders the library ignores, in source-path form: the
	// files recorded under them leave as the plan is made.
	Ignored []string
	// Placed is the library-relative path of every file already placed, loaded
	// by Run. assignTargetPaths never hands one of these names to a new file.
	Placed []string
	// placed is every dated file already placed, but those copied as is, loaded
	// by Run. They widen clusters, stays and trips and are never moved.
	placed     []masterFile
	ClusterGap time.Duration // capture-time gap that starts a new event cluster
	// Workers sizes the pool every per-master pass fans out over — deriveAll,
	// resolveLocations and assignTargetPaths (see forEachMaster).
	// 0 or 1 runs them inline.
	Workers int
	// Drops a device/orientation/media level with one library-wide value.
	// Date/location never drop. See assignTargetPaths step 3.
	CollapseLevels bool
	// Groups saved-place photos by date only, no location folder. See resolveLocations.
	SavedPlacesDateOnly bool
	// Collapses consecutive same-location days into one range folder
	// (08/{02,03,04}/<city> → 08/02_04/<city>, step 6 of assignTargetPaths),
	// or, with no day level, into one folder over a month end (step 3b), and
	// a trip away from the saved places into its main place's folder (3c).
	MergeSameLocationDays bool
}

func DefaultConfig() Config {
	return Config{
		Rules:                 []string{RuleDate, RuleLocation},
		ClusterGap:            defaultClusterGap,
		CollapseLevels:        true,
		SavedPlacesDateOnly:   true,
		MergeSameLocationDays: true,
	}
}

// RuleOrder is every folder level a layout can use, in the order they nest.
func RuleOrder() []string {
	return []string{RuleDate, RuleLocation, RuleDevice, RuleOrientation, RuleMedia}
}

// Layouts are the ready-made folder layouts; the first is the default.
func Layouts() [][]string {
	return [][]string{{RuleDate, RuleLocation}, {RuleLocation}, {RuleDate}}
}

// CustomLayout is the layout made of the picked levels, nested in RuleOrder;
// none picked is RuleNone.
func CustomLayout(picked func(rule string) bool) []string {
	var rules []string
	for _, r := range RuleOrder() {
		if picked(r) {
			rules = append(rules, r)
		}
	}
	if len(rules) == 0 {
		return []string{RuleNone}
	}
	return rules
}

// RuleNone is the settings' `rules` sentinel for "no levels below
// Year/Month"; only ConfigFor interprets it.
const RuleNone = "none"

// OrphanDir is the flat folder for sidecars captureDirs couldn't pair: without
// their photo they are meaningless. Bypasses Rules and is hidden from review.
const OrphanDir = "orphan"

// folderRules is the copy-as-is rules and ignored folders as one list again.
func (c Config) folderRules() []config.FolderRule {
	rules := slices.Clone(c.SendTo)
	for _, folder := range c.Ignored {
		rules = append(rules, config.FolderRule{Source: folder})
	}
	return rules
}

// ConfigFor is DefaultConfig with the user's settings applied — the one
// place vfs imports pkg/config, so config can never import vfs back.
func ConfigFor(appCfg *config.Configuration) Config {
	cfg := DefaultConfig()
	if appCfg == nil {
		return cfg
	}
	cfg.CollapseLevels = appCfg.CollapseLevels
	cfg.SavedPlacesDateOnly = appCfg.SavedPlacesDateOnly
	cfg.MergeSameLocationDays = appCfg.MergeSameLocationDays
	cfg.Workers = appCfg.Workers
	cfg.SavedPlaces = appCfg.SavedPlaces()
	for _, r := range appCfg.FolderRules {
		if r.SendTo != "" {
			cfg.SendTo = append(cfg.SendTo, r)
		}
	}
	cfg.Ignored = appCfg.IgnoredFolders()
	switch {
	// RuleNone is interpreted only here
	case len(appCfg.Rules) == 1 && appCfg.Rules[0] == RuleNone:
		cfg.Rules = nil
	case len(appCfg.Rules) > 0:
		cfg.Rules = appCfg.Rules
	}
	return cfg
}

// masterFile carries one master file through the build:
// DB row → derived segments → proposed entry
type masterFile struct {
	takenAt time.Time
	zone    *time.Duration // Dates.zone
	// folderDate is the capture time the Year/Month folders come from (the
	// cluster's start for a short cluster). Read through folderTime.
	folderDate time.Time
	// orderTime/orderHash rank a file when names collide: its own, or its
	// capture group leader's, so a sidecar keeps its photo's suffix.
	orderTime time.Time

	// metadata persisted during hashing
	DBWidth           *int64   `db:"exif_image_width"`
	DBHeight          *int64   `db:"exif_image_height"`
	DBOrientation     *int64   `db:"exif_orientation"`
	DBLat             *float64 `db:"exif_gps_latitude"`
	DBLon             *float64 `db:"exif_gps_longitude"`
	DBMake            *string  `db:"exif_make"`
	DBModel           *string  `db:"exif_model"`
	DBDateTaken       *string  `db:"exif_date_time_original"`
	DBCreateDate      *string  `db:"exif_create_date"`
	DBCreationDate    *string  `db:"exif_creation_date"`
	DBMediaCreateDate *string  `db:"exif_media_create_date"`
	DBLiveID          *string  `db:"live_photo_id"`
	VolumeUUID        string   `db:"volume_uuid"`
	FileDir           string   `db:"file_dir"`
	FileName          string   `db:"file_name"`
	FileHash          string   `db:"file_hash"`
	FileSHA256        string   `db:"file_sha256"`
	MediaType         string   `db:"media_type"`
	Extension         string   `db:"file_extension"`
	ModifiedAt        string   `db:"file_modified_at"`
	ModifiedNs        int64    `db:"file_mtime_ns"`

	absPath   string
	orderHash string
	// pairKey names the capture group this file shares one _N suffix with
	// (captureDirs, pairLiveVideos); "" = a group of one.
	pairKey string
	liveOf  int64 // a Live Photo video's photo, by file ID
	// nameClash: other photos of this file's capture group wanted its names, so
	// captureDirs parted them
	nameClash bool
	// photoDir and photoVolume are where the photo this file goes with is, when
	// that is another folder: with, its file ID (goWithCopies). Read through source.
	photoDir, photoVolume string
	with                  int64

	device   string
	location string // resolved city; "" when unknown
	// city is the geonames city before a saved place's folder name replaced
	// it — the anchor-folded cities a saved-place folder's Bounds list
	city         string
	clusterID    string // set when the location decision came from cluster logic
	eventSegment string // dated segment for unresolved clusters, e.g. "03-05"
	// trip is the trip this file is of, its location then the trip's main place;
	// stop is where it was shot itself, "" when not known.
	trip        *trip
	stop        string
	guessed     bool      // location is its neighbours' (guessPlaces)
	stayBegan   time.Time // the first day of the stay it is of (keepStaysWhole); zero = none
	dayOverride string    // date-level range label from assignTargetPaths step 6, e.g. "02_04"
	passedOver  Bounds    // the days of that range without any file
	// sendTo is the folders a copy-as-is rule puts this file in, top first;
	// nil = the layout's
	sendTo     []string
	targetPath string
	// dir is targetPath's directory, one segment per folder, top first: set
	// by dirFor, or by route from the placed folder it sent the file into
	dir           []segment
	FileID        int64 `db:"id"`
	width, height int64
	lat, lon      float64
	// the folder_nodes rows persist linked this file to: its folder, and its
	// location folder (0 = none)
	nodeID, locationNodeID int64
	entryID                int64 // the id persist gives its entry
	placedIn               int64 // of a placed file: its folder
	IsScreenshot           bool  `db:"is_screenshot"`

	hasGPS       bool
	atSavedPlace bool // GPS at a confirmed saved-place place; suppresses the location level (SavedPlacesDateOnly)
	// keepLocationFolder overrides that suppression for this file because its
	// day holds files from somewhere else too. See assignTargetPaths step 4.
	keepLocationFolder bool
}

// contentID names a file's bytes by both hashes: files sharing only an MD5 are
// two files.
func (m *masterFile) contentID() string { return m.FileHash + m.FileSHA256 }

// source is the folder and volume m is grouped by: its own, or those of the
// photo it goes with.
func (m *masterFile) source() (dir, volume string) {
	if m.with != 0 {
		return m.photoDir, m.photoVolume
	}
	return m.FileDir, m.VolumeUUID
}

// segment is one folder of a planned directory: its name, the level that
// made it, and what it holds (see boundsFor). The location segment is where
// the review tree hangs a file's GPS, whatever depth the Rules put it at.
type segment struct {
	name   string
	level  string
	bounds Bounds
}

// dirPath is the "/"-joined names of dir.
func dirPath(dir []segment) string {
	names := make([]string, len(dir))
	for i, s := range dir {
		names[i] = s.name
	}
	return strings.Join(names, "/")
}

// locationDepth is the index of the location folder in dir, or -1.
func (m *masterFile) locationDepth() int {
	return slices.IndexFunc(m.dir, func(s segment) bool { return s.level == RuleLocation })
}

// folderTime is the instant dated folder decisions use: folderDate when set,
// else the capture time.
func (m *masterFile) folderTime() time.Time {
	if m.folderDate.IsZero() {
		return m.takenAt
	}
	return m.folderDate
}
