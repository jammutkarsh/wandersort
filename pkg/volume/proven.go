package volume

// Proven is ForPath for a caller about to take a missing file for a deleted
// one: the id of the volume path is on, only where that id proves the very
// drive is there. "" is "can't be told", the answer to whatever isn't known.
func Proven(path string) string {
	// asked first, so a drive unplugged in between is caught by its id
	if !idProvesDrive(path) {
		return ""
	}
	return ForPath(path)
}

// fixedDrive is GetDriveType's DRIVE_FIXED.
const fixedDrive = 3

// windowsIDProves reports whether a volume GUID names the drive itself. For
// removable media, a card reader's included, it may name the reader, whatever
// card is in it.
func windowsIDProves(driveType uint32) bool { return driveType == fixedDrive }

// oneTreeFilesystems hold one tree under one UUID kept on the drive. btrfs and
// others with subvolumes don't: the folder one was mounted on has its UUID too.
var oneTreeFilesystems = map[string]bool{
	"ext2": true, "ext3": true, "ext4": true, "xfs": true, "f2fs": true, "jfs": true,
	"vfat": true, "exfat": true, "ntfs": true, "ntfs3": true, "fuseblk": true, "hfsplus": true,
}

// linuxIDProves reports whether m's filesystem UUID names all that is mounted
// there. A bind mount of a folder has the UUID of every other folder of it.
//
// ponytail: a bind mount that is gone can't be seen, so on its own filesystem
// it reads as the plain folder it was over; the scan would have to record it.
func linuxIDProves(m mount) bool { return m.root == "/" && oneTreeFilesystems[m.fstype] }
