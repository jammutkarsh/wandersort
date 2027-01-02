package library

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/core/execute"
	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/core/workflow"
	"github.com/jammutkarsh/wandersort/pkg/db/dbtest"
	"github.com/jammutkarsh/wandersort/pkg/install/installtest"
	"github.com/jammutkarsh/wandersort/pkg/location"
	"github.com/jammutkarsh/wandersort/pkg/logger"
	"github.com/jammutkarsh/wandersort/pkg/path"
)

// scanned is a session over a library that scanned rels, each file's bytes its
// own name, and a func scanning them again.
func scanned(t *testing.T, base string, rels ...string) (s *Session, scan func()) {
	t.Helper()
	exiftool := installtest.Exiftool(t)
	s = testSession(t)
	writeSources(t, base, time.Date(2024, 6, 3, 12, 0, 0, 0, time.UTC), rels...)
	scan = func() {
		t.Helper()
		if _, err := s.Scan(context.Background(), []string{base}, false, workflow.Deps{
			Exiftool: func(context.Context) (string, error) { return exiftool, nil },
			Location: noPlaces,
		}); err != nil {
			t.Fatal(err)
		}
	}
	scan()
	return s, scan
}

// contentOf is the content of the file called name.
func contentOf(t *testing.T, s *Session, name string) string {
	t.Helper()
	var hash string
	if err := s.DB().SQL.Get(&hash, `SELECT fm.file_hash FROM file_metadata fm JOIN file_registry fr ON fr.id = fm.file_id
		WHERE fr.file_name = ? LIMIT 1`, name); err != nil {
		t.Fatalf("content of %s: %v", name, err)
	}
	return hash
}

// inReview is the names of every file in the review's folders, sorted.
func inReview(t *testing.T, r *Review) []string {
	t.Helper()
	names := []string{}
	for _, top := range r.Tree() {
		files, err := r.Files(context.Background(), top)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) != top.FileCount {
			t.Errorf("%s counts %d files and lists %d", top.Name, top.FileCount, len(files))
		}
		for _, f := range files {
			names = append(names, filepath.Base(f))
		}
	}
	slices.Sort(names)
	return names
}

func openReview(t *testing.T, s *Session) *Review {
	t.Helper()
	r, err := s.Review(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A photo left out leaves the review and every total at once, no copy brings it
// or its duplicate in, a scan never plans it again, and put back it is copied.
func TestLeftOutStaysOutUntilPutBack(t *testing.T) {
	ctx := context.Background()
	base, err := path.New().RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, scan := scanned(t, base, "trip/beach.jpg", "trip/hut.jpg", "trip/lake.jpg")
	twin := filepath.Join(base, "old", "IMG_1.jpg")
	if err := os.MkdirAll(filepath.Dir(twin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(twin, []byte("bytes of trip/beach.jpg"), 0o644); err != nil {
		t.Fatal(err)
	}
	scan()
	stale := openReview(t, s)
	if stale.LeftOut.FileCount != 0 || s.State(ctx).LeftOut != 0 {
		t.Errorf("Left out row before anything is = %+v", stale.LeftOut)
	}
	beach := contentOf(t, s, "beach.jpg")

	answer, err := s.LeaveOut(ctx, s.OutputDir(), []string{beach, "md5:not-scanned"}, "Blurry")
	if err != nil || !slices.Equal(answer.Added, []string{beach}) || !slices.Equal(answer.Unknown, []string{"md5:not-scanned"}) {
		t.Fatalf("LeaveOut = %+v, %v; want the beach added and the other unknown", answer, err)
	}
	if !stale.Stale() {
		t.Error("the review open meanwhile still shows the photo and isn't stale")
	}
	r := openReview(t, s)
	if got := inReview(t, r); !slices.Equal(got, []string{"hut.jpg", "lake.jpg"}) {
		t.Errorf("review = %v, want hut and lake", got)
	}
	if r.LeftOut.Name != "Left out" || r.LeftOut.FileCount != 1 {
		t.Errorf("Left out row = %+v, want one file, its duplicate not counted", r.LeftOut)
	}
	peek, err := r.Peek(ctx, r.LeftOut)
	if err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(peek); err != nil || len(entries) != 1 {
		t.Errorf("peek at the Left out row = %v, %v; want the one photo", entries, err)
	}
	if st := s.State(ctx); st.Planned != 2 || st.LeftOut != 1 {
		t.Errorf("state = %d planned, %d left out; want 2 and 1", st.Planned, st.LeftOut)
	}
	if p, err := s.CopyPlan(ctx); err != nil || p.Files != 2 {
		t.Errorf("CopyPlan = %+v, %v; want 2 files", p, err)
	}
	if _, files, err := s.PlannedAndCopied(ctx); err != nil || slices.ContainsFunc(files, func(f LibraryFile) bool { return f.Content == beach }) || len(files) != 2 {
		t.Errorf("PlannedAndCopied = %v, %v; want hut and lake", files, err)
	}

	if _, err := s.Copy(ctx, execute.Options{}); err != nil {
		t.Fatal(err)
	}
	noBeach := func(when string) {
		t.Helper()
		if got := libraryFiles(t, s); len(got) != 2 || slices.ContainsFunc(got, func(p string) bool { return filepath.Base(p) == "beach.jpg" || filepath.Base(p) == "IMG_1.jpg" }) {
			t.Errorf("%s the library holds %v, want hut and lake", when, got)
		}
	}
	noBeach("after a copy")
	// nothing planned: the review still opens on what is left out
	if r := openReview(t, s); len(r.Tree()) != 0 || r.LeftOut.FileCount != 1 {
		t.Errorf("review with nothing planned = %v and %+v, want the row alone", r.Tree(), r.LeftOut)
	}
	scan()
	if st := s.State(ctx); st.Planned != 0 || st.LeftOut != 1 {
		t.Errorf("after a scan: %d planned, %d left out; want 0 and 1", st.Planned, st.LeftOut)
	}
	if _, err := s.Copy(ctx, execute.Options{}); err != nil {
		t.Fatal(err)
	}
	noBeach("after a scan and a copy")

	if err := s.PutBack(ctx, s.OutputDir(), []string{beach}, noPlaces, false); err != nil {
		t.Fatal(err)
	}
	if got := inReview(t, openReview(t, s)); !slices.Equal(got, []string{"beach.jpg"}) {
		t.Errorf("review once put back = %v, want the beach", got)
	}
	if _, err := s.Copy(ctx, execute.Options{}); err != nil {
		t.Fatal(err)
	}
	if got := libraryFiles(t, s); len(got) != 3 {
		t.Errorf("the library holds %v, want all three", got)
	}
	// leaving a copied photo out touches nothing in the library
	if _, err := s.LeaveOut(ctx, s.OutputDir(), []string{beach}, "Blurry"); err != nil {
		t.Fatal(err)
	}
	scan() // finds its source again, a copy of what the library holds
	if got := libraryFiles(t, s); len(got) != 3 || s.State(ctx).LeftOut != 0 {
		t.Errorf("the library holds %v, %d left out; want all three and none waiting", got, s.State(ctx).LeftOut)
	}
}

// An undo puts back what the call added: a content left out before keeps its
// first label, and stays out.
func TestLeaveOutKeepsTheFirstLabel(t *testing.T) {
	ctx := context.Background()
	s, _ := scanned(t, t.TempDir(), "trip/beach.jpg", "trip/hut.jpg")
	dir, beach, hut := s.OutputDir(), contentOf(t, s, "beach.jpg"), contentOf(t, s, "hut.jpg")
	if _, err := s.LeaveOut(ctx, dir, []string{beach}, "Blurry"); err != nil {
		t.Fatal(err)
	}
	_, before, err := s.LeftOut(ctx)
	if err != nil || len(before) != 1 || before[0].Label != "Blurry" || filepath.Base(before[0].Path) != "beach.jpg" {
		t.Fatalf("LeftOut = %+v, %v; want the beach, blurry", before, err)
	}
	answer, err := s.LeaveOut(ctx, dir, []string{hut, beach, hut}, "Doubles")
	if err != nil || !slices.Equal(answer.Added, []string{hut}) {
		t.Fatalf("LeaveOut = %+v, %v; want the hut alone added", answer, err)
	}
	r := openReview(t, s)
	if again, err := s.LeaveOut(ctx, dir, []string{hut, beach}, "Other"); err != nil || len(again.Added) != 0 || r.Stale() {
		t.Errorf("leaving the same out again = %v, %v, review stale %v; want nothing changed", again, err, r.Stale())
	}
	if err := s.PutBack(ctx, dir, answer.Added, noPlaces, false); err != nil {
		t.Fatal(err)
	}
	if _, after, err := s.LeftOut(ctx); err != nil || !slices.Equal(after, before) {
		t.Errorf("LeftOut after the undo = %+v, %v; want %+v", after, err, before)
	}
}

// Organise edits are never lost unasked: leaving out and an undo keep them, and
// a put-back that takes a new plan asks first.
func TestLeaveOutAndEdits(t *testing.T) {
	ctx := context.Background()
	s, scan := scanned(t, t.TempDir(), "trip/beach.jpg", "trip/hut.jpg")
	dir, beach := s.OutputDir(), contentOf(t, s, "beach.jpg")
	rename := func() {
		t.Helper()
		r := openReview(t, s)
		if _, err := r.Apply(vfs.Edit{Op: vfs.OpRename, Node: r.Tree()[0].Children[0].Children[0].ID, To: "Trip"}); err != nil {
			t.Fatal(err)
		}
	}
	edits := func(when string, want int) {
		t.Helper()
		if r := openReview(t, s); len(r.Edits()) != want || s.State(ctx).Edits != want {
			t.Errorf("%s: %d edits in the review, %d in the state; want %d", when, len(r.Edits()), s.State(ctx).Edits, want)
		}
	}
	rename()
	if _, err := s.LeaveOut(ctx, dir, []string{beach}, "Blurry"); err != nil {
		t.Fatal(err)
	}
	edits("left out", 1)
	offline := func(context.Context) (*location.Resolver, error) { return nil, errors.New("no network") }
	if err := s.PutBack(ctx, dir, []string{beach}, offline, false); err != nil {
		t.Fatalf("an undo needs no new plan, so no place names: %v", err)
	}
	edits("undone", 1)

	if _, err := s.LeaveOut(ctx, dir, []string{beach}, "Blurry"); err != nil {
		t.Fatal(err)
	}
	scan()
	rename()
	r := openReview(t, s)
	if err := s.PutBack(ctx, dir, []string{beach}, noPlaces, false); !errors.Is(err, ErrDiscardsEdits) {
		t.Fatalf("a put-back that sorts again = %v, want ErrDiscardsEdits", err)
	}
	if r.Stale() || s.State(ctx).LeftOut != 1 {
		t.Errorf("the refused put-back changed something: review stale %v, %d left out", r.Stale(), s.State(ctx).LeftOut)
	}
	edits("refused", 1)
	if err := s.PutBack(ctx, dir, []string{beach}, offline, true); err == nil || s.State(ctx).LeftOut != 1 {
		t.Errorf("a new plan without its place names = %v, %d left out; want it refused", err, s.State(ctx).LeftOut)
	}
	edits("refused for the place names", 1)
	var steps []vfs.Step
	s.OnPlanStep(func(step vfs.Step) { steps = append(steps, step) })
	if err := s.PutBack(ctx, dir, []string{beach}, noPlaces, true); err != nil {
		t.Fatal(err)
	}
	if want := []vfs.Step{vfs.StepSort, vfs.StepSave}; !slices.Equal(steps, want) {
		t.Errorf("steps heard as it was put back = %v, want %v", steps, want)
	}
	edits("put back over them", 0)
	if got := inReview(t, openReview(t, s)); !slices.Equal(got, []string{"beach.jpg", "hut.jpg"}) {
		t.Errorf("review = %v, want both", got)
	}
}

// A change to what is left out is refused where it could reach the wrong plan.
func TestLeaveOutRefusals(t *testing.T) {
	ctx := context.Background()
	s := testSession(t)
	both := func(dir string) map[string]error {
		_, err := s.LeaveOut(ctx, dir, []string{"md5-of-a"}, "why")
		return map[string]error{"LeaveOut": err, "PutBack": s.PutBack(ctx, dir, []string{"md5-of-a"}, noPlaces, true)}
	}
	for name, err := range both(s.OutputDir()) {
		if !errors.Is(err, ErrNotOpen) || s.LibraryExists() {
			t.Errorf("%s with no library = %v, made one %v; want ErrNotOpen", name, err, s.LibraryExists())
		}
	}
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	for name, err := range both(filepath.Join(t.TempDir(), "other")) {
		if !errors.Is(err, ErrLibraryChanged) {
			t.Errorf("%s for another library = %v, want ErrLibraryChanged", name, err)
		}
	}
	done, err := s.Work.StartJob(JobCopy)
	if err != nil {
		t.Fatal(err)
	}
	for name, err := range both(s.OutputDir()) {
		if !errors.Is(err, ErrBusy) {
			t.Errorf("%s beside a copy = %v, want ErrBusy", name, err)
		}
	}
	done()
	for name, err := range both(s.OutputDir()) {
		if err != nil {
			t.Errorf("%s once the copy is done = %v", name, err)
		}
	}
}

// More contents than SQLite binds in one statement go out, and back, in one call.
func TestLeaveOutTakesAnyNumber(t *testing.T) {
	const n = 40_000
	ctx := context.Background()
	s := testSession(t)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	hashes := map[string]bool{}
	for i := range n {
		hashes[fmt.Sprintf("md5:%032d", i)] = true
	}
	// planned beside one photo that stays
	for _, stmt := range []string{
		`WITH RECURSIVE i(n) AS (SELECT 0 UNION ALL SELECT n+1 FROM i WHERE n < ?)
		INSERT INTO file_registry (id, file_dir, file_name, file_size, file_modified_at, file_extension, media_type, discovered_at, last_seen_at)
		SELECT n+1, '/src/' || (n/500), printf('IMG_%05d.jpg', n), 1, '2024-06-03T10:00:00.000000000', '.jpg', 'IMAGE', 'd', 's' FROM i`,
		`WITH RECURSIVE i(n) AS (SELECT 0 UNION ALL SELECT n+1 FROM i WHERE n < ?)
		INSERT INTO file_metadata (file_id, file_hash, exif_date_time_original, exif_make) SELECT n+1, printf('md5:%032d', n), '2024:06:03 10:00:00', 'Apple' FROM i`,
	} {
		if _, err := s.DB().SQL.Exec(stmt, n); err != nil {
			t.Fatal(err)
		}
	}
	day := dbtest.SeedEntry(t, s.DB(), 1, "/src/0/IMG_00000.jpg", "2024/06_June/03/IMG_00000.jpg")
	if _, err := s.DB().SQL.Exec(`INSERT INTO virtual_fs_entries (file_id, source_path, node_id, target_path)
		SELECT id, file_dir || '/' || file_name, ?, '2024/06_June/03/' || file_name FROM file_registry WHERE id > 1`, day); err != nil {
		t.Fatal(err)
	}
	all := slices.Collect(maps.Keys(hashes))

	start := time.Now()
	answer, err := s.LeaveOut(ctx, s.OutputDir(), all, "why")
	t.Logf("left %d out in %s", len(answer.Added), time.Since(start))
	if err != nil || len(answer.Added) != n {
		t.Fatalf("added %d (%v), want %d", len(answer.Added), err, n)
	}
	start = time.Now()
	st := s.State(ctx)
	t.Logf("state in %s", time.Since(start))
	if st.Planned != 1 || st.LeftOut != n {
		t.Errorf("%d planned, %d left out; want 1 and %d", st.Planned, st.LeftOut, n)
	}
	start = time.Now()
	if err := s.PutBack(ctx, s.OutputDir(), all, noPlaces, false); err != nil {
		t.Fatal(err)
	}
	t.Logf("put back in %s", time.Since(start))
	if st := s.State(ctx); st.Planned != n+1 || st.LeftOut != 0 {
		t.Errorf("%d planned, %d left out; want %d and 0", st.Planned, st.LeftOut, n+1)
	}
}

// A folder copied as is is copied whole though a photo in it is left out, by a
// rule made before or after; without the rule the photo is left out again. What
// is counted, listed and copied agree at every step.
func TestAFolderCopiedAsIsIsWhole(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		// what comes between, in order: rule, leave out, drop (the rule), scan
		steps []string
		// the end: copied files, and how many are left out
		want    []string
		leftOut int
		waits   bool // a copy waits for a scan first
	}{
		{"the rule first", []string{"rule", "scan", "leave out"}, []string{"walls/one.jpg", "walls/two.jpg"}, 0, false},
		{"the rule first, scanned again", []string{"rule", "scan", "leave out", "scan"}, []string{"walls/one.jpg", "walls/two.jpg"}, 0, false},
		{"the rule first and taken away: never on the list", []string{"rule", "scan", "leave out", "drop"}, []string{"2024/06_June/03/one.jpg", "2024/06_June/03/two.jpg"}, 0, true},
		{"the rule after", []string{"leave out", "rule"}, []string{"walls/one.jpg", "walls/two.jpg"}, 0, true},
		{"the rule after a plan without the photo", []string{"leave out", "scan", "rule"}, []string{"walls/one.jpg", "walls/two.jpg"}, 0, true},
		{"the rule taken away", []string{"leave out", "rule", "scan", "drop"}, []string{"2024/06_June/03/two.jpg"}, 1, true},
		{"the rule taken away, scanned again", []string{"leave out", "rule", "scan", "drop", "scan"}, []string{"2024/06_June/03/two.jpg"}, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, err := path.New().RealPath(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			s, scan := scanned(t, base, "walls/one.jpg", "walls/two.jpg")
			walls := filepath.Join(base, "walls")
			one := contentOf(t, s, "one.jpg")
			for _, step := range tc.steps {
				switch step {
				case "scan":
					scan()
				case "leave out":
					answer, err := s.LeaveOut(ctx, s.OutputDir(), []string{one}, "why")
					ruled := tc.steps[0] == "rule"
					if err != nil || slices.Contains(answer.Added, one) == ruled || slices.Contains(answer.AsIs, one) != ruled {
						t.Fatalf("LeaveOut = %+v, %v; want one.jpg as is: %v", answer, err, ruled)
					}
				default:
					if err := s.UpdateSettings(ctx, s.OutputDir(), func(c *config.Settings) error {
						if step == "drop" {
							c.DropFolderRule(path.New(), walls)
							return nil
						}
						_, err := vfs.CopyAsIs(c, path.New(), walls)
						return err
					}, noPlaces, false); err != nil {
						t.Fatal(err)
					}
				}
			}
			if st := s.State(ctx); st.RulesWait != tc.waits || st.LeftOut != tc.leftOut {
				t.Errorf("rules wait %v, %d left out; want %v and %d", st.RulesWait, st.LeftOut, tc.waits, tc.leftOut)
			}
			if tc.waits {
				scan()
			}
			if st := s.State(ctx); st.Planned != len(tc.want) || st.LeftOut != tc.leftOut || st.RulesWait {
				t.Errorf("%d planned, %d left out, rules wait %v; want %d and %d", st.Planned, st.LeftOut, st.RulesWait, len(tc.want), tc.leftOut)
			}
			if r := openReview(t, s); r.LeftOut.FileCount != tc.leftOut || len(inReview(t, r)) != len(tc.want) {
				t.Errorf("the review has %d left out and shows %v; want %d and %d files", r.LeftOut.FileCount, inReview(t, r), tc.leftOut, len(tc.want))
			}
			_, listed, err := s.LeftOut(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if n := len(slices.DeleteFunc(listed, func(f LeftOutFile) bool { return f.AsIs })); n != tc.leftOut {
				t.Errorf("LeftOut lists %d files not copied as is, want %d", n, tc.leftOut)
			}
			if _, err := s.Copy(ctx, execute.Options{}); err != nil {
				t.Fatal(err)
			}
			if got := libraryFiles(t, s); !slices.Equal(got, tc.want) {
				t.Errorf("the library holds %v, want %v", got, tc.want)
			}
		})
	}
}

// setIgnored saves or drops the rule ignoring dir, as a front end does.
func setIgnored(t *testing.T, s *Session, dir string, ignore bool) {
	t.Helper()
	if err := s.UpdateSettings(context.Background(), s.OutputDir(), func(c *config.Settings) error {
		if !ignore {
			c.DropFolderRule(path.New(), dir)
			return nil
		}
		_, err := c.IgnoreFolder(path.New(), dir)
		return err
	}, noPlaces, false); err != nil {
		t.Fatal(err)
	}
}

// A photo left out while its folder is ignored is still out once the folder
// isn't, whatever was put back meanwhile: the plan held it all along.
func TestLeftOutInAFolderIgnoredForAWhile(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		// order says which comes first: leaving junk/a.jpg out or ignoring junk
		ignoredFirst bool
	}{{"left out while ignored", true}, {"ignored after, another photo put back", false}} {
		t.Run(tc.name, func(t *testing.T) {
			base, err := path.New().RealPath(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			s, _ := scanned(t, base, "junk/a.jpg", "keep/b.jpg", "keep/c.jpg")
			dir, junk := s.OutputDir(), filepath.Join(base, "junk")
			a, c := contentOf(t, s, "a.jpg"), contentOf(t, s, "c.jpg")
			if tc.ignoredFirst {
				setIgnored(t, s, junk, true)
			}
			if answer, err := s.LeaveOut(ctx, dir, []string{a, c}, "why"); err != nil || len(answer.Added) != 2 {
				t.Fatalf("LeaveOut = %+v, %v; want both added", answer, err)
			}
			setIgnored(t, s, junk, true)
			if err := s.PutBack(ctx, dir, []string{c}, noPlaces, false); err != nil {
				t.Fatal(err)
			}
			setIgnored(t, s, junk, false)

			if st := s.State(ctx); st.Planned != 2 || st.LeftOut != 1 || st.RulesWait {
				t.Errorf("state = %d planned, %d left out, rules wait %v; want 2, 1 and no", st.Planned, st.LeftOut, st.RulesWait)
			}
			if got := inReview(t, openReview(t, s)); !slices.Equal(got, []string{"b.jpg", "c.jpg"}) {
				t.Errorf("review = %v, want b and c", got)
			}
			if _, err := s.Copy(ctx, execute.Options{}); err != nil {
				t.Fatal(err)
			}
			if got := libraryFiles(t, s); len(got) != 2 || slices.ContainsFunc(got, func(p string) bool { return filepath.Base(p) == "a.jpg" }) {
				t.Errorf("the library holds %v, want b and c", got)
			}
		})
	}
}

// The video of a photo left out stays for a file of the same content elsewhere
// only while that file's folder isn't ignored, as the rules are now, and a
// review open over a change to that is stale.
func TestFolderRulesDecideTheVideoOfAPhotoLeftOut(t *testing.T) {
	ctx := context.Background()
	base, err := path.New().RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, scan := scanned(t, base, "trip/IMG_1.jpg", "trip/IMG_1.mov", "trip/hut.jpg")
	junk := filepath.Join(base, "junk")
	if err := os.MkdirAll(junk, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(junk, "a holiday long ago.mov"), []byte("bytes of trip/IMG_1.mov"), 0o644); err != nil {
		t.Fatal(err)
	}
	scan()
	if _, err := s.LeaveOut(ctx, s.OutputDir(), []string{contentOf(t, s, "IMG_1.jpg")}, "why"); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		what            string
		ignore          bool
		planned, isLeft int
	}{{"ignored", true, 1, 2}, {"no longer ignored", false, 2, 1}, {"ignored again", true, 1, 2}} {
		before := openReview(t, s)
		setIgnored(t, s, junk, step.ignore)
		if st := s.State(ctx); st.Planned != step.planned || st.LeftOut != step.isLeft || st.RulesWait {
			t.Errorf("%s: %d planned, %d left out, rules wait %v; want %d, %d and no", step.what, st.Planned, st.LeftOut, st.RulesWait, step.planned, step.isLeft)
		}
		if !before.Stale() {
			t.Errorf("%s: the review that showed it otherwise isn't stale", step.what)
		}
	}
}

// The video or sidecar of a photo the library already holds is copied, though
// another photo of the capture is left out: a copy that stopped or failed
// between the two leaves it for the next, whatever is saved or scanned meanwhile.
func TestTheVideoOfACopiedPhotoStillFollowsIt(t *testing.T) {
	ctx := context.Background()
	live := []string{"trip/IMG_1.jpg", "trip/IMG_E1.jpg", "trip/IMG_1.mov"}
	raw := []string{"trip/IMG_1.dng", "trip/IMG_1.jpg", "trip/IMG_1.aae"}
	apart := []string{"trip/IMG_1.JPG", "trip/IMG_E1.JPG", "trip/IMG_1.aae"} // copied in this order
	leaveOut := func(names ...string) func(*testing.T, *Session, string) {
		return func(t *testing.T, s *Session, _ string) {
			t.Helper()
			for _, name := range names {
				if _, err := s.LeaveOut(ctx, s.OutputDir(), []string{contentOf(t, s, name)}, "why"); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	saveRule := func(t *testing.T, s *Session, base string) { setIgnored(t, s, filepath.Join(base, "zoo"), true) }
	saveLayout := func(t *testing.T, s *Session, _ string) {
		t.Helper()
		byDevice := func(st *config.Settings) error { st.Rules = []string{vfs.RuleDevice}; return nil }
		if err := s.UpdateSettings(ctx, s.OutputDir(), byDevice, noPlaces, true); err != nil {
			t.Fatal(err)
		}
	}
	scanOther := func(t *testing.T, s *Session, _ string) {
		t.Helper()
		other := t.TempDir()
		writeSources(t, other, time.Date(2023, 1, 5, 12, 0, 0, 0, time.UTC), "new.jpg")
		exiftool := installtest.Exiftool(t)
		if _, err := s.Scan(ctx, []string{other}, false, workflow.Deps{
			Exiftool: func(context.Context) (string, error) { return exiftool, nil }, Location: noPlaces,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name  string
		files []string // the photo kept, the one left out, and the companion of both
		fails bool     // the companion fails to copy; else the copy stops before it
		then  func(t *testing.T, s *Session, base string)
		// the two photos were taken an hour apart, so the plan pairs the sidecar
		// with neither; replan makes it again without the one left out
		apart, replan bool
	}{
		{"stopped, an unrelated photo left out", live, false, leaveOut("hut.jpg"), false, false},
		{"stopped, a folder rule saved", live, false, saveRule, false, false},
		{"stopped, the layout saved", live, false, saveLayout, false, false},
		{"stopped, another folder scanned", live, false, scanOther, false, false},
		{"stopped, the copied photo left out too", live, false, leaveOut("IMG_1.jpg"), false, false},
		{"failed, an unrelated photo left out", live, true, leaveOut("hut.jpg"), false, false},
		{"failed, a folder rule saved", live, true, saveRule, false, false},
		{"failed, the layout saved", live, true, saveLayout, false, false},
		{"a raw photo's sidecar, an unrelated photo left out", raw, true, leaveOut("hut.jpg"), false, false},
		{"a raw photo's sidecar, the layout saved", raw, true, saveLayout, false, false},
		{name: "an hour apart, stopped", files: apart, then: leaveOut("hut.jpg"), apart: true},
		{name: "an hour apart, failed", files: apart, fails: true, then: leaveOut("hut.jpg"), apart: true},
		{name: "an hour apart, planned again, stopped", files: apart, then: leaveOut("hut.jpg"), apart: true, replan: true},
		{name: "an hour apart, planned again, failed", files: apart, fails: true, then: leaveOut("hut.jpg"), apart: true, replan: true},
		{name: "an hour apart, the edited one kept, planned again, stopped", files: []string{"trip/IMG_E1.JPG", "trip/IMG_1.JPG", "trip/IMG_O1.aae"}, then: leaveOut("hut.jpg"), apart: true, replan: true},
		{name: "an hour apart, the edited one kept, planned again, failed", files: []string{"trip/IMG_E1.JPG", "trip/IMG_1.JPG", "trip/IMG_1.aae"}, fails: true, then: leaveOut("hut.jpg"), apart: true, replan: true},
		{name: "an hour apart, another folder scanned", files: apart, fails: true, then: func(t *testing.T, s *Session, base string) {
			scanOther(t, s, base)
			leaveOut("hut.jpg")(t, s, base)
		}, apart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, err := path.New().RealPath(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			s, scan := scanned(t, base, append([]string{"zoo/hut.jpg"}, tc.files...)...)
			if _, err := s.DB().SQL.Exec(`UPDATE file_metadata SET exif_date_time_original = '2024:06:03 12:00:00'
				WHERE file_id IN (SELECT id FROM file_registry WHERE media_type != 'SIDECAR')`); err != nil {
				t.Fatal(err)
			}
			kept, out, companion := filepath.Base(tc.files[0]), filepath.Base(tc.files[1]), filepath.Base(tc.files[2])
			if tc.apart {
				if _, err := s.DB().SQL.Exec(`UPDATE file_metadata SET exif_date_time_original = '2024:06:03 13:00:00'
					WHERE file_id = (SELECT id FROM file_registry WHERE file_name = ?)`, out); err != nil {
					t.Fatal(err)
				}
			}
			scan() // plans by those times
			// left out before the copy, a photo of the same shot takes the kept one along
			if tc.apart {
				leaveOut(out)(t, s, base)
			}
			if tc.replan {
				scan()
			}

			copyCtx, stop := context.WithCancel(ctx)
			defer stop()
			missing := tc.files[2:]
			if !tc.apart {
				missing = tc.files[1:] // the photo left out later isn't in yet either
			}
			var o execute.Options
			if tc.fails {
				for _, rel := range missing {
					if err := os.WriteFile(filepath.Join(base, filepath.FromSlash(rel)), []byte("unreadable"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				o.OnProgress = func(target string, _ int64, _, _ int) {
					if filepath.Base(target) == kept {
						stop()
					}
				}
			}
			_, _ = s.Copy(copyCtx, o) // how it ended shows in what it copied
			if got := copiedNames(t, s); !slices.Contains(got, kept) || slices.Contains(got, companion) {
				t.Fatalf("the first copy brought in %v, want %s without %s", got, kept, companion)
			}
			writeSources(t, base, time.Date(2024, 6, 3, 12, 0, 0, 0, time.UTC), missing...)
			if !tc.apart {
				leaveOut(out)(t, s, base)
			}
			tc.then(t, s, base)
			if _, err := s.Copy(ctx, execute.Options{}); err != nil {
				t.Fatal(err)
			}
			got := copiedNames(t, s)
			if !slices.Contains(got, companion) {
				t.Errorf("the library holds %v, want %s beside %s", got, companion, kept)
			}
			if slices.Contains(got, out) {
				t.Errorf("the library holds %v, but %s is left out", got, out)
			}
		})
	}
}

// A shot stays left out over a restart and takes its RAW when a later scan
// finds it; either puts both back. Once a copy that stopped has one half in the
// library, the other is copied though that half is left out.
func TestAShotLeftOutOverRestartsAndCopies(t *testing.T) {
	ctx := context.Background()
	exiftool := installtest.Exiftool(t)
	when := time.Date(2024, 6, 3, 12, 0, 0, 0, time.UTC)
	base, err := path.New().RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := testSession(t)
	restart := func() {
		s.Shutdown()
		s = New(s.Configuration(), logger.NewNoopLogger(), nil)
		t.Cleanup(s.Shutdown)
		if err := s.Open(ctx); err != nil {
			t.Fatal(err)
		}
	}
	scan := func() {
		t.Helper()
		for range 2 { // the second plans by the times set after the first
			if _, err := s.Scan(ctx, []string{base}, false, workflow.Deps{
				Exiftool: func(context.Context) (string, error) { return exiftool, nil }, Location: noPlaces,
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.DB().SQL.Exec(`UPDATE file_metadata SET exif_date_time_original = '2024:06:03 12:00:00' WHERE file_id IN (SELECT id FROM file_registry WHERE placed = 0)`); err != nil {
				t.Fatal(err)
			}
		}
	}
	check := func(step string, planned, leftOut int) {
		t.Helper()
		if st := s.State(ctx); st.Planned != planned || st.LeftOut != leftOut {
			t.Errorf("%s: %d planned, %d left out; want %d and %d", step, st.Planned, st.LeftOut, planned, leftOut)
		}
	}
	writeSources(t, base, when, "IMG_1.jpg")
	scan()
	jpg := contentOf(t, s, "IMG_1.jpg")
	if _, err := s.LeaveOut(ctx, s.OutputDir(), []string{jpg}, "why"); err != nil {
		t.Fatal(err)
	}
	restart()
	check("restarted", 0, 1)
	writeSources(t, base, when, "IMG_1.dng")
	scan()
	check("the RAW found", 0, 2)
	restart()
	raw := contentOf(t, s, "IMG_1.dng")
	if err := s.PutBack(ctx, s.OutputDir(), []string{raw}, noPlaces, false); err != nil {
		t.Fatal(err)
	}
	check("put back", 2, 0)

	copyCtx, stop := context.WithCancel(ctx)
	defer stop()
	_, _ = s.Copy(copyCtx, execute.Options{OnProgress: func(string, int64, int, int) { stop() }})
	if got := copiedNames(t, s); !slices.Equal(got, []string{"IMG_1.dng"}) {
		t.Fatalf("the stopped copy brought in %v, want the RAW alone", got)
	}
	if answer, err := s.LeaveOut(ctx, s.OutputDir(), []string{raw}, "why"); err != nil || !slices.Equal(answer.Added, []string{raw}) {
		t.Errorf("LeaveOut of the RAW in the library = %+v, %v; want it alone added", answer, err)
	}
	scan() // its source is recorded again
	check("the RAW in the library left out", 1, 0)
	if _, err := s.Copy(ctx, execute.Options{}); err != nil {
		t.Fatal(err)
	}
	if got := copiedNames(t, s); !slices.Equal(got, []string{"IMG_1.dng", "IMG_1.jpg"}) {
		t.Errorf("the library holds %v, want both", got)
	}
}

// A library that left files out before shots went together, and folders copied as
// is stayed whole, opens and does both from its next scan on.
func TestALibraryThatLeftFilesOutBeforeWholeShots(t *testing.T) {
	ctx := context.Background()
	base, err := path.New().RealPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, scan := scanned(t, base, "trip/IMG_1.dng", "trip/IMG_1.jpg", "trip/IMG_1.mov", "trip/IMG_2.jpg", "trip/IMG_2.mov", "walls/one.jpg", "zoo/hut.jpg")
	if err := s.UpdateSettings(ctx, s.OutputDir(), func(c *config.Settings) error {
		_, err := vfs.CopyAsIs(c, path.New(), filepath.Join(base, "walls"))
		return err
	}, noPlaces, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().SQL.Exec(`UPDATE file_metadata SET exif_date_time_original = '2024:06:03 12:00:00'`); err != nil {
		t.Fatal(err)
	}
	scan()
	raw, jpg, second, wall := contentOf(t, s, "IMG_1.dng"), contentOf(t, s, "IMG_1.jpg"), contentOf(t, s, "IMG_2.jpg"), contentOf(t, s, "one.jpg")
	for _, stmt := range []string{
		`DROP TABLE left_out_as_is`,
		`ALTER TABLE left_out DROP COLUMN shot`,
		`ALTER TABLE file_metadata DROP COLUMN live_photo_id`,
		`ALTER TABLE virtual_fs_entries DROP COLUMN with_photo`,
		`DELETE FROM schema_migrations WHERE version >= 9`,
		`INSERT INTO left_out (file_hash, label, added_at) VALUES ('` + raw + `', 'Blurry', 'd'), ('` + second + `', 'Doubles', 'd'), ('` + wall + `', 'Blurry', 'd')`,
		`INSERT INTO left_out_companions (file_id) SELECT id FROM file_registry WHERE file_name = 'IMG_2.mov'`,
	} {
		if _, err := s.DB().SQL.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}

	check := func(step string, planned, leftOut int) {
		t.Helper()
		if st := s.State(ctx); st.Planned != planned || st.LeftOut != leftOut {
			t.Errorf("%s: %d planned, %d left out; want %d and %d", step, st.Planned, st.LeftOut, planned, leftOut)
		}
	}
	check("opened, as it was", 3, 4)
	scan()
	// the shot whole with its video, the second with its own; the wall and hut stay
	check("scanned", 2, 5)
	hut := contentOf(t, s, "hut.jpg")
	if _, err := s.LeaveOut(ctx, s.OutputDir(), []string{hut}, "why"); err != nil {
		t.Fatal(err)
	}
	check("another left out", 1, 6)
	if err := s.PutBack(ctx, s.OutputDir(), []string{jpg}, noPlaces, false); err != nil {
		t.Fatal(err)
	}
	check("the shot put back by its other half", 4, 3)
	if _, err := s.Copy(ctx, execute.Options{}); err != nil {
		t.Fatal(err)
	}
	if got := copiedNames(t, s); !slices.Equal(got, []string{"IMG_1.dng", "IMG_1.jpg", "IMG_1.mov", "one.jpg"}) {
		t.Errorf("the library holds %v, want the shot, its video and the wall", got)
	}
}

// A photo left out whose copy in a folder copied as is has no place in the plan
// yet would come from neither place: a copy waits for a scan, of no folder and
// with the photo's drive or file gone too, and the scan ends the wait.
func TestLeaveOutWaitsForThePhotoCopiedAsIs(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		// oldPlan is a plan that took the ordinary copy, as earlier versions
		// did; else a scan stopped before its plan found the one copied as is
		oldPlan bool
		gone    string // removed before the scan that ends the wait
	}{
		{"a stopped scan", false, ""},
		{"a stopped scan, the drive gone since", false, "."},
		{"a stopped scan, the file gone since", false, "walls/one.jpg"},
		{"an older plan", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, err := path.New().RealPath(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			s, scan := scanned(t, base, "trip/one.jpg", "walls/two.jpg")
			if err := s.UpdateSettings(ctx, s.OutputDir(), func(c *config.Settings) error {
				_, err := vfs.CopyAsIs(c, path.New(), filepath.Join(base, "walls"))
				return err
			}, noPlaces, false); err != nil {
				t.Fatal(err)
			}
			scan()
			exiftool := installtest.Exiftool(t)
			deps := workflow.Deps{Exiftool: func(context.Context) (string, error) { return exiftool, nil }, Location: noPlaces}
			same, err := os.ReadFile(filepath.Join(base, "trip", "one.jpg"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(base, "walls", "one.jpg"), same, 0o644); err != nil {
				t.Fatal(err)
			}
			if tc.oldPlan {
				scan()
				if _, err := s.DB().SQL.Exec(`UPDATE virtual_fs_entries SET file_id = (SELECT id FROM file_registry WHERE file_name = 'one.jpg' AND file_dir LIKE '%/trip')
					WHERE file_id = (SELECT id FROM file_registry WHERE file_name = 'one.jpg' AND file_dir LIKE '%/walls')`); err != nil {
					t.Fatal(err)
				}
			} else {
				stopping, stop := context.WithCancel(ctx)
				defer stop()
				halted := deps
				halted.Location = func(ctx context.Context) (*location.Resolver, error) {
					stop() // asked for as the plan begins
					return nil, ctx.Err()
				}
				if _, err := s.Scan(stopping, []string{base}, false, halted); err == nil {
					t.Fatal("the scan wasn't stopped")
				}
			}
			one := contentOf(t, s, "one.jpg")
			answer, err := s.LeaveOut(ctx, s.OutputDir(), []string{one}, "why")
			if err != nil || !slices.Equal(answer.AsIs, []string{one}) {
				t.Fatalf("LeaveOut = %+v, %v; want the photo to stay as is", answer, err)
			}
			if st := s.State(ctx); !st.RulesWait || st.CanCopy() {
				t.Errorf("rules wait %v, can copy %v; want a scan asked for", st.RulesWait, st.CanCopy())
			}
			if _, err := s.Copy(ctx, execute.Options{}); !errors.Is(err, ErrRulesWait) {
				t.Errorf("Copy = %v, want ErrRulesWait", err)
			}

			if tc.gone != "" {
				if err := os.RemoveAll(filepath.Join(base, filepath.FromSlash(tc.gone))); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.Scan(ctx, nil, false, deps); err != nil {
				t.Fatal(err)
			}
			if st := s.State(ctx); st.RulesWait || st.Planned != 2 || st.LeftOut != 0 {
				t.Errorf("after a scan of no folder: rules wait %v, %d planned, %d left out; want no, 2 and 0", st.RulesWait, st.Planned, st.LeftOut)
			}
			if tc.gone != "" {
				return
			}
			if _, err := s.Copy(ctx, execute.Options{}); err != nil {
				t.Fatal(err)
			}
			if got := libraryFiles(t, s); !slices.Equal(got, []string{"walls/one.jpg", "walls/two.jpg"}) {
				t.Errorf("the library holds %v, want walls whole", got)
			}
			if st := s.State(ctx); st.RulesWait {
				t.Error("once it is in the library a copy still waits for a scan")
			}
		})
	}
}

// copiedNames is the name of every file the library records as copied.
func copiedNames(t *testing.T, s *Session) (names []string) {
	t.Helper()
	if err := s.DB().SQL.Select(&names, `SELECT file_name FROM file_registry WHERE placed = 1 ORDER BY file_name`); err != nil {
		t.Fatal(err)
	}
	return names
}
