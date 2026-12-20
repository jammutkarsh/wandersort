package vfs

import (
	"context"
	"fmt"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
)

// ExampleSamples is a made-up August for a settings example: two days at home
// (a stand-in town when home is ""), a weekend in Goa, and a week in Jaipur
// that runs into September.
func ExampleSamples(home string) []Sample {
	if home == "" {
		home = "Indore"
	}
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
		at(time.August, 10, 9, "Goa", false), at(time.August, 10, 17, "Goa", false), at(time.August, 11, 11, "Goa", false),
		at(time.August, 17, 12, home, true),
		at(time.August, 28, 8, "Jaipur", false), at(time.August, 29, 13, "Jaipur", false), at(time.August, 31, 19, "Jaipur", false),
		at(time.September, 1, 10, "Jaipur", false), at(time.September, 2, 16, "Jaipur", false),
	}
}

// ExampleTree is the folder tree cfg makes of ExampleSamples(home): what a
// settings preview shows before a library has files waiting.
func ExampleTree(cfg Config, home string) []Node {
	samples := ExampleSamples(home)
	masters := make([]masterFile, len(samples))
	for i, s := range samples {
		masters[i] = masterFile{
			FileName: s.FileName, MediaType: s.MediaType, takenAt: s.TakenAt, location: s.Location,
			atSavedPlace: s.AtSavedPlace, device: s.Device, width: s.Width, height: s.Height,
		}
	}
	assignTargetPaths(context.Background(), masters, cfg)
	return treeOf(masters)
}
