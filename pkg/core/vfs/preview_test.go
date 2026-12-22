package vfs

import (
	"strings"
	"testing"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
)

func TestPreviewPathsCollapseDropsUniformDeviceOnly(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Rules = []string{RuleDevice}
	cfg.CollapseLevels = true

	takenAt := time.Date(2024, time.August, 2, 12, 0, 0, 0, time.UTC)
	base := func(device, file string) Sample {
		return Sample{TakenAt: takenAt, Device: device, MediaType: classifier.MediaTypeImage, FileName: file}
	}

	// two samples, different devices -> device level kept
	diff := PreviewPaths(cfg, []Sample{base("iPhone 13", "a.jpg"), base("Canon EOS 700D", "b.jpg")})
	if want := "2024/08_August/iPhone-13/a.jpg"; diff[0] != want {
		t.Errorf("distinct device a: got %q, want %q", diff[0], want)
	}
	// Canon-EOS-700D, not Canon-EOS-700D: assignTargetPaths title-cases every
	// word that isn't whitelisted, and the preview now runs it because the
	// real pipeline does. Showing the unmangled name here was the drift this
	// preview is meant not to have — it promised a folder the pipeline would
	// never create. (That the pipeline mangles it at all is its own bug.)
	if want := "2024/08_August/Canon-EOS-700D/b.jpg"; diff[1] != want {
		t.Errorf("distinct device b: got %q, want %q", diff[1], want)
	}

	// two samples, same device -> device level collapses away
	same := PreviewPaths(cfg, []Sample{base("iPhone 13", "a.jpg"), base("iPhone 13", "b.jpg")})
	if want := "2024/08_August/a.jpg"; same[0] != want {
		t.Errorf("uniform device: got %q, want %q (device level should collapse)", same[0], want)
	}
}

func TestCaseNameKeepsModelNumbersAndShortForms(t *testing.T) {
	tests := []struct{ in, want string }{
		{"Canon EOS 700D", "Canon EOS 700D"},
		{"NIKON CORPORATION", "Nikon Corporation"},
		{"apple iphone 13", "Apple iPhone 13"},
		{"new delhi", "New Delhi"},
	}
	for _, tt := range tests {
		if got := caseName(tt.in); got != tt.want {
			t.Errorf("caseName(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// Whatever the home town, the example shows what the home-town option does:
// on, no folder is named after it; off, one is. A trip is never to that town.
func TestExampleShowsTheHomeTownOptionForAnyHome(t *testing.T) {
	for _, home := range []string{"", "Pune, Maharashtra, India", "Goa", "goa, India", "Jaipur, Rajasthan, India"} {
		for _, dateOnly := range []bool{true, false} {
			cfg := DefaultConfig()
			cfg.SavedPlacesDateOnly = dateOnly
			named := false
			for _, node := range leafNodes(ExampleTree(cfg, home)) {
				named = named || strings.EqualFold(node.Name, ExampleHome(home))
			}
			if named == dateOnly {
				t.Errorf("home %q, no home town folder %v: a folder named after home = %v", home, dateOnly, named)
			}
		}
	}
}

// An example names the town alone, not its state and country, and a stand-in
// when no home is set.
func TestExampleHomeIsTheTownAlone(t *testing.T) {
	for home, want := range map[string]string{
		"Pune, Maharashtra, India": "Pune",
		" Pune ":                   "Pune",
		"  ":                       ExampleHome(""),
		", India":                  ExampleHome(""),
	} {
		if got := ExampleHome(home); got != want || got == "" {
			t.Errorf("ExampleHome(%q) = %q, want %q", home, got, want)
		}
	}
}
