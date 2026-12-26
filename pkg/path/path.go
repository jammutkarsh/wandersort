package path

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

type Resolver struct {
	HomeDir string
}

func New() *Resolver {
	home, _ := os.UserHomeDir()
	return &Resolver{HomeDir: home}
}

func (r *Resolver) IsDirectory(path string) (bool, error) {
	if p, err := r.RealPath(path); err != nil {
		return false, err
	} else {
		path = p
	}
	fileInfo, err := os.Stat(path)
	if err != nil {
		return false, fmt.Errorf("stat %q: %w", path, err)
	}
	return fileInfo.IsDir(), nil
}

// RealPath resolves symlinks and returns the canonical absolute path of p
func (r *Resolver) RealPath(p string) (string, error) {
	p = r.ExpandPath(p)
	resolved, err := filepath.EvalSymlinks(p)
	if errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%s: %w", p, fs.ErrNotExist)
	}
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", p, err)
	}
	absPath, err := filepath.Abs(resolved)
	if err != nil {
		return "", fmt.Errorf("abs %q: %w", resolved, err)
	}
	return onDiskSpelling(absPath), nil
}

// RealOrPlanned is RealPath of a path whose last parts may not exist yet.
func (r *Resolver) RealOrPlanned(p string) (string, error) {
	p = r.ExpandPath(p)
	real, err := r.RealPath(p)
	parent := filepath.Dir(p)
	if !errors.Is(err, fs.ErrNotExist) || parent == p {
		return real, err
	}
	if real, err = r.RealOrPlanned(parent); err != nil {
		return "", err
	}
	return filepath.Join(real, filepath.Base(p)), nil
}

// onDiskSpelling respells each component of the absolute path p as its folder
// lists it: on a case- or normalization-insensitive volume (APFS, NTFS) a
// folder typed as "photos" or in decomposed Unicode is still one folder, so it
// must be one path. A folder that can't be listed keeps the typed name.
func onDiskSpelling(p string) string {
	vol := filepath.VolumeName(p)
	sep := string(filepath.Separator)
	out := vol + sep
	for name := range strings.SplitSeq(strings.TrimPrefix(p[len(vol):], sep), sep) {
		if name != "" {
			out = filepath.Join(out, listedName(out, name))
		}
	}
	return out
}

// listedName is name as dir lists it: itself when listed exactly, else the
// listed entry that folds to it and is the same file.
func listedName(dir, name string) string {
	f, err := os.Open(dir)
	if err != nil {
		return name
	}
	names, err := f.Readdirnames(-1)
	f.Close()
	if err != nil || slices.Contains(names, name) {
		return name
	}
	typed, err := os.Lstat(filepath.Join(dir, name))
	if err != nil {
		return name
	}
	key := norm.NFC.String(name)
	for _, n := range names {
		if !strings.EqualFold(norm.NFC.String(n), key) {
			continue
		}
		if st, err := os.Lstat(filepath.Join(dir, n)); err == nil && os.SameFile(st, typed) {
			return n
		}
	}
	return name
}

// ExpandPath expands a leading "~" or "~/" to the user's home directory.
// Non-home-relative paths are returned unchanged
func (r *Resolver) ExpandPath(path string) string {
	if path == "~" {
		return r.HomeDir
	}
	if strings.HasPrefix(path, "~/") || strings.HasPrefix(path, "~\\") {
		return filepath.Join(r.HomeDir, path[2:])
	}
	return path
}

// Dropped is the paths in text a terminal received from a drag-and-drop or a
// paste: quoted ('…', "…") or backslash-escaped, one or several, "~" expanded.
// Text that is already a real path stays one path, spaces and all.
func (r *Resolver) Dropped(text string) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if _, err := os.Stat(r.ExpandPath(text)); err == nil {
		return []string{r.ExpandPath(text)}
	}
	words := splitWords(text, runtime.GOOS != "windows")
	for i, w := range words {
		words[i] = r.ExpandPath(w)
	}
	return words
}

// splitWords splits text on unquoted spaces, dropping the quotes. With
// backslashEscapes, "\x" is a literal x (a dropped "My\ Photos"); without,
// backslashes are path separators and stay.
func splitWords(text string, backslashEscapes bool) []string {
	var words []string
	var cur strings.Builder
	var quote rune
	inWord := false
	escaped := false
	for _, c := range text {
		switch {
		case escaped:
			cur.WriteRune(c)
			escaped = false
		case c == '\\' && backslashEscapes && quote != '\'':
			escaped, inWord = true, true
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				cur.WriteRune(c)
			}
		case c == '\'' || c == '"':
			quote, inWord = c, true
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(c)
			inWord = true
		}
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words
}

// RelativeToHome converts an absolute path to
// a path relative wrt user's home directory if it is under the home directory
func (r *Resolver) RelativeToHome(path string) string {
	cleanPath := filepath.Clean(path)
	home := filepath.Clean(r.HomeDir)

	if cleanPath == home {
		return "~"
	}
	prefix := home + string(filepath.Separator)
	if strings.HasPrefix(cleanPath, prefix) {
		suffix := strings.TrimPrefix(cleanPath, home)
		return "~" + suffix
	}

	return path
}

// Friendly shows a folder to someone who never uses a terminal: "Pictures/x,
// in your home folder" rather than "~/Pictures/x"; outside home, the full path.
func (r *Resolver) Friendly(path string) string {
	rel := r.RelativeToHome(path)
	switch {
	case rel == "~":
		return "your home folder"
	case strings.HasPrefix(rel, "~"+string(filepath.Separator)):
		return rel[2:] + ", in your home folder"
	}
	return rel
}

// SanitizeSegment makes a derived value safe as one path segment on every
// filesystem a library may sit on (exFAT and NTFS refuse more than APFS).
func SanitizeSegment(seg string) string {
	// commas are fine in a name a person is *choosing* (geocode results, a
	// rename dropdown) — just not once picked, so strip them here.
	seg = strings.Map(func(r rune) rune {
		switch {
		case r == ' ', r == ',', unportable(r):
			return '-'
		}
		return r
	}, seg)
	for strings.Contains(seg, "--") {
		seg = strings.ReplaceAll(seg, "--", "-")
	}
	seg = strings.Trim(truncate(strings.Trim(seg, " ._-"), maxNameBytes), " ._-")
	if seg == "" {
		return "-"
	}
	return strings.TrimRight(truncate(unreserve(seg), maxNameBytes), " .")
}

// SanitizeFileName makes a file name safe on every library filesystem, keeping
// spaces, dots and case, and leaves room for the extension and a _N suffix.
func SanitizeFileName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unportable(r) {
			return '-'
		}
		return r
	}, name)
	name = strings.TrimRight(name, " .") // Windows drops them, so refuses the name
	ext := filepath.Ext(name)
	if len(ext) > maxExtBytes {
		ext = ""
	}
	stem := strings.TrimRight(strings.TrimSuffix(name, ext), " .")
	if strings.HasPrefix(stem, copyTempPrefix) {
		stem = copyTempEscape + stem
	}
	stem = strings.TrimRight(truncate(unreserve(stem), maxNameBytes-len(ext)-suffixRoom), " .")
	if stem == "" {
		stem = "-"
	}
	return stem + ext
}

const (
	// maxNameBytes: 255 bytes (ext4/APFS) or 255 UTF-16 units (exFAT/NTFS),
	// which any 255-byte UTF-8 name fits
	maxNameBytes = 255
	// suffixRoom is what a collision suffix may add to a file name: "_" and
	// up to seven digits.
	suffixRoom = 8
	// maxExtBytes bounds what counts as an extension rather than a stem
	// that happens to hold a dot.
	maxExtBytes = 16
	// copyTempPrefix mirrors atomicfile.CopyPrefix (neither package may import
	// the other): check reports a file starting with it as a leftover copy.
	copyTempPrefix = ".copy-"
	// copyTempEscape goes before a name that would start with copyTempPrefix.
	copyTempEscape = "_"
)

// unportable reports whether some library filesystem refuses r in a name.
func unportable(r rune) bool {
	switch r {
	case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
		return true
	}
	return r < 0x20 || r == 0x7f
}

// truncate cuts s to at most n bytes without splitting a character.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// unreserve suffixes a name Windows reserves for a device (CON, NUL, COM1…),
// which it refuses as a file or folder name with or without an extension. It
// reads the superscripts ¹, ² and ³ as digits.
func unreserve(name string) string {
	stem := strings.ToUpper(name)
	if i := strings.IndexByte(stem, '.'); i >= 0 {
		stem = stem[:i]
	}
	stem = strings.TrimRight(stem, " ") // "CON .tar.gz" is CON too
	switch stem {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$",
		"COM0", "COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9", "COM¹", "COM²", "COM³",
		"LPT0", "LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9", "LPT¹", "LPT²", "LPT³":
		i := len(stem)
		return name[:i] + "_" + name[i:]
	}
	return name
}

// Overlaps reports whether a and b name the same directory or one is nested
// inside the other. Both must already be canonical absolute paths
func Overlaps(a, b string) bool {
	sep := string(filepath.Separator)
	// trimming the separator first makes a root ("/", `C:\`) the prefix of every path on it
	return a == b ||
		strings.HasPrefix(b, strings.TrimSuffix(a, sep)+sep) ||
		strings.HasPrefix(a, strings.TrimSuffix(b, sep)+sep)
}

// ErrNotDirectory refuses a root that is a file.
var ErrNotDirectory = errors.New("path is not a directory")

// ReduceRoots canonicalizes paths, checks they are directories, deduplicates,
// and drops any nested under another, unless a hidden folder lies between them:
// a scan skips those, so only a root of its own reaches it.
func ReduceRoots(r *Resolver, paths []string) ([]string, error) {
	canonicalSet := make(map[string]struct{}, len(paths))

	for _, p := range paths {
		cleaned := filepath.Clean(p)
		resolved, err := r.RealPath(cleaned)
		if err != nil {
			return nil, err
		}

		isDir, err := r.IsDirectory(resolved)
		if err != nil {
			return nil, err
		}
		if !isDir {
			return nil, fmt.Errorf("%w: %s", ErrNotDirectory, resolved)
		}

		canonicalSet[resolved] = struct{}{}
	}

	canonicalPaths := make([]string, 0, len(canonicalSet))
	for p := range canonicalSet {
		canonicalPaths = append(canonicalPaths, p)
	}
	sort.Strings(canonicalPaths)

	// check every accepted root, not just the last: a lex sort puts "/a b"
	// between "/a" and "/a/c"
	effectivePaths := make([]string, 0, len(canonicalPaths))
	for _, candidate := range canonicalPaths {
		nested := false
		for _, root := range effectivePaths {
			if walkReaches(root, candidate) {
				nested = true
				break
			}
		}
		if !nested {
			effectivePaths = append(effectivePaths, candidate)
		}
	}

	return effectivePaths, nil
}

// walkReaches reports whether a scan of root walks dir: dir is below it, with no
// hidden folder on the way. Both paths must already be canonical.
func walkReaches(root, dir string) bool {
	sep := string(filepath.Separator)
	// a whole drive ("/", `D:\`) already ends in the separator
	below, ok := strings.CutPrefix(dir, strings.TrimSuffix(root, sep)+sep)
	return ok && below != "" && !strings.HasPrefix(below, ".") && !strings.Contains(below, sep+".")
}
