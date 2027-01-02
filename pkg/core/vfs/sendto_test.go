package vfs

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jammutkarsh/wandersort/pkg/classifier"
	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/logger"
	wspath "github.com/jammutkarsh/wandersort/pkg/path"
)

// Files under a copy-as-is rule land in its folder with their subfolders kept
// and cleaned, the deepest rule covering a file winning; two rules naming one
// folder share it, clashing names taking a suffix; everything else keeps the
// layout.
func TestCopyAsIsKeepsSubfolders(t *testing.T) {
	h := newHarness(t)
	meta := metaWith("2024:06:03 14:00:00", 0, 0, 3024, 4032)
	top := h.addFile(t, "walls/IMG_0001.JPG", classifier.MediaTypeImage, meta)
	nested := h.addFile(t, "walls/2019/My trip, day 1/IMG_0002.JPG", classifier.MediaTypeImage, meta)
	sameName := h.addFile(t, "walls/2019/IMG_0001.JPG", classifier.MediaTypeImage, meta)
	deeper := h.addFile(t, "walls/phone/sub/IMG_0003.JPG", classifier.MediaTypeImage, meta)
	besideRule := h.addFile(t, "walls2/IMG_0004.JPG", classifier.MediaTypeImage, meta)
	other := h.addFile(t, "other/walls/IMG_0001.JPG", classifier.MediaTypeImage, meta)
	// two RAW+JPEG captures of one name: each pair keeps one suffix
	pairA := h.addFile(t, "walls/IMG_0007.JPG", classifier.MediaTypeImage, meta)
	rawB := h.addFile(t, "other/walls/IMG_0007.CR2", classifier.MediaTypeImage, meta)
	pairB := h.addFile(t, "other/walls/IMG_0007.JPG", classifier.MediaTypeImage, meta)
	rawA := h.addFile(t, "walls/IMG_0007.CR2", classifier.MediaTypeImage, meta)

	cfg := DefaultConfig()
	cfg.SendTo = []config.FolderRule{
		{Source: "/src/walls", SendTo: "Wallpapers"},
		{Source: "/src/walls/phone", SendTo: "Phone"},
		{Source: "/src/other/walls", SendTo: "Wallpapers"},
	}
	rows := h.build(t, cfg, nil)

	want := map[int64]string{
		top:        "Wallpapers/IMG_0001.JPG",
		nested:     "Wallpapers/2019/My-trip-day-1/IMG_0002.JPG",
		sameName:   "Wallpapers/2019/IMG_0001.JPG",
		deeper:     "Phone/sub/IMG_0003.JPG",
		besideRule: "2024/06_June/03/IMG_0004.JPG",
		other:      "Wallpapers/IMG_0001_2.JPG",
	}
	for id, target := range want {
		if got := rows[id].TargetPath; got != target {
			t.Errorf("file %d: target %q, want %q", id, got, target)
		}
	}
	stem := func(id int64) string { return strings.TrimSuffix(rows[id].TargetPath, path.Ext(rows[id].TargetPath)) }
	if stem(pairA) != stem(rawA) || stem(pairB) != stem(rawB) || stem(pairA) == stem(pairB) {
		t.Errorf("pairs %q %q and %q %q: want one suffix per pair, a different one each",
			rows[pairA].TargetPath, rows[rawA].TargetPath, rows[pairB].TargetPath, rows[rawB].TargetPath)
	}
}

// A file already copied into a copy-as-is folder is not a dated event: it
// never pulls a new photo just after midnight into the month before.
func TestCopiedAsIsFilesDontStretchEvents(t *testing.T) {
	h := newHarness(t)
	h.placeFile(t, metaWith("2024:03:31 20:00:00", 0, 0, 3024, 4032), "Wallpapers/IMG_0001.HEIC",
		[]string{LevelSendTo}, []Bounds{{{}}})
	id := h.addFile(t, "dump/NEW.HEIC", classifier.MediaTypeImage, metaWith("2024:04:01 03:00:00", 0, 0, 3024, 4032))

	cfg := DefaultConfig()
	cfg.Rules = []string{RuleDate}
	if got := h.build(t, cfg, nil)[id].TargetPath; got != "2024/04_April/01/NEW.HEIC" {
		t.Errorf("target = %q, want it in April, on its own", got)
	}
}

// CopyAsIs stores the folder canonical, named after itself as cleaned for the
// library, replacing any other decision about it; a folder whose name can't be
// a library folder is refused and changes nothing.
func TestCopyAsIs(t *testing.T) {
	r := wspath.New()
	base := t.TempDir()
	real := filepath.Join(base, "My walls")
	for _, d := range []string{real, filepath.Join(base, "2024")} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(real, filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	canonical, err := r.RealPath(real)
	if err != nil {
		t.Fatal(err)
	}
	source := wspath.ToSourcePath(canonical)

	s := config.Settings{FolderRules: []config.FolderRule{{Source: source}, {Source: "/elsewhere"}}}
	got, err := CopyAsIs(&s, r, filepath.Join(base, "link"))
	if err != nil {
		t.Fatal(err)
	}
	want := []config.FolderRule{{Source: "/elsewhere"}, {Source: source, SendTo: "My-walls"}}
	if got != want[1] || !slices.Equal(s.FolderRules, want) {
		t.Errorf("CopyAsIs = %+v, rules %+v; want %+v, rules %+v", got, s.FolderRules, want[1], want)
	}

	if _, err := CopyAsIs(&s, r, filepath.Join(base, "2024")); !errors.As(err, new(*config.FolderRuleError)) {
		t.Errorf("a folder named like a year = %v, want a FolderRuleError", err)
	}
	if _, err := CopyAsIs(&s, r, filepath.Join(base, "missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing folder = %v, want fs.ErrNotExist", err)
	}
	if !slices.Equal(s.FolderRules, want) {
		t.Errorf("a refused folder changed the rules: %+v", s.FolderRules)
	}
	if _, err := s.IgnoreFolder(r, real); err != nil || !slices.Equal(s.FolderRules, []config.FolderRule{{Source: "/elsewhere"}, {Source: source}}) {
		t.Errorf("ignoring it after = %v, rules %+v; want it ignored instead", err, s.FolderRules)
	}
}

// A sent file takes no part in the layout's decisions: a camera only it used
// doesn't stop the camera level collapsing for the files sorted by date.
func TestSendToFilesStayOutOfTheLayout(t *testing.T) {
	h := newHarness(t)
	trip := h.addFile(t, "trip/IMG_0001.JPG", classifier.MediaTypeImage, metaWith("2024:06:03 14:00:00", 0, 0, 3024, 4032))
	other := metaWith("2024:06:03 15:00:00", 0, 0, 3024, 4032)
	other.Make, other.Model = "Canon", "EOS 700D"
	h.addFile(t, "walls/IMG_0002.JPG", classifier.MediaTypeImage, other)

	cfg := DefaultConfig()
	cfg.Rules = []string{RuleDate, RuleDevice}
	cfg.SendTo = []config.FolderRule{{Source: "/src/walls", SendTo: "Wallpapers"}}
	rows := h.build(t, cfg, nil)

	if got, want := rows[trip].TargetPath, "2024/06_June/03/IMG_0001.JPG"; got != want {
		t.Errorf("trip photo target %q, want %q (one camera among the dated files)", got, want)
	}
}

// A new rule never moves a file already copied from its folder. A new file
// sent to a folder holding copied files gets a folder of its own at that path
// and a name none of them has, and is never routed into another send-to folder.
func TestSendToLeavesPlacedFilesAlone(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	// placeFile's sources sit in /src/lib, the folder the rule names
	datedFolder := h.placeFile(t, metaWith("2024:03:01 10:00:00", 0, 0, 3024, 4032),
		"2024/03_March/01/IMG_0001.HEIC",
		[]string{LevelYear, LevelMonth, RuleDate},
		[]Bounds{{{Year: []int{2024}}}, {{Month: []int{3}}}, {{Date: []int{1}}}})
	otherSent := h.placeFile(t, metaWith("2024:03:01 11:00:00", 0, 0, 3024, 4032),
		"Backgrounds/IMG_0009.JPG", []string{LevelSendTo}, []Bounds{{{}}})
	sentFolder := h.placeFile(t, metaWith("2024:03:01 12:00:00", 0, 0, 3024, 4032),
		"Wallpapers/new/IMG_0005.JPG", []string{LevelSendTo, LevelSendTo}, []Bounds{{{}}, {{}}})
	fresh := h.addFile(t, "lib/new/IMG_0005.JPG", classifier.MediaTypeImage, metaWith("2024:06:03 14:00:00", 0, 0, 3024, 4032))

	cfg := DefaultConfig()
	cfg.SendTo = []config.FolderRule{{Source: "/src/lib", SendTo: "Wallpapers"}}
	rows := h.build(t, cfg, nil)

	placed := map[string]int64{}
	for _, r := range rows {
		if r.Placed {
			placed[r.TargetPath] = r.FileID
		}
	}
	for target, folder := range map[string]int64{
		"2024/03_March/01/IMG_0001.HEIC": datedFolder,
		"Backgrounds/IMG_0009.JPG":       otherSent,
		"Wallpapers/new/IMG_0005.JPG":    sentFolder,
	} {
		id, ok := placed[target]
		if !ok {
			t.Fatalf("placed file at %q moved; placed rows: %v", target, placed)
		}
		var node int64
		if err := h.d.SQL.GetContext(ctx, &node, `SELECT node_id FROM virtual_fs_entries WHERE file_id = ?`, id); err != nil {
			t.Fatal(err)
		}
		if node != folder {
			t.Errorf("placed file at %q now in folder %d, want %d", target, node, folder)
		}
	}

	if got, want := rows[fresh].TargetPath, "Wallpapers/new/IMG_0005_2.JPG"; got != want {
		t.Errorf("new file target %q, want %q", got, want)
	}
	var freshNode int64
	if err := h.d.SQL.GetContext(ctx, &freshNode, `SELECT node_id FROM virtual_fs_entries WHERE file_id = ?`, fresh); err != nil {
		t.Fatal(err)
	}
	if freshNode == sentFolder {
		t.Error("new file was planned into the folder that holds copied files")
	}
}

func TestSendToFolder(t *testing.T) {
	for _, tc := range []struct {
		typed, want string
		ok          bool
	}{
		{"Wallpapers", "Wallpapers", true},
		{"  My wallpapers ", "My-wallpapers", true},
		{"Café", "Café", true},
		{"2024 trip", "2024-trip", true},
		{"", "", false},
		{"   ", "", false},
		{".", "", false},
		{"..", "", false},
		{"../Wallpapers", "", false},
		{"/Wallpapers", "", false},
		{"Pictures/Wallpapers", "", false},
		{`Pictures\Wallpapers`, "", false},
		{"2024", "", false},
		{"unsorted", "", false},
		{"Orphan", "", false},
	} {
		got, err := SendToFolder(tc.typed)
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("SendToFolder(%q) = %q, %v; want %q, ok %v", tc.typed, got, err, tc.want, tc.ok)
		}
	}
}

// Only a cleaned folder name, for a folder named by its full path, reaches
// the library: a proposal given anything else writes neither settings nor plan.
func TestProposeRefusesABadFolderRule(t *testing.T) {
	ctx := context.Background()
	for _, rule := range []config.FolderRule{
		{Source: "/src/walls", SendTo: "2024"},
		{Source: "/src/walls", SendTo: "My wallpapers"},
		{Source: "walls", SendTo: "walls"},
	} {
		h := newHarness(t)
		h.addFile(t, "walls/IMG_0001.JPG", classifier.MediaTypeImage, metaWith("2024:06:03 14:00:00", 0, 0, 3024, 4032))
		appCfg := &config.Configuration{Settings: config.DefaultSettings()}
		appCfg.FolderRules = []config.FolderRule{rule}
		_, err := Propose(ctx, h.d, nil, appCfg, appCfg.FolderRules, logger.NewNoopLogger(), nil)
		if refusal := (*config.FolderRuleError)(nil); !errors.As(err, &refusal) {
			t.Errorf("rule %+v: Propose error %v, want a FolderRuleError", rule, err)
		}
		saved, err := config.SettingsSaved(ctx, h.d)
		if err != nil {
			t.Fatal(err)
		}
		var planned int
		if err := h.d.SQL.GetContext(ctx, &planned, `SELECT COUNT(*) FROM virtual_fs_entries`); err != nil {
			t.Fatal(err)
		}
		if saved || planned != 0 {
			t.Errorf("rule %+v: settings saved %v, %d files planned; want neither", rule, saved, planned)
		}
	}
}

// A copy-as-is folder renamed in letter case only, on a drive that folds case,
// is still copied as is: files found before the rename (the old spelling) and
// after it (the new) both go to its library folder.
func TestCopyAsIsFollowsAFolderRenamedInCase(t *testing.T) {
	ctx := context.Background()
	base, err := wspath.New().RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	old, now := filepath.Join(base, "Walls"), filepath.Join(base, "walls")
	if err := os.Mkdir(old, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(old, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); err != nil {
		t.Skip("this drive tells letter case apart: the renamed folder is another folder")
	}
	h := newHarness(t)
	meta := metaWith("2024:06:03 14:00:00", 0, 0, 3024, 4032)
	before := h.addFile(t, "x/IMG_0001.JPG", classifier.MediaTypeImage, meta)
	after := h.addFile(t, "x/IMG_0002.JPG", classifier.MediaTypeImage, meta)
	for id, dir := range map[int64]string{before: old, after: now} {
		if _, err := h.d.SQL.ExecContext(ctx, `UPDATE file_registry SET file_dir = ? WHERE id = ?`, wspath.ToSourcePath(dir), id); err != nil {
			t.Fatal(err)
		}
	}
	appCfg := &config.Configuration{Settings: config.DefaultSettings()}
	appCfg.FolderRules = []config.FolderRule{{Source: wspath.ToSourcePath(old), SendTo: "Walls"}}
	rules := appCfg.Settings.Resolved(ctx, h.d, config.DiskSpelling).FolderRules
	if _, err := Propose(ctx, h.d, nil, appCfg, rules, logger.NewNoopLogger(), nil); err != nil {
		t.Fatal(err)
	}
	var targets []string
	if err := h.d.SQL.SelectContext(ctx, &targets, `SELECT target_path FROM virtual_fs_entries ORDER BY file_id`); err != nil {
		t.Fatal(err)
	}
	if want := []string{"Walls/IMG_0001.JPG", "Walls/IMG_0002.JPG"}; !slices.Equal(targets, want) {
		t.Errorf("targets %v, want %v", targets, want)
	}
	saved, err := config.LoadSettings(ctx, h.d)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(saved.FolderRules, appCfg.FolderRules) {
		t.Errorf("rules saved %+v, want them as given %+v", saved.FolderRules, appCfg.FolderRules)
	}
}
