package cli

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNewer(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{"v0.4.0", "v0.3.0-beta", true},
		{"v0.3.0", "v0.3.0-beta", true},
		{"v0.3.0-beta", "v0.3.0", false},
		{"v0.3.0-rc", "v0.3.0-beta", true},
		{"v0.3.0-beta", "v0.3.0-beta", false},
		{"v0.10.0", "v0.9.0", true},
		{"v1.0.0", "v0.99.99", true},
		{"v0.2.1-beta", "v0.3.0-beta", false},
		{"dev", "v0.1.0", false},
		{"v0.4.0", "dev", false},
	}
	for _, tt := range tests {
		if got := newer(tt.a, tt.b); got != tt.want {
			t.Errorf("newer(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
		}
	}
}

func TestUpdateNotice(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	calls := 0
	latest := func(v string, err error) func(context.Context) (string, error) {
		return func(context.Context) (string, error) { calls++; return v, err }
	}
	cache := filepath.Join(t.TempDir(), "wandersort", "update-check.json")

	if got := updateNotice("v0.3.0-beta", cache, now, latest("v0.4.0", nil)); !strings.Contains(got, "v0.4.0 is out") || !strings.Contains(got, updateDocs) {
		t.Fatalf("notice = %q", got)
	}
	// within a day: answered from the cache, no request
	if got := updateNotice("v0.3.0-beta", cache, now.Add(time.Hour), latest("v9.0.0", nil)); !strings.Contains(got, "v0.4.0") || calls != 1 {
		t.Fatalf("notice = %q after %d requests, want the cached v0.4.0 and 1 request", got, calls)
	}
	// up to date: nothing
	if got := updateNotice("v0.4.0", cache, now.Add(time.Hour), latest("v0.4.0", nil)); got != "" {
		t.Fatalf("up to date, notice = %q", got)
	}
	// a day later and offline: the last answer stands, and the next try waits another day
	if got := updateNotice("v0.3.0-beta", cache, now.Add(25*time.Hour), latest("", errors.New("offline"))); !strings.Contains(got, "v0.4.0") || calls != 2 {
		t.Fatalf("offline: notice = %q after %d requests", got, calls)
	}
	updateNotice("v0.3.0-beta", cache, now.Add(26*time.Hour), latest("v0.5.0", nil))
	if calls != 2 {
		t.Fatalf("a failed check was retried within the day (%d requests)", calls)
	}
	// a garbage answer is not believed
	other := filepath.Join(t.TempDir(), "c.json")
	if got := updateNotice("v0.3.0-beta", other, now, latest("v99; rm -rf /", nil)); got != "" {
		t.Fatalf("garbage version made a notice: %q", got)
	}
	// dev builds never ask
	if got := updateNotice("dev", filepath.Join(t.TempDir(), "d.json"), now, latest("v1.0.0", nil)); got != "" || calls != 3 {
		t.Fatalf("dev build: notice %q, %d requests", got, calls)
	}
}
