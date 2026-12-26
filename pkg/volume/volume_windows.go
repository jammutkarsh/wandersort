//go:build windows

package volume

import (
	"fmt"
	"strings"

	"golang.org/x/sys/windows"
)

// classForPath is unimplemented on Windows (the IOCTL_STORAGE_QUERY_PROPERTY
// structs aren't in x/sys and there's no test machine); ClassUnknown's
// conservative budget fits.
func classForPath(string) (Class, error) { return ClassUnknown, nil }

// idProvesDrive reports whether the GUID of path's volume proves its drive is there.
func idProvesDrive(path string) bool {
	mountW, err := mountPoint(path)
	return err == nil && windowsIDProves(windows.GetDriveType(mountW))
}

// mountPoint returns the folder or drive letter path's volume is mounted on,
// with the trailing backslash volume calls need.
func mountPoint(path string) (*uint16, error) {
	pathW, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, fmt.Errorf("encode path %q: %w", path, err)
	}
	mount := make([]uint16, windows.MAX_PATH+1)
	if err := windows.GetVolumePathName(pathW, &mount[0], uint32(len(mount))); err != nil {
		return nil, fmt.Errorf("volume path for %q: %w", path, err)
	}
	mountStr := windows.UTF16ToString(mount)
	if !strings.HasSuffix(mountStr, `\`) {
		mountStr += `\`
	}
	mountW, err := windows.UTF16PtrFromString(mountStr)
	if err != nil {
		return nil, fmt.Errorf("encode mount %q: %w", mountStr, err)
	}
	return mountW, nil
}

// uuidForPath returns the GUID of path's volume (GetVolumePathName, then
// GetVolumeNameForVolumeMountPoint), matching other platforms' UUID shape.
func uuidForPath(path string) (string, error) {
	mountW, err := mountPoint(path)
	if err != nil {
		return "", err
	}

	// 50 UTF-16 chars fit `\\?\Volume{GUID}\` per the winapi contract
	guidPath := make([]uint16, 50)
	if err := windows.GetVolumeNameForVolumeMountPoint(mountW, &guidPath[0], uint32(len(guidPath))); err != nil {
		return "", fmt.Errorf("volume name for %q: %w", path, err)
	}

	s := windows.UTF16ToString(guidPath)
	lo, hi := strings.Index(s, "{"), strings.Index(s, "}")
	if lo < 0 || hi <= lo {
		return "", fmt.Errorf("unexpected volume GUID path %q", s)
	}
	return s[lo+1 : hi], nil
}

// Space returns the bytes available to the current user on the volume
// containing path, and the volume's total size.
func Space(path string) (free, total uint64, err error) {
	pathW, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, fmt.Errorf("encode path %q: %w", path, err)
	}
	var freeToCaller, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(pathW, &freeToCaller, &total, &totalFree); err != nil {
		return 0, 0, fmt.Errorf("free space for %q: %w", path, err)
	}
	return freeToCaller, total, nil
}
