package volume

import "testing"

// Two drives mounted on one folder: the later one is on top, and what a path
// there is on. A tag or a space in a name doesn't shift the fields.
func TestMountForTakesTheMountOnTop(t *testing.T) {
	const mountinfo = `22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw
40 22 0:35 / /media/card rw shared:5 master:2 - autofs systemd-1 rw
41 40 8:17 / /media/card rw - vfat /dev/sdb1 rw
42 22 0:40 /@photos /home/me/my\040photos rw - btrfs /dev/sdc1 rw
`
	for path, want := range map[string]mount{
		"/media/card/DCIM":      {device: "/dev/sdb1", fstype: "vfat", point: "/media/card", root: "/"},
		"/media/card2":          {device: "/dev/sda1", fstype: "ext4", point: "/", root: "/"},
		"/home/me/my photos/06": {device: "/dev/sdc1", fstype: "btrfs", point: "/home/me/my photos", root: "/@photos"},
	} {
		if got, ok := mountFor(mountinfo, path); !ok || got != want {
			t.Errorf("mountFor(%q) = %+v, %v; want %+v", path, got, ok, want)
		}
	}
	if got, ok := mountFor("", "/media/card"); ok {
		t.Errorf("mountFor of no mounts = %+v, want none", got)
	}
}

// An id that may be shared by an unmounted folder proves nothing.
func TestLinuxIDProvesOnlyAWholeOneTreeFilesystem(t *testing.T) {
	for _, tc := range []struct {
		name string
		m    mount
		want bool
	}{
		{"a disk", mount{fstype: "ext4", root: "/"}, true},
		{"a card", mount{fstype: "vfat", root: "/"}, true},
		{"a btrfs subvolume", mount{fstype: "btrfs", root: "/@photos"}, false},
		{"the btrfs folder one was mounted on", mount{fstype: "btrfs", root: "/"}, false},
		{"a bind mount of a folder", mount{fstype: "ext4", root: "/data/photos"}, false},
		{"a filesystem not known", mount{fstype: "bcachefs", root: "/"}, false},
	} {
		if got := linuxIDProves(tc.m); got != tc.want {
			t.Errorf("%s: proves = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Every GetDriveType answer but a fixed drive, a card reader's most of all.
func TestWindowsIDProvesOnlyAFixedDrive(t *testing.T) {
	for driveType, name := range []string{"unknown", "no root folder", "removable", "fixed", "remote", "CD-ROM", "RAM disk"} {
		if got, want := windowsIDProves(uint32(driveType)), name == "fixed"; got != want {
			t.Errorf("%s: proves = %v, want %v", name, got, want)
		}
	}
}
