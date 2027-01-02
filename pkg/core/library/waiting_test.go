package library

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/core/execute"
	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/db/dbtest"
	"github.com/jammutkarsh/wandersort/pkg/logger"
	"github.com/jammutkarsh/wandersort/pkg/path"
)

// Every reader of the planned files answers by the one rule for which wait for a
// copy (vfs.Waiting), with a folder ignored since the plan and with that taken back.
func TestEveryReaderAgreesOnWhatWaits(t *testing.T) {
	ctx := context.Background()
	s := testSession(t)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	d := s.DB()
	base, err := path.New().RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const junk = "100%_Junk (1)"
	for i, f := range []struct {
		dir, name, content string // content "" is a file no scan could read
		target             string // its folder in the plan; "" is not planned
		then               string // failed, left out, placed
	}{
		{"trip", "waits.jpg", "waits", "2024/trip", ""},
		{"trip", "waits.aae", "waits' edit", "2024/trip", ""},
		{"trip", "failed.jpg", "failed", "2024/trip", "failed"},
		{"trip", "out.jpg", "out", "2024/trip", "left out"},
		{"trip", "lone.aae", "lone", "orphans", ""},
		{"trip", "twin-not-planned.jpg", "twin", "", ""},
		{"trip", "unread.jpg", "", "", ""},
		{"2023", "copied.jpg", "copied", "2023", "placed"},
		{"2023", "copied.aae", "copied's edit", "2023", "placed"},
		{junk + "-not", "named-alike.jpg", "named alike", "2024/trip", ""},
		{"100 xJunk (1)", "like.jpg", "like", "2024/trip", ""},
		{junk, "junk.jpg", "junk", "2024/junk", ""},
		{junk + "/deeper", "junk.aae", "junk's edit", "2024/junk", ""},
		{junk, "junk-failed.jpg", "junk failed", "2024/junk", "failed"},
		{junk, "junk-out.jpg", "junk out", "2024/junk", "left out"},
		{junk, "junk-lone.aae", "junk lone", "orphans", ""},
		{junk, "junk-twin.jpg", "twin", "2024/junk", ""},
		{junk, "junk-copied.jpg", "copied", "2024/junk", ""},
		{junk, "junk-unread.jpg", "", "", ""},
	} {
		id, dir := int64(i+1), filepath.Join(base, filepath.FromSlash(f.dir))
		writeSources(t, base, time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), f.dir+"/"+f.name)
		recorded := path.ToSourcePath(dir)
		if f.then == "placed" {
			recorded = f.dir
		}
		dbtest.SeedFile(t, d, id, recorded, f.name, 1)
		if strings.HasSuffix(f.name, ".aae") {
			if _, err := d.SQL.Exec(`UPDATE file_registry SET media_type = 'SIDECAR' WHERE id = ?`, id); err != nil {
				t.Fatal(err)
			}
		}
		if f.content != "" {
			dbtest.SeedHash(t, d, id, f.content)
		}
		if f.target != "" {
			dbtest.SeedEntry(t, d, id, recorded+"/"+f.name, f.target+"/"+f.name)
		}
		switch f.then {
		case "failed":
			dbtest.SeedTransferError(t, d, id, "drive gone")
		case "placed":
			dbtest.SeedPlaced(t, d, id)
		}
	}
	if _, err := d.SQL.Exec(`UPDATE folder_nodes SET level = ? WHERE name = 'orphans'`, vfs.LevelOrphan); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LeaveOut(ctx, s.OutputDir(), []string{"md5-of-out", "md5-of-junk out"}, "why"); err != nil {
		t.Fatal(err)
	}

	count := func(n int, err error) ([]string, error) { return []string{fmt.Sprint(n)}, err }
	type reader struct {
		name          string
		read          func(r *Review) ([]string, error)
		want, ignored []string // ignored: once junk is
	}
	readers := []reader{
		{
			"the review's folders, Tree and Files", func(r *Review) ([]string, error) { return inReview(t, r), nil },
			[]string{"junk-copied.jpg", "junk-twin.jpg", "junk.aae", "junk.jpg", "like.jpg", "named-alike.jpg", "waits.aae", "waits.jpg"},
			[]string{"like.jpg", "named-alike.jpg", "waits.aae", "waits.jpg"},
		},
		{"the folders shown", func(r *Review) (names []string, _ error) {
			for _, n := range r.Tree()[0].Children {
				names = append(names, n.Name)
			}
			return names, nil
		}, []string{"junk", "trip"}, []string{"trip"}},
		{
			"Contents", func(r *Review) (names []string, _ error) {
				files, err := r.Contents(ctx)
				for f := range files {
					names = append(names, filepath.Base(f))
				}
				return names, err
			},
			[]string{"junk-copied.jpg", "junk-out.jpg", "junk-twin.jpg", "junk.jpg", "like.jpg", "named-alike.jpg", "out.jpg", "waits.jpg"},
			[]string{"like.jpg", "named-alike.jpg", "out.jpg", "waits.jpg"},
		},
		{"the Left out row", func(r *Review) (names []string, _ error) {
			files, err := r.Files(ctx, r.LeftOut)
			for _, f := range files {
				names = append(names, filepath.Base(f))
			}
			return names, err
		}, []string{"junk-out.jpg", "out.jpg"}, []string{"out.jpg"}},
		{"ItemCounts", func(r *Review) ([]string, error) {
			counts, err := r.ItemCounts(ctx, r.Tree())
			return count(counts[r.Tree()[0].ID], err)
		}, []string{"6"}, []string{"3"}},
		{"Orphans", func(r *Review) ([]string, error) { return count(r.Orphans, nil) }, []string{"2"}, []string{"1"}},
		{"a copy", func(*Review) (names []string, _ error) { // a failed one is tried again
			rep, err := execute.Run(ctx, d, logger.NewNoopLogger(), s.OutputDir(), execute.Options{DryRun: true, OnProgress: func(target string, _ int64, _, _ int) {
				names = append(names, filepath.Base(target))
			}})
			if rep.Failed > 0 {
				err = errors.Join(err, fmt.Errorf("%d failed", rep.Failed))
			}
			return names, err
		}, []string{
			"failed.jpg", "junk-copied.jpg", "junk-failed.jpg", "junk-lone.aae", "junk-twin.jpg", "junk.aae", "junk.jpg",
			"like.jpg", "lone.aae", "named-alike.jpg", "waits.aae", "waits.jpg",
		}, []string{"failed.jpg", "like.jpg", "lone.aae", "named-alike.jpg", "waits.aae", "waits.jpg"}},
		{"State.Planned", func(*Review) ([]string, error) { return count(s.State(ctx).Planned, nil) }, []string{"12"}, []string{"6"}},
		{"State.Sidecars", func(*Review) ([]string, error) { return count(s.State(ctx).Sidecars, nil) }, []string{"4"}, []string{"2"}},
		{"State.LeftOut", func(*Review) ([]string, error) { return count(s.State(ctx).LeftOut, nil) }, []string{"2"}, []string{"1"}},
		{
			"PlannedAndCopied", func(*Review) (names []string, _ error) { // one for each content
				_, files, err := s.PlannedAndCopied(ctx)
				for _, f := range files {
					names = append(names, filepath.Base(f.Path))
				}
				return names, err
			},
			[]string{"failed.jpg", "junk-copied.jpg", "junk-failed.jpg", "junk-twin.jpg", "junk.jpg", "like.jpg", "named-alike.jpg", "waits.jpg"},
			[]string{"copied.jpg", "failed.jpg", "like.jpg", "named-alike.jpg", "waits.jpg"},
		},
		{"LeftBehind", func(*Review) (names []string, _ error) {
			files, err := execute.LeftBehind(ctx, d)
			for _, f := range files {
				names = append(names, filepath.Base(f))
			}
			return names, err
		}, []string{"junk-unread.jpg", "unread.jpg"}, []string{"unread.jpg"}},
		// where each content is, which no rule changes
		{"KnownFiles", func(*Review) ([]string, error) {
			_, files, err := s.KnownFiles(ctx)
			return count(len(files), err)
		}, []string{"15"}, []string{"15"}},
		// the twin outside the folder has no place in the plan: a scan gives it one
		{"CopyPlan", func(*Review) ([]string, error) {
			p, err := s.CopyPlan(ctx)
			if errors.Is(err, ErrRulesWait) {
				return []string{"refused"}, nil
			}
			return count(p.Files, err)
		}, []string{"12"}, []string{"refused"}},
	}
	for _, step := range []struct {
		name    string
		ignored bool
	}{{"as planned", false}, {"ignored", true}, {"no longer ignored", false}} {
		setIgnored(t, s, filepath.Join(base, junk), step.ignored)
		r := openReview(t, s)
		for _, reader := range readers {
			want := reader.want
			if step.ignored {
				want = reader.ignored
			}
			got, err := reader.read(r)
			slices.Sort(got)
			if err != nil || !slices.Equal(got, want) {
				t.Errorf("%s, %s: %v, %v; want %v", step.name, reader.name, got, err, want)
			}
		}
	}
}

// A folder's photos leave the review the moment it is ignored, with the folders
// that held nothing else, and are back with the edits made on them once it isn't:
// a copy in between, which applies the edits, moves them too. A review open
// meanwhile is stale, unless it showed nothing of that folder.
func TestAnIgnoredFolderLeavesTheReviewAtOnce(t *testing.T) {
	ctx := context.Background()
	base, err := path.New().RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeSources(t, base, time.Date(2020, 1, 5, 12, 0, 0, 0, time.UTC), "junk/a.jpg")
	empty, junk := filepath.Join(base, "empty"), filepath.Join(base, "junk")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	s, _ := scanned(t, base, "keep/b.jpg")
	open := openReview(t, s)
	day := open.Tree()[0].Children[0].Children[0] // 2020's
	if _, err := open.Apply(vfs.Edit{Op: vfs.OpRename, Node: day.ID, To: "Party"}); err != nil {
		t.Fatal(err)
	}
	setIgnored(t, s, empty, true)
	if open.Stale() {
		t.Error("the review is stale though no file in it is ignored")
	}

	setIgnored(t, s, junk, true)
	if _, err := open.Files(ctx, day); !errors.Is(err, ErrStaleReview) {
		t.Errorf("the open review's Files = %v, want ErrStaleReview", err)
	}
	if _, err := open.Undo(); !errors.Is(err, ErrStaleReview) {
		t.Errorf("the open review's Undo = %v, want ErrStaleReview", err)
	}
	r := openReview(t, s)
	if got := inReview(t, r); len(r.Tree()) != 1 || !slices.Equal(got, []string{"b.jpg"}) || len(r.Edits()) != 1 {
		t.Errorf("the review shows %v in %d years with %d edits; want b.jpg alone and the edit kept", got, len(r.Tree()), len(r.Edits()))
	}
	setIgnored(t, s, filepath.Join(base, "keep"), true)
	if _, err := s.Review(ctx, nil); !errors.Is(err, vfs.ErrNothingNew) || s.State(ctx).CanOrganise() {
		t.Errorf("Review with every folder ignored = %v, can organise %v; want nothing new", err, s.State(ctx).CanOrganise())
	}
	setIgnored(t, s, filepath.Join(base, "keep"), false)

	back := func(when string) {
		t.Helper()
		setIgnored(t, s, junk, false)
		r := openReview(t, s)
		party := r.Tree()[0].Children[0].Children[0]
		if files, err := r.Files(ctx, party); err != nil || party.Name != "Party" || len(files) != 1 || filepath.Base(files[0]) != "a.jpg" {
			t.Errorf("%s: %s holds %v, %v; want a.jpg in Party", when, party.Name, files, err)
		}
	}
	back("before a copy")
	setIgnored(t, s, junk, true)
	if res, err := s.Copy(ctx, execute.Options{}); err != nil || res.Done != 1 {
		t.Fatalf("copy = %+v, %v; want b.jpg alone", res.Report, err)
	}
	back("after a copy")
	if _, err := s.Copy(ctx, execute.Options{}); err != nil {
		t.Fatal(err)
	}
	if got := libraryFiles(t, s); len(got) != 2 || filepath.Base(filepath.Dir(got[0])) != "Party" {
		t.Errorf("the library holds %v, want a.jpg in Party and b.jpg", got)
	}
}
