package volume

import (
	"strconv"
	"strings"
)

// mount is one line of Linux's /proc/self/mountinfo. It is read by Linux only,
// but parsed here so its rules are tested everywhere.
type mount struct {
	device, fstype string
	point          string
	root           string // the folder of the filesystem mounted; "/" is all of it
}

// mountFor finds the mount holding path in mountinfo: the longest mount point
// covering it, and of two on one folder the later one, which is on top.
func mountFor(mountinfo, path string) (mount, bool) {
	var best mount
	found := false
	for line := range strings.SplitSeq(mountinfo, "\n") {
		// "36 35 98:0 /root /point options [tags…] - fstype device options"
		before, after, ok := strings.Cut(line, " - ")
		fields, fs := strings.Fields(before), strings.Fields(after)
		if !ok || len(fields) < 5 || len(fs) < 2 {
			continue
		}
		m := mount{device: fs[1], fstype: fs[0], point: unescapeMount(fields[4]), root: unescapeMount(fields[3])}
		if coversPath(m.point, path) && (!found || len(m.point) >= len(best.point)) {
			best, found = m, true
		}
	}
	return best, found
}

// coversPath reports whether mount is "/", equal to path, or an ancestor of it
func coversPath(mount, path string) bool {
	return mount == "/" || mount == path || strings.HasPrefix(path, mount+"/")
}

// unescapeMount decodes the octal escapes /proc/self/mounts uses for
// whitespace in mount points (e.g. "\040" for a space)
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if code, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(code))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
