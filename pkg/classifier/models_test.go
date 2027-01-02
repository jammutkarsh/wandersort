package classifier

import "testing"

func TestParseMetadataIsScreenshot(t *testing.T) {
	tests := []struct {
		name string
		json string
		want bool
	}{
		{"macOS description", `{"Description":"Screenshot"}`, true},
		{"iOS user comment", `{"UserComment":"Screenshot"}`, true},
		{"samsung screenshot", `{"SamsungCaptureInfo":"Screenshot"}`, true},
		{"samsung screen recording", `{"SamsungCaptureInfo":"Screen recording"}`, true},
		{"camera photo", `{"Make":"Canon","Model":"EOS 700D"}`, false},
		{"unrelated description", `{"Description":"A day at the beach"}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			meta, err := ParseMetadata("jpg", []byte(tt.json))
			if err != nil {
				t.Fatal(err)
			}
			if meta.IsScreenshot != tt.want {
				t.Errorf("IsScreenshot = %v, want %v", meta.IsScreenshot, tt.want)
			}
		})
	}
}

// exiftool passes through whatever bytes a camera wrote. A tag that isn't
// valid UTF-8, or a name exiftool repeats, must not cost the file its
// metadata.
func TestParseMetadataToleratesBadTagBytes(t *testing.T) {
	raw := []byte("{\"Make\":\"Canon\",\"Model\":\"EOS \xff700D\",\"Make\":\"Canon\"}")
	m, err := ParseMetadata(".jpg", raw)
	if err != nil {
		t.Fatalf("ParseMetadata: %v", err)
	}
	if m.Make != "Canon" || m.Model == "" {
		t.Errorf("got Make=%q Model=%q, want both read", m.Make, m.Model)
	}
}

// A video's orientation is how its rotation shows it. A photo keeps its own, but for
// a HEIC without one: its Rotation counts quarter turns the other way.
func TestParseMetadataOrientation(t *testing.T) {
	for _, tt := range []struct{ name, json, want string }{
		{"upright", `{"MIMEType":"video/quicktime","Rotation":0}`, "1"},
		{"a phone held upright", `{"MIMEType":"video/mp4","Rotation":90}`, "6"},
		{"upside down", `{"MIMEType":"video/mp4","Rotation":180}`, "3"},
		{"turned the other way", `{"MIMEType":"video/mp4","Rotation":270}`, "8"},
		{"a video that doesn't say", `{"MIMEType":"video/x-matroska"}`, ""},
		{"a photo", `{"MIMEType":"image/heic","Rotation":0,"Orientation":6}`, "6"},
		{"a stripped HEIC", `{"MIMEType":"image/heic","Rotation":0}`, "1"},
		{"a stripped HEIC, turned left", `{"MIMEType":"image/heic","Rotation":1}`, "8"},
		{"a stripped HEIC, upside down", `{"MIMEType":"image/heic","Rotation":2}`, "3"},
		{"a stripped HEIC, held upright", `{"MIMEType":"image/heic","Rotation":3}`, "6"},
		{"a stripped HEIC that doesn't say", `{"MIMEType":"image/heic"}`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			meta, err := ParseMetadata("", []byte(tt.json))
			if err != nil {
				t.Fatal(err)
			}
			if meta.Orientation != tt.want {
				t.Errorf("Orientation = %q, want %q", meta.Orientation, tt.want)
			}
		})
	}
}
