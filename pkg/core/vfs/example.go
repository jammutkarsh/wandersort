package vfs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
)

// ExampleHome is the town the examples name for a saved home town as typed or
// stored ("<city>, <state>, <country>" is <city>): a stand-in when there is
// none, so an example is never blank.
func ExampleHome(home string) string {
	if city, _, _ := strings.Cut(home, ","); strings.TrimSpace(city) != "" {
		return strings.TrimSpace(city)
	}
	return "Indore"
}

// ExampleSamples is the made-up August every settings example shows, in any
// front end: two days at home (ExampleHome), a weekend trip, and a week's trip
// with a stop on the way that runs into September, all from one camera.
func ExampleSamples(home string) []Sample {
	home = ExampleHome(home)
	// a trip to the home town is no trip
	trips := slices.DeleteFunc([]string{"Goa", "Jaipur", "Agra", "Shimla"}, func(town string) bool { return strings.EqualFold(town, home) })
	weekend, week, stop := trips[0], trips[1], trips[2]
	n := 0
	at := func(month time.Month, day, hour int, place string, atHome bool) Sample {
		n++
		return Sample{
			TakenAt: time.Date(2024, month, day, hour, 0, 0, 0, time.UTC), Location: place, AtSavedPlace: atHome,
			Device: "iPhone 13", Width: 4032, Height: 3024, MediaType: classifier.MediaTypeImage, FileName: fmt.Sprintf("IMG_%d.jpg", 1200+n),
		}
	}
	return []Sample{
		at(time.August, 3, 10, home, true), at(time.August, 3, 18, home, true),
		at(time.August, 10, 9, weekend, false), at(time.August, 10, 17, weekend, false), at(time.August, 11, 11, weekend, false),
		at(time.August, 17, 12, home, true),
		at(time.August, 28, 8, stop, false), at(time.August, 28, 15, week, false), at(time.August, 29, 13, week, false), at(time.August, 30, 11, week, false), at(time.August, 31, 19, week, false),
		at(time.September, 1, 10, week, false), at(time.September, 2, 16, week, false),
	}
}

// ExampleTree is the folder tree cfg makes of ExampleSamples(home): what a
// settings preview shows before a library has files waiting.
func ExampleTree(cfg Config, home string) []Node {
	masters := mastersOf(ExampleSamples(home))
	assignTargetPaths(context.Background(), masters, cfg)
	return treeOf(masters)
}
