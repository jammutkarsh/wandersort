# Accepted risks

Findings from code audits that were looked at and accepted on purpose. An
audit (human or tool) should not report these again as new problems. If the
reason under one stops being true, update or delete the entry and treat it as
open.

Recorded 2026-09-25.

## One database backup, beside the library

`copy` and `admin db --reset` keep a single backup,
`.wandersort.db.zst`, in the library folder, overwritten each time. A logic
bug that damages rows will be backed up by the next `copy`, and a failed
drive takes the database and its backup together.

**Accepted because:** one backup covers the common cases (a crash, a restore
run by mistake, an unwanted reset) for now. Several generations, or a
second copy off the library drive, are the upgrade path when that stops
being enough.

## Download checksums come from the same host as the downloads

The exiftool archive and the location database are verified against a
SHA-256 manifest fetched from the same server. That catches a corrupted
download, not a tampered one: whoever controls the host controls what runs.
`extractTarZst` also joins archive entry names into the install folder
without rejecting `..`, and the manifest's file name is joined the same way;
both are only reachable through a tampered manifest or archive.

**Accepted because:** the hosts are the project's own. Build-time pinned
checksums or a signed manifest (an embedded ed25519 key) are the upgrade
path.

## `check` does not look for files the database doesn't know

`wandersort check` verifies every placed file and reports leftover `.copy-*`
temp files, but does not walk the library for files no row records (copied
in by hand, left after a reset).

**Accepted because:** files are not supposed to be copied into a library by
hand. A re-sync command is planned and will cover reconciling the folder
with the database.

## Duplicates are hashed again on every `add`

After `copy`, the duplicate cleanup forgets every other copy of a placed
file. A card imported again is therefore re-read in full on every
`add`, found to be duplicates, and forgotten again.

**Accepted because:** it costs time, never data, and keeping rows for files
that are not in the library contradicts "only what is in the library matters".

## Records follow the files, with no backup or limit

A row means a file that exists. The scanner's sweep (gone from a source),
`check` (gone from the library) and `copy`'s duplicate cleanup all forget
records the same way, through `db.Forget`, with no backup first and no limit
on how many go at once. Renaming or moving a folder inside the library by hand
makes its files look gone to `check`, and their records are forgotten.

**Accepted because:** the database mirrors what exists. A file with no record
was placed by hand; the library's folders are WanderSort's to manage, and
users are not expected to rename them.

## A re-plan discards the review draft before the new plan is saved

`vfs.Propose` removes `.wandersort.draft` before planning. If the re-plan
fails or is cancelled, the old plan stays in the database but the review
edits made against it are gone.

**Accepted because:** a re-plan means the user changed settings or added
files, and the plan is meant to be reviewed again afterwards.

## A missing photo can read as deleted when its drive can't be told apart

`copy` skips a photo whose original is missing, and a scan forgets the last
photos of an emptied folder, once `volume.Proven` says the drive that held them
is there. That is wrong when:

- two drives have one id (a cloned drive, two FAT cards with the same serial)
  and the other one is mounted at the same path: photos missing from it read as
  deleted;
- on Linux, a folder bind-mounted from the same filesystem is unmounted: the
  empty folder under it has the same id, and nothing says a mount was there;
- on macOS 13, iCloud offloads a photo: it leaves a placeholder of another name.

**Accepted because:** no original is touched, `copy` says how many files it
skipped and leaves them planned, and a scan with the photos there plans them
again. Telling these apart needs more recorded with each file than its volume.

## A file recorded without a volume id can go too early, or stay too long

A network share has no volume id, so nothing in its files' records says which
share they were on. A scan keeps them while the share is offline, except:

- when the scanned folder's own id can't be read during that scan;
- when the offline share was mounted inside another share;
- when its mount folder holds a file of the same name, seen on the drive: that
  folder's files are then taken for the drive's own.

The other way round, a file recorded before its drive's id could be read stays
planned if its whole folder was deleted, and every `copy` fails it. What takes
it off the list: start over (`ctrl+r`), or make an empty folder at that path,
ignore it and scan. A folder that isn't there can't be ignored.

**Accepted because:** no original is touched, and a scan with the share online
plans its files again. The rest needs an id for shares, and a new kind of id
would make files already recorded look new.
