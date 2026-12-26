// Package volume resolves volume UUIDs and storage classes for paths, so files
// on external drives can be re-anchored when the drive remounts elsewhere.
package volume

// ForPath returns the UUID of the volume containing path, or "" when it can't
// be resolved. It looks afresh every time, as the drive at a path can change,
// and may start a process: ask it per drive, not per file.
func ForPath(path string) string {
	id, err := uuidForPath(path)
	if err != nil {
		return ""
	}
	return id
}
