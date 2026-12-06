package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"
)

const (
	// latestURL names the newest stable CLI release; the release workflow writes it.
	latestURL = "https://wandersort.app/files/cli/latest.json"
	// updateDocs is where the notice sends people: how to update, per install method.
	updateDocs   = "https://docs.wandersort.app/install#update"
	checkEvery   = 24 * time.Hour
	checkTimeout = 2 * time.Second
)

// releasePattern is a release version as tags spell it: v1.2.3, v1.2.3-beta.
var releasePattern = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.]+))?$`)

// lastCheck is what the cache file keeps between runs.
type lastCheck struct {
	Checked time.Time `json:"checked"`
	Latest  string    `json:"latest"`
}

// updateNotice is a line telling the user a newer release is out, or "". It asks wandersort.app
// at most once a day (cached in cacheFile), never fails the command, and only compares versions:
// nothing is downloaded, so an unsigned manifest is enough.
func updateNotice(current, cacheFile string, now time.Time, fetch func(context.Context) (string, error)) string {
	if !releasePattern.MatchString(current) {
		return "" // a dev build
	}
	var last lastCheck
	if raw, err := os.ReadFile(cacheFile); err == nil {
		_ = json.Unmarshal(raw, &last)
	}
	if now.Sub(last.Checked) >= checkEvery || last.Checked.After(now) {
		ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
		latest, err := fetch(ctx)
		cancel()
		// a failed check waits a day too, so an offline machine is not slowed on every run
		last = lastCheck{Checked: now, Latest: last.Latest}
		if err == nil && releasePattern.MatchString(latest) {
			last.Latest = latest
		}
		if raw, err := json.Marshal(last); err == nil {
			_ = os.MkdirAll(filepath.Dir(cacheFile), 0o755)
			_ = os.WriteFile(cacheFile, raw, 0o644)
		}
	}
	if !newer(last.Latest, current) {
		return ""
	}
	return fmt.Sprintf("WanderSort %s is out (you have %s). Update: %s", last.Latest, current, updateDocs)
}

// fetchLatest reads the version the release workflow published.
func fetchLatest(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, latestURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("latest.json: status %d", resp.StatusCode)
	}
	var latest struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&latest); err != nil {
		return "", fmt.Errorf("read latest.json: %w", err)
	}
	return latest.Version, nil
}

// newer reports whether release a is after b (semver order: a release follows its pre-releases).
func newer(a, b string) bool {
	pa, pb := releasePattern.FindStringSubmatch(a), releasePattern.FindStringSubmatch(b)
	if pa == nil || pb == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		na, _ := strconv.Atoi(pa[i])
		nb, _ := strconv.Atoi(pb[i])
		if na != nb {
			return na > nb
		}
	}
	switch {
	case pa[4] == pb[4]:
		return false
	case pa[4] == "":
		return true
	case pb[4] == "":
		return false
	}
	// ponytail: pre-release tags compare as text (beta < rc); numeric parts like beta.10 need semver's field rules
	return pa[4] > pb[4]
}

// updateCheckFile is where the last check is kept: the user's cache folder.
func updateCheckFile() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "wandersort", "update-check.json")
}
