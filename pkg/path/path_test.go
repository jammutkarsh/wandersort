package path

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/pathologize"
)

func TestPathUtil_ExpandPath(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("cannot determine home dir: %v", err)
	}

	pu := &Resolver{HomeDir: home}

	tests := []struct {
		input string
		want  string
	}{
		{"~/Photos", filepath.Join(home, "Photos")},
		{"~/Photos/2023/trip", filepath.Join(home, "Photos/2023/trip")},
		{"/absolute/path", "/absolute/path"},
		{"relative/path", "relative/path"},
		{"~", home},                    // bare ~ is the home dir itself
		{"~notauser/x", "~notauser/x"}, // ~ only expands as a whole segment
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := pu.ExpandPath(tt.input)
			if got != tt.want {
				t.Errorf("ExpandPath(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestPathUtil_ContractPath(t *testing.T) {
	pu := &Resolver{HomeDir: filepath.FromSlash("/home/testuser")}

	tests := []struct {
		input string
		want  string
	}{
		{"/home/testuser/Photos/2023", "~/Photos/2023"},
		{"/home/testuser", "~"},
		{"/other/path", "/other/path"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := pu.RelativeToHome(filepath.FromSlash(tt.input))
			if want := filepath.FromSlash(tt.want); got != want {
				t.Errorf("ContractPath(%q) = %q, want %q", tt.input, got, want)
			}
		})
	}
}

func TestSanitizeSegment(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"Goa Trip 2024", "Goa-Trip-2024"},
		{"Springfield, Illinois", "Springfield-Illinois"},
		{"a/b\\c:d", "a-b-c-d"},
		{"a---b", "a-b"},
		{"  .leading-and-trailing._  ", "leading-and-trailing"},
		{"", "-"},
		{",,,", "-"},
		{`Why? "Best" <day> | *ever*`, "Why-Best-day-ever"},
		{"tab\there\x01", "tab-here"},
		{"CON", "CON_"},
		{"nul", "nul_"},
		{"Console", "Console"},
		{"COM¹", "COM¹_"},
		{strings.Repeat("a", 300), strings.Repeat("a", 255)},
		{strings.Repeat("é", 200), strings.Repeat("é", 127)},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			if got := SanitizeSegment(tt.in); got != tt.want {
				t.Errorf("SanitizeSegment(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// One folder typed in another case or Unicode form must resolve to one path,
// or a second scan records its files a second time.
func TestRealPathUsesTheOnDiskSpelling(t *testing.T) {
	tests := []struct {
		name, onDisk, typed string
	}{
		{"case", "Photos", "photos"},
		{"unicode form", "Café", "Café"},
	}
	r := New()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := t.TempDir()
			if err := os.MkdirAll(filepath.Join(base, tt.onDisk, "sub"), 0o755); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(base, tt.typed)); err != nil {
				t.Skipf("this volume tells %q and %q apart", tt.onDisk, tt.typed)
			}
			want, err := r.RealPath(filepath.Join(base, tt.onDisk, "sub"))
			if err != nil {
				t.Fatal(err)
			}
			got, err := r.RealPath(filepath.Join(base, tt.typed, "sub"))
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("RealPath(%q) = %q, want %q", tt.typed, got, want)
			}
		})
	}
}

func TestSanitizeFileName(t *testing.T) {
	long := strings.Repeat("a", 300) + ".JPG"
	tests := []struct {
		name, in, want string
	}{
		{"camera name unchanged", "IMG_0001.HEIC", "IMG_0001.HEIC"},
		{"spaces and dots kept", "Goa trip v1.2.jpg", "Goa trip v1.2.jpg"},
		{"refused characters", `a:b?c*"d"<e>|f.jpg`, "a-b-c--d--e--f.jpg"},
		{"control characters", "a\x01b.jpg", "a-b.jpg"},
		{"trailing dots and spaces in the stem", "photo. .jpg", "photo.jpg"},
		{"reserved stem", "con.jpg", "con_.jpg"},
		{"reserved with a longer stem is fine", "cone.jpg", "cone.jpg"},
		{"reserved with a superscript digit", "lpt³.jpg", "lpt³_.jpg"},
		{"long stem leaves room for _N", long, strings.Repeat("a", 255-4-8) + ".JPG"},
		{"empty stem", ".jpg", "-.jpg"},
		{"copy temp prefix escaped", ".copy-a1b2.jpg", "_.copy-a1b2.jpg"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SanitizeFileName(tt.in); got != tt.want {
				t.Errorf("SanitizeFileName(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// Every name we make must work on Windows, exFAT and a Mac alike: pathologize,
// which knows their rules by itself, has to find nothing left to clean. Leading
// spaces, which it also refuses, are left out: every library filesystem takes them.
func TestCleanedNamesWorkOnEverySystem(t *testing.T) {
	pieces := []string{
		"", "CON", "aux", "NUL", "COM1", "com¹", "LPT9", "lpt³", "COM0", "CONIN$", "conout$",
		".", " ", "_", "-", ",", ":", "?", "\\", "\x01", "\xff", ".copy-", "é", "😀", "IMG_0001", ".jpg", ".tar.gz",
		strings.Repeat("a", 240), strings.Repeat("é", 125),
	}
	for name, clean := range map[string]func(string) string{"file": SanitizeFileName, "folder": SanitizeSegment} {
		t.Run(name, func(t *testing.T) {
			for _, a := range pieces {
				for _, b := range pieces {
					for _, c := range pieces {
						in := strings.TrimLeft(a+b+c, " ")
						if got := clean(in); !pathologize.IsClean(got) {
							t.Errorf("%q became %q, which some system refuses: %q would do", in, got, pathologize.Clean(got))
						}
					}
				}
			}
		})
	}
}

// rootDir is the filesystem root as a slash path: / here, C:/ on Windows.
var rootDir = filepath.ToSlash(filepath.VolumeName(os.TempDir()) + string(filepath.Separator))

func TestOverlaps(t *testing.T) {
	tests := []struct {
		name string
		a, b string
		want bool
	}{
		{"equal", "/photos", "/photos", true},
		{"child", "/photos", "/photos/sub", true},
		{"parent", "/photos/sub", "/photos", true},
		{"sibling", "/photos", "/videos", false},
		{"prefix but not nested", "/photos", "/photos2", false},
		{"root holds everything", rootDir, rootDir + "photos", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Overlaps(filepath.FromSlash(tt.a), filepath.FromSlash(tt.b)); got != tt.want {
				t.Errorf("Overlaps(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
			}
		})
	}
}

func TestReduceRoots_FilterDuplicatePaths(t *testing.T) {
	root := t.TempDir()
	child := filepath.Join(root, "child")
	grandChild := filepath.Join(child, "grand")
	if err := os.MkdirAll(grandChild, 0o755); err != nil {
		t.Fatal(err)
	}

	otherRoot := t.TempDir()

	r := New()

	resolvedRoot, err := r.RealPath(root)
	if err != nil {
		t.Fatal(err)
	}
	resolvedOtherRoot, err := r.RealPath(otherRoot)
	if err != nil {
		t.Fatal(err)
	}

	paths, err := ReduceRoots(r, []string{
		grandChild,
		root,
		child,
		root + string(filepath.Separator), // Duplicate with trailing separator
		otherRoot,
	})
	if err != nil {
		t.Fatal(err)
	}

	if len(paths) != 2 {
		t.Fatalf("expected 2 roots, got %d: %v", len(paths), paths)
	}

	have := map[string]bool{}
	for _, p := range paths {
		have[p] = true
	}

	if !have[resolvedRoot] || !have[resolvedOtherRoot] {
		t.Fatalf("missing expected roots, got: %v", paths)
	}
}

// A sibling whose name extends the root's with a character that sorts before
// the separator ("a b" < "a/") lands between a root and its child after the
// sort; the child must still be pruned.
func TestReduceRoots_PrunesChildPastSiblingThatSortsBetween(t *testing.T) {
	base := t.TempDir()
	for _, d := range []string{"a/c", "a b", "a-x"} {
		if err := os.MkdirAll(filepath.Join(base, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r := New()
	resolved, err := r.RealPath(base)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ReduceRoots(r, []string{
		filepath.Join(base, "a"), filepath.Join(base, "a b"),
		filepath.Join(base, "a-x"), filepath.Join(base, "a", "c"),
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		filepath.Join(resolved, "a"), filepath.Join(resolved, "a b"), filepath.Join(resolved, "a-x"),
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("ReduceRoots = %v, want %v", got, want)
	}
}

// A root is pruned only when the scan of the one above reaches it: a scan
// skips hidden folders, and a whole drive ("/", `D:\`) is a root like any other.
func TestWalkReaches(t *testing.T) {
	tests := []struct {
		root, dir string
		want      bool
	}{
		{"/a", "/a/b", true},
		{"/a", "/a/.b", false},
		{"/a", "/a/.b/c", false},
		{"/a/.b", "/a/.b/c", true},
		{"/a", "/a", false},
		{"/a", "/ab", false},
		{"/", "/a", true},
		{"/", "/.x", false},
		{"/", "/a/.x", false},
	}
	for _, tt := range tests {
		if got := walkReaches(filepath.FromSlash(tt.root), filepath.FromSlash(tt.dir)); got != tt.want {
			t.Errorf("walkReaches(%q, %q) = %v, want %v", tt.root, tt.dir, got, tt.want)
		}
	}
}

func TestReduceRoots_ErrorCases(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T) []string
	}{
		{
			name: "nonexistent path",
			setup: func(t *testing.T) []string {
				return []string{"/definitely/not/a/real/path"}
			},
		},
		{
			name: "file path instead of directory",
			setup: func(t *testing.T) []string {
				root := t.TempDir()
				file := filepath.Join(root, "note.txt")
				if err := os.WriteFile(file, []byte("not a directory"), 0o644); err != nil {
					t.Fatalf("failed to create test file: %v", err)
				}
				return []string{file}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := New()
			_, err := ReduceRoots(r, tt.setup(t))
			if err == nil {
				t.Fatal("expected error, got nil")
			}
		})
	}
}

func TestSplitWords(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		escapes bool
		want    []string
	}{
		{"escaped space", `/a/My\ Photos `, true, []string{"/a/My Photos"}},
		{"two escaped", `/a/b\ c /d/e`, true, []string{"/a/b c", "/d/e"}},
		{"single quotes", `'/a/b c' '/d'`, true, []string{"/a/b c", "/d"}},
		{"double quotes", `"C:\Users\Me\My Photos"`, false, []string{`C:\Users\Me\My Photos`}},
		{"windows backslashes kept", `C:\Photos`, false, []string{`C:\Photos`}},
		{"backslash literal inside single quotes", `'a\b'`, true, []string{`a\b`}},
		{"empty", `  `, true, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := splitWords(tt.in, tt.escapes); !slices.Equal(got, tt.want) {
				t.Errorf("splitWords(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestResolver_Dropped(t *testing.T) {
	dir := t.TempDir()
	spaced := filepath.Join(dir, "My Photos")
	if err := os.Mkdir(spaced, 0o755); err != nil {
		t.Fatal(err)
	}
	r := &Resolver{HomeDir: dir}

	if got := r.Dropped(spaced); !slices.Equal(got, []string{spaced}) {
		t.Errorf("real path with a space = %q, want it whole", got)
	}
	if got := r.Dropped("'" + spaced + "' "); !slices.Equal(got, []string{spaced}) {
		t.Errorf("quoted = %q", got)
	}
	if got := r.Dropped("~/My Photos"); !slices.Equal(got, []string{spaced}) {
		t.Errorf("home-relative = %q", got)
	}
	if got := r.Dropped("  "); got != nil {
		t.Errorf("blank = %q, want nil", got)
	}
}
