# Privacy policy

This policy covers the WanderSort command-line program in this repository. It needs no account, shows no ads and sends no analytics, telemetry or crash reports. Your photos, videos, file names, folders and locations are never sent anywhere by WanderSort.

## What it reads

- The photo and video folders you name, and your library folder.
- Each file's contents, to fingerprint it (MD5 and SHA-256) and find duplicates.
- Each file's metadata, such as when and where it was taken (GPS) and the device that took it.

Place names are looked up in a database on your computer. Your source files are never changed or deleted.

## What it stores, and where

Everything stays on your computer, or on the drive you choose for your library.

| Where | What |
|---|---|
| Your library folder | Copies of your files; a database (`.wandersort.db`) with file paths, fingerprints, metadata, place names, your settings (including home town, if set) and the folder plan; backups of that database; your unapplied edits |
| `.wandersort` in your home folder | The place-name database, ExifTool, the last 20 run logs and their failure pages, and the list of libraries and folders used |
| Your cache folder, `wandersort` | When WanderSort last checked for a new release |
| Your temporary folder, `wandersort-previews` | Copies of files you peek at while organising |

Logs can contain file and folder paths.

## Network connections

WanderSort connects to the internet only for these. None of them carries anything about your files.

| Host | Why | When |
|---|---|---|
| `locationdb.utkarshchourasia.in` | Download the place-name database | When it is missing |
| `wandersort.app` (`wandersort.utkarshchourasia.in` in 0.3.0-beta and earlier) | Download ExifTool | When no recent enough copy is found |
| `wandersort.app` | Check for a new release (versions after 0.3.0-beta) | At most once a day, when run in a terminal without `--json` |

Set the environment variable `WANDERSORT_NO_UPDATE_CHECK` to any value to turn the release check off. Downloads use HTTPS and are checked against published checksums.

These hosts are served by Cloudflare, which, as with any web request, receives your IP address, the time of the request and the program making it, and handles them under [its own privacy policy](https://www.cloudflare.com/privacypolicy/). They are used only to deliver the files and keep the service running, and are not used to identify you.

Installing or updating through GitHub or a package manager connects to those services, under their policies.

## Sharing

WanderSort shares nothing by itself. `wandersort admin report` writes a zip file on your computer for a bug report. It holds recent logs and error details, and your database if you ask for it, which includes paths and locations. Read it before you attach it anywhere: a public issue is public.

## Keeping and deleting

Data is kept until you delete it; logs older than the last 20 are removed automatically.

- `wandersort admin clear` deletes the preview copies.
- `wandersort admin db --reset` empties a library's records and keeps a backup of them.
- To remove everything, uninstall WanderSort, then delete `.wandersort` in your home folder, the `wandersort` cache folder, `wandersort-previews` in your temporary folder, and the files whose names start with `.wandersort` in each library folder. Your copied photos stay.

## Security

Data is protected by your computer's own accounts and file permissions. WanderSort does not encrypt its database or logs.

## Changes and contact

Changes to this policy are made in this file, and its history shows them. Questions: [open an issue](https://github.com/jammutkarsh/wandersort/issues).
