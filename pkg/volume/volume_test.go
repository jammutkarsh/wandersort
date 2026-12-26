//go:build darwin || linux

package volume

import "testing"

func TestVolume(t *testing.T) {
	tests := []struct {
		name string
		fn   func(t *testing.T)
	}{
		{"FreeBytes", func(t *testing.T) {
			free, err := FreeBytes(t.TempDir())
			if err != nil {
				t.Fatalf("FreeBytes: %v", err)
			}
			if free == 0 {
				t.Error("a writable temp dir should report free space")
			}
		}},
		{"ForPathNeverErrors", func(t *testing.T) {
			if _, err := FreeBytes("/definitely/not/a/path"); err == nil {
				t.Error("FreeBytes on a missing path should error")
			}
			if got := ForPath("/definitely/not/a/path"); got != "" {
				t.Errorf("unresolvable path returned %q, want empty", got)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, tt.fn)
	}
}
