# E2E QA Checklist

Manual checks, easiest first. `[H]` = human, `[A]` = agent. One line each: **command → expected**.
Run the binary with `HOME` pointed at a scratch folder: `--output-path` becomes the default library.

## 1. Smoke & help

1. `[H]` `wandersort --help` → styled help listing add, organise, copy, check, admin; exit 0.
2. `[A]` `wandersort bogus-cmd` → unknown-command error, non-zero exit.
3. `[A]` `wandersort add --help` → shows `--paths/-p` and `--force`; no `--workers`.
4. `[A]` bare `wandersort --plain` (or piped stderr) → prints help instead of opening the app.

## 2. Settings & dependencies

4a. `[H]` `shift+tab` (hinted on the top line) or a click on a tab cycles Add → Organise → Copy → Settings, skipping tabs with nothing to do; the mouse wheel moves like ↑/↓. A click on any key hint in a footer or on a numbered choice, a settings row, an Organise row or a button presses it; a click on the open `?` list closes it. The top line, every screen's body and its footer start at the same left margin, and right-hand numbers end at the same right margin.

5. `[H]` first-ever `wandersort` → getting-ready screen downloads exiftool and the locationDB with progress bars, then opens the Add tab; no setup questions come first.
6. `[H]` dependencies already on disk → getting ready shows for a moment (`✓ found`), then the tabs; the last library opens without asking.
6a. `[H]` network blocked (`HTTPS_PROXY=http://127.0.0.1:9`) → each failed dependency named, "Try switching to a better network", 10 s countdown, `enter` retries now; after try 3 any key quits with exit 1; the next launch tries 3 more times.
7. `[H]` Settings → typing a town name lists full `<city>, <state>, <country>` names, never two identical rows; the saved choice resolves to the right city on the next scan.
8. `[H]` Settings → Folder layout → layouts are plain rows (no numbers), ↑↓ enter or a click picks one, the example tree follows the option under the cursor; `Custom…` adds the "Which folders inside each month?" step with Day, Place, Camera, Portrait or landscape, Photo or video; `ctrl+b` goes back a step.
9c. `[H]` Settings → Extra options → "Skip folders", "No home town folder", "One folder per trip" each sit on one row with equal-width yes/no buttons at the same right edge; ↑/↓ move between the three rows without changing any answer and ←/→ set yes/no on the focused one; the focused one's description is above the footer; the example shows only in the side panel (terminal ≥ 100 columns) and a narrower screen has none; a click on any button (even a question not in focus) picks that side, the example updates, and the form stays on screen; every example is the same made-up August, as folders without files, under the saved layout and the answers on screen: "Skip folders" no adds camera, orientation and photo/video folders; "No home town folder" no adds a home town folder (or a stand-in town when Home is not set); "One folder per trip" no splits each trip into one folder per day. "No home town folder" changes nothing in a layout without Place, nor "One folder per trip" in one without Day.
9. `[H]` Settings with a library open → a list of answers (the library as "<folder>, in your home folder", the layout by its folders, e.g. "Year › Month › Day › Place", "Extra options 2 of 3 on"); enter changes one row and returns to the list with "Saved"; `esc save` saves what's on screen without asking; Extra options shows its three questions under one heading, no "1)" title, answers read "One folder per trip yes"; a changed setting re-plans at once, an unchanged save re-plans nothing and keeps review edits; `ctrl+c` leaves without saving.
9a. `[H]` Settings → Library folder → an empty folder starts a new library with the same settings and nothing planned (Settings says "Saved.", Add says "Now using the library <folder>" and drops the old library's scan results, keeping the folders listed); a folder WanderSort organised opens with its own; the old library is untouched and opens again when chosen.
9b. Add tab folder rules, one check each:
9b.1. `[H]` the Add tab has one list under "Add photos from" and no other titles; `?` lists `ctrl+t`, `ctrl+x`, a group for a folder in the list (↑↓ select a folder; `ctrl+t` then enter; `ctrl+x`; esc) and a Colours group: green add, blue copy as is ("into a top folder of the same name, subfolders kept"), violet ignore, each line in its colour; at 120 and 173 columns no line of it is cut.
9b.2. `[H]` `ctrl+t` cycles Add → Copy as is → Ignore → Add: the prompt and placeholder take the mode's colour, the footer names the next mode and enter names the current one.
9b.3. `[H]` Copy as is a folder → it is listed blue with `→ <its name>/` at once: the library's top folder takes the added folder's name, cleaned as Organise cleans names (spaces become `-`, so `My walls` goes to `My-walls/`); a folder named like a year or "Unsorted" is refused under the input.
9b.4. `[H]` Ignore a folder → it is listed violet with `ignored`; its photos leave Organise at once, with the folders that held nothing else, and Organise edits stay (no re-plan); stop ignoring it → they are back, edits included.
9b.5. `[H]` add a folder listed as copy as is again in Add mode → its entry turns green where it stands and loses `→ <name>/`; one folder never shows twice.
9b.6. `[H]` on an empty line ↑ selects the newest entry in the list itself: only that row shows `❯`, highlighted in its mode's colour, and the input row is empty with no `❯`; ↑/↓ move the selection, ↑ past the oldest fills the input with recent folders (the input gets its `❯` back, nothing selected), and ↓ past the newest returns to the input; nothing in the list moves.
9b.7. `[H]` on a selected entry the footer names `ctrl+x` by its mode (`remove`, `stop copying as is`, `stop ignoring`); `ctrl+t` recolours the row as a preview (a preview of copy as is on a folder not copied as is yet is just the row in blue, no `→`) and the footer shows `enter save`; moving away, `esc` or typing drops the preview, enter saves it where it stands; `ctrl+x` removes the entry, deleting a rule; `esc` returns to the input without arming quit; typing a letter returns to the input with it typed; a click on an entry selects it.
9b.8. `[H]` enter on an empty line scans the Add folders and the folders made copy as is, or added again as copy as is, in this session; a copy-as-is folder's files land in `<its name>/` at the library's top with their subfolders, and Organise shows that folder like any other (rename, undo).
9b.9. `[H]` with files to copy and Organise edits waiting, make a scanned folder copy as is → saved at once, no question; Organise keeps the edits and its folders; To copy says "(scan first: not sorted by the folder rules yet)", the Copy tab is skipped, and `wandersort copy` refuses ("the files aren't sorted by the folder rules yet").
9b.9.1. `[H]` then enter on the empty line → asks "Start your Organise edits over?"; cancel → nothing scans, the edits stay; go ahead → scans under "Sorting your files again"; Organise shows the folder at the top as `<its name>/`, and Copy is back. The same after a relaunch before the scan, with no folder listed.
9b.9.2. `[H]` make a scanned folder copy as is, then remove that rule before scanning → Copy is usable again without a scan.
9b.9.3. `[H]` copy with a file that fails (its drive unplugged midway), make that file's folder copy as is, scan, plug the drive back and copy → the file lands in `<its name>/`, not where the first copy would have put it.
9b.9.4. `[H]` macOS: rename a copy-as-is folder in Finder by letter case only, then copy it as is again → Copy is skipped until a scan, also after a relaunch, and enter on the empty line scans.
9b.10. `[H]` the next `add` never records files in an ignored folder, and files found there before leave Organise and Copy; adding a folder inside an ignored one is refused at once.
9b.11. `[H]` unplug a drive holding a listed rule's folder → the entry is gone, the rule kept; plug it back → listed again.
9b.12. `[H]` copy files in, then make their folder copy as is → the files already copied stay where they are; only new files go to `<its name>/`.
9b.13. `[H]` one file in a copy-as-is folder and in a plain folder → it is planned once, in the copy-as-is folder, however the other copy is named: that folder is copied whole.
9b.14. `[H]` `add` a copy-as-is folder again → its files still plan under `<its name>/`.
9b.15. `[H]` two copy-as-is folders with the same name → they share one library folder, and clashing file names get `_2`.
9b.16. `[H]` add a folder, then Ignore one of its subfolders → Add says "Ignoring <folder>: its files won't be scanned or copied."
9b.17. `[H]` add a folder, Ignore one of its subfolders, then Copy → no file from the ignored subfolder lands in the library, and To copy left them out as soon as the folder was ignored.
9b.18. `[H]` add a folder, rename a folder in Organise, Ignore one of the added folder's subfolders, then add the folder again and `esc` while it reads → Organise still shows the rename, and Copy applies it.
9b.19. `[H]` drop two folders at once in Ignore mode (or Copy as is) → both are listed and stay listed after a relaunch; one receipt names both.
9b.20. `[H]` change a folder's mode, then another before the first save lands (a large library) → "still saving the last change; try again in a moment", never "re-planning" for an ignore.
9b.21. `[H]` with a saved rule listed and a folder added in Add mode, `ctrl+x` on the empty input removes the added folder; again → nothing, the rule stays; `ctrl+x` with a path typed → nothing is removed; `?` says "remove the last folder added (rules stay)".
9b.22. `[H]` select a rule's entry and `ctrl+t` a preview, unplug the drive of another rule listed above it, then `shift+tab` back round to Add (unplugging alone refreshes nothing) → the selection and preview stay on the same folder; unplug the selected folder's own drive and `shift+tab` back round to Add → the selection ends and enter saves nothing.
9b.23. `[H]` make a folder on a network share a rule, then cut the network so the share hangs → `shift+tab` and typing on the Add tab still answer at once, and after a few seconds the rule's entry is left off the list (the rule stays saved) until the share answers, while other entries keep showing their saved modes; add another folder → the scan starts within a few seconds (the hung rule is matched as saved), `esc` stops it, and `esc esc` quits at once.
9b.24. `[H]` Copy as is `<walls>`, then add `<walls>/<sub folder>` in Add mode → it is listed blue with `→ <walls>/<sub-folder>/`, and after a scan and copy its files are under `<walls>/<sub-folder>/` in the library.
9b.25. `[H]` Organise → `x` on a copy-as-is folder at the library's top → "a folder at the top of the library can't be deleted from the plan: what's inside would land loose at the top", never "year and month folders can't change".
9b.26. `[H]` Organise → rename a copy-as-is folder at the library's top to `2023` → "2023 would sit among the year folders"; to `Unsorted` → "Unsorted is a name WanderSort keeps for its own folders"; a day folder can still be named `2023`.
9b.27. `[H]` macOS: rename an ignored folder in letter case only (`Junk` → `junk`), put a new photo in it and add its parent again → nothing from it is added; do the same to a copy-as-is folder → its new photo still goes to `<its name>/`.
9b.28. `[H]` macOS: Ignore `Junk`, rename it `junk` in Finder, shift+tab back round to Add → it is listed once, as `junk`; adding `junk` again in Copy as is changes that entry (no second one), then `ctrl+x` on it says "Stopped copying … as is." and the folder is scanned plainly again.
9b.29. `[H]` Settings → open the Home row, go to Add and Ignore a folder, come back and save a home town → the folder is still listed `ignored` (Add) and still skipped by the next add.
9b.30. `[H]` put the same photo in `<card>/` and `<Junk>/` so the scan plans the `<Junk>` copy, rename a folder in Organise, then Ignore `<Junk>` → saved at once; To copy asks for a scan, also when that was the only file; enter, go ahead → To copy counts the photo, and Copy brings in the `<card>` copy.
9b.31. `[H]` `ctrl+o`, and while the window is open ↑ to select a rule's entry, then pick a folder → the picked folder is listed, nothing stays selected, and unplugging the rule's drive then shift+tab back round to Add draws the tab (no crash).
9b.32. `[H]` macOS: add a folder holding `Junk/`, rename `Junk` to `junk` in Finder, then Ignore `junk` and Copy → nothing from it lands in the library (To copy may still count it until the next add).
9b.33. `[H]` an unreadable file (`chmod 000`) inside a folder, add it, then Ignore that folder and Copy → the copy names no file from the ignored folder as left out.
9b.34. `[H]` drop `<walls>` and a folder named `2023` together in Copy as is → `<walls>` is saved; the receipt says "Copying …walls as is, into walls/." and why `2023` wasn't.
9b.35. `[H]` drop the same folder twice in one drop (`'<a>' '<a>/'`) in Ignore → one receipt line for it.
9b.36. `[H]` Copy as is `<photos>/<walls>`, then Ignore `<photos>` → `<walls>` is listed violet with `ignored`, not `→ walls/`.
9b.37. `[H]` add a folder in Add mode, select it, `ctrl+t` to Copy as is and enter, then at once `ctrl+x` on the empty input → the folder stays listed (blue); again once its rule is saved → it still stays.
9b.38. `[H]` with a folder listed in Add mode, switch in Settings to a library holding a copy-as-is rule → Add lists the rule first, then the folder carried over.
9b.39. `[H]` macOS: a rule on a network share that hangs, listed before an ignored `Junk` renamed `junk` in Finder; add their parent → nothing from `junk` is planned or copied.
9b.40. `[H]` with a network share hung, drop a folder on it in Ignore mode → within a few seconds Add says "… didn't answer; its drive may be hung or unplugged."; scans, Copy and Settings stay usable.
9b.41. `[H]` while a copy-as-is save is still running (a large library), select an ignored entry and `ctrl+x` → "still saving the last change…", and the entry stays listed `ignored`.
9b.42. `[H]` open a Settings row, make `<walls>` copy as is on Add and let it save, rename a folder in Organise, then save the row unchanged → no "start over" in the receipt, Organise keeps the rename, and Add keeps `→ walls/`.
9b.43. `[H]` with Organise edits waiting, drop `<walls>` and `2023` together in Copy as is → no question; the receipt names `<walls>` and says why `2023` wasn't saved.
9b.44. `[A]` ignore `<card>/DCIM/101X`, then add `<card>` (or another card mounted at the same path) → "Skipped <card>/DCIM/101X, which the library ignores: nothing in there was added."
9b.45. `[A]` open a library this build has opened with a build from before folder rules → "this library is from a newer version; update to open it"; the library's folder rules are still there in this build.

Settings and the plan are written together, but for folder rules, which wait for a scan (9b.9): a library never holds other settings its plan was not built from. Use a library of a few thousand files so a re-plan lasts long enough to act during it; close the app before any `sqlite3` step (the app holds the database exclusively).

9d. `[H]` change Folder layout → Add says "Settings saved."; until the re-plan lands, `shift+tab` skips Organise, Copy and Settings, and a new scan, or another Settings row finished meanwhile, answers "still saving the last change; try again in a moment"; then Organise shows the new layout.
9d.1. `[H]` rename a folder in Organise, then change Folder layout → Settings asks "Start your Organise edits over?"; cancel → the list shows the old layout, Organise the rename; again and go ahead → Settings lists the new layout with "Saved.", Add's receipt says the edits start over.
9d.2. `[H]` with Organise edits waiting, change Folder layout and at once open the Home row; when the question comes up cancel it, then save a home town and go ahead → Settings lists the home town and still the old layout.
9e. `[H]` change Folder layout, then `esc esc` mid re-plan → the first esc warns "esc again to quit — stops the re-plan, the settings stay as they were", the second quits at once; relaunch → Settings shows the old layout, Organise the old folders. `ctrl+c` instead of `esc esc` → same.
9f. `[H]` change Folder layout, then `kill -9 <pid>` mid re-plan → relaunch opens normally; settings and plan are both the old ones (`sqlite3 <library>/.wandersort.db "select target_path from virtual_fs_entries limit 5"` shows old-layout paths).
9g. `[A]` failed save: `sqlite3 <library>/.wandersort.db "CREATE TRIGGER qa1 BEFORE INSERT ON library_settings BEGIN SELECT RAISE(ABORT,'qa'); END; CREATE TRIGGER qa2 BEFORE UPDATE ON library_settings BEGIN SELECT RAISE(ABORT,'qa'); END"`, open the app, change a setting → the error shows on Add, the log says "Settings not saved; the library keeps its old settings and plan.", Settings shows the old value and why, relaunch → still old. Clean up: `sqlite3 <library>/.wandersort.db "DROP TRIGGER qa1; DROP TRIGGER qa2"`.
9h. `[H]` review edits in Organise, then change a setting → the edits go with the old plan; Organise shows the new layout and no edits.
9i. `[H]` scan a folder, open Organise while the plan builds, change a setting before the review appears → that review is never shown.
9j. `[H]` Settings → Library folder → the open library by another spelling (a symlink to it, or other letter case on macOS) → nothing happens, no "busy".
9k. `[H]` `wandersort -o <B>` in a second terminal, then switch to `<B>` in the first → "WanderSort is already open on this library. Close the other window first."; the first library stays open and usable.
9m. `[H]` open a library another window holds, or one an earlier beta made → the Add tab says why; Organise and Copy show no `●`; `shift+tab` reaches Settings, which says the library can't be opened and lets you pick another library folder.
9l. `[A]` a library folder whose database holds no settings and no files (`sqlite3 <B>/.wandersort.db "select 1"`; clean up: delete `<B>`) → switching to it takes the current settings, like an empty folder.
10. `[A]` delete the exiftool binary, then `add` → it is downloaded again before the run starts.

## 3. Add (scan → metadata → vfs)

11. `[A]` `add -p <dir>` without a terminal → first line names library and layout, then one sentence per stage (`Found 15,481 files in 1.9s`), then `next:`, or "No new files to add." when nothing waits to copy; an unopened folder is one warning, no raw `Walk error` line; more sorted than found says earlier adds are counted; `--json` adds one result object on stdout; unreadable files exit 3.
11a. `[H]` `add` in the app → "Adding N folders" with Find files / Read dates and places / Sort into folders, the file being read and a time-left guess; files that can't be read count on the bar too, so it ends at its total; finished stages show no times; fewer sorted than found says how many were skipped; then "Folders ready" with the choices Organise folders, Copy into library, Add more folders (no numbers; the picked one is a purple box round the text, bold and underlined, like a picked yes/no button and every other pick; ↑↓ enter or a click). A run that leaves nothing to copy skips it and returns to Add with "No new files to add."; `⚠ N problems noted while adding. Details: <log>` sits above the footer.
11b. `[H]` Add → drag a folder from the file manager onto the terminal → it is listed at once, quoted or escaped paths included; the footer hint reads `enter scan` once a folder is listed and `enter add` while a path is being typed; `ctrl+o` (hint "choose a folder", also clickable) opens the system folder window and the folder chosen is listed, and closing the window adds nothing; `enter` on an empty line with nothing listed does not scan; typing a path still lists completions, `tab` fills the top one; a path longer than the window scrolls, so its end and the cursor stay in sight (also in Settings → Library folder).
11c. `[H]` `esc` twice quickly on a main screen → quits when nothing runs; `esc` inside a sub-menu (the `?` list, a setting being edited, a rename or selection in Organise, a question) only closes it and shows no "esc again to quit"; while a scan or copy runs the top line warns "busy" instead, and `esc` on that tab stops it (footer `esc stop`, then `ctrl+c quit now` while it winds down); during a settings re-plan `esc esc` quits and stops it (9e).
12. `[A]` `add -p ./a -p ./b` and `-p ./a,./b` → identical result; nested roots (`/x` and `/x/y`) walked once; `/x` and `/x/.y` → both walked, each file once.
13. `[A]` `add -p /does/not/exist` → clear error, non-zero exit, nothing written.
14. `[A]` `add --plain` with no `-p` → error asking for paths.
15. `[A]` `add -p <the library or a folder inside it>` → refused ("overlaps the library"); `add -p <an ignored folder or one inside it>` → refused ("…, which is ignored; stop ignoring it to add it"); `add -p <a folder> -p <an ignored folder inside it>` → refused the same.
16. `[A]` folder with `.DS_Store`, `.Spotlight-V100`, `._*` AppleDouble files, `.photoslibrary` bundles, a `.git` holding a photo → skipped, no warnings flood; `add -p <folder>/.git` → its photo is found.
17. `[A]` mixed-case extensions (`.JPG`, `.HeIc`), no-extension files, `.txt` → media classified, others skipped, no crash.
18. `[A]` same file copied 3× → one duplicate group, one master; the copy in a descriptively named folder wins.
19. `[A]` 0-byte file → skipped like a file that is not a photo; a >1 GB file → hashed; every `file_hash` is `md5:<32 hex>` and every `file_sha256` is `sha256:<64 hex>`.
20. `[A]` an unreadable file (`chmod 000`) → run finishes with `1 file could not be read` and exit 3, again on a second add; `admin report` ships a `READ/open/permission-denied` row; fixed and re-added → read, error row gone.
21. `[A]` `.AAE` sidecars → no exiftool call, still a metadata row, no error row.
22. `[H]` `esc` during Metadata, then add again → only unread files are read.
23. `[H]` external spinning disk → `Storage detected … class=rotational concurrentReads=1`, on a Mac also one that `diskutil info` gives no "Solid State" line for; SSD files read first in a mixed library.
24. `[H]` output volume smaller than the library → "may be too small" warning at the end of the run.
25. `[A]` add the same unchanged folder twice → identical plan, no duplicate proposals.
25a. `[A]` a library v0.2.1-beta made, opened with this build → refused, exit 1, with a plain sentence ("Nothing in it was changed.", no `app db:`) and the `wandersort add -o … -p <its folder>,…` command naming its folder; v0.2.1-beta still opens it; that command copies its photos into a new library and `check --full` is clean.
26. `[A]` delete files on disk, add again → their rows are gone; add new files → only they are read.
26a. `[A]` delete every photo of an added folder, keep the folder, add it again → nothing of it is planned any more. From a card on Windows, or from btrfs → all of it stays planned, with "Folder looks empty…".
26b. `[H]` eject a card added before, make an empty folder at its path (`sudo mkdir /Volumes/<card>`), add that folder → "Folder looks empty; kept its files…", the plan is unchanged.
26c. `[H]` mount a network share in a folder inside an added one (`mount_smbfs //<user>@<server>/<share> <folder>/share`), add the folder around it, unmount the share, add that folder again → the share's files are still planned, and a copy fails them as "Original is gone"; mount it again and `copy` → they are copied. With the share mounted, delete one of its photos and add the folder again → that photo leaves the plan.

## 4. Plan (vfs)

27. `[A]` dated photos → `Year/MM_Month/…`, months sorted numerically.
28. `[A]` GPS photos → a city folder; two points 15–40 km apart both resolve to a place.
29. `[A]` GPS points within ~50 km of a saved place → folded into that place's folder; without saved places, suburbs stay separate.
30. `[A]` a plain and a diacritic geonames spelling at the same distance → the plain one is used.
31. `[A]` no EXIF at all → falls back to file date, no crash; unresolved GPS → no location level (never a device name), `Unknown` only beside located siblings.
32. `[A]` rules `none` → flat `Year/Month`; `date,location,device,orientation,media` → full nesting.
33. `[H]` every file one device and orientation → those levels collapse; adding a video brings `Photos/Videos` back on the next plan.
34. `[A]` consecutive same-place days with merge on → one `02_04` range folder; a day split between places stays unmerged.
35. `[A]` a trip crossing a month end → one run under its first month (`Aug_28-Sep_04`); a Jan 01 file pulled into December gets `Jan_01`, never a bare `01`.
35a. `[A]` layout Year › Month › Place, one place on Dec 30, 31, Jan 1 and 2 → all in `12_December/<place>`; with Dec 31 or Jan 1 left without a photo → a folder in each year; the home town → each photo in its own month.
35b. `[A]` a photo with its GPS removed, shot within an hour of others that have it → in their folder, not `Unknown`; its record and the file still have no GPS; between two places, or two hours from any → `Unknown`.
35c. `[A]` home town set, photos from home, then from two towns on the way and four days at a third, then home → one folder with the third town's name, the towns on the way in it; more photos of that trip after a copy → the same folder, also once renamed; a later visit to a town on the way → its own folder. No home town, or "One folder per trip" no → a folder for each place.
35d. `[A]` 35c while another phone takes photos at home → still one folder, and that phone's photos not in it; with days in the layout → one range of days (`29_31`, or `Aug_29-Sep_02` over a month's end), a day that also has photos from home in a folder of its own.
36. `[A]` Live Photo pair (same stem, same moment) → same suffix, in two folders too (a layout with Media), also after an Organise merge that gives only the photos a new number; two unrelated shoots reusing one filename counter → separate folders.
36a. `[A]` an iPhone's Live Photo with its photo renamed, or its video's dates removed → still one: leaving the photo out takes the video, and once copied the two are still found as a pair.
36b. `[A]` a photo in `trip/` and the same photo with its `.MOV` and `.AAE` in `DCIM/` → the video has the photo's number and the `.AAE` is beside the photo, not in `orphan/`; with `trip/` copied as is its files keep their names, and the video may have another number.
36b.1. `[A]` a photo with its `.MOV` in `DCIM/` and the same `.MOV` alone in `trip/`, the photo left out → neither copy of the video is copied; put back, both files are.
36c. `[A]` a library made before Live Photo ids were read, its folder added again → the scan reads the ids once (the log says how many); added once more → none.
36d. `[A]` photos of one day from two phones and a camera, added from a folder each → Peek and the folder's files run by the time they were shot, a RAW, its JPG and its `IMG_E…` edit side by side.
36e. `[A]` an Android phone's video shot in the evening (`VID_20240604_233000.mp4`, no camera named in it) → in the folder of the day in its name, among the photos of that hour.
37. `[A]` photo + same-moment iOS video (UTC `CreateDate`, offset `CreationDate`) → same day.
37a. `[A]` a video of a trip abroad with only a UTC `CreateDate`, written as it was shot, an iPhone video or a photo with GPS from the same half day beside it → on the day it was there, not here; with nothing near → by the computer's time zone; with files of two zones near, as on the day of a flight → its UTC time; "… at 10.30.00 PM" in a name is 22:30.
38. `[A]` unpaired `.AAE` → `orphan/`, not shown in review; the Organise header counts them (`· N more to orphan`), so its total matches Copy's.
39. `[A]` two files planned to one name → earlier capture keeps it, later gets `_2`; a capture group shares one suffix.

## 5. Organise (review)

40. `[H]` no plan yet → `shift+tab` skips Organise and Copy; `organise` opens on Add; the app stays open.
41. `[H]` tree renders with box-drawing guides, a blank line under the tabs, `+` and blue on folders the copy makes, file counts right-aligned, scrolls; footer shows five keys; `?` draws the full list over the tree, any key closes it; an edit shows "✓ … · u undo" until the next key.
42. `[H]` `→`/`←` (or `n`/`N`) → next/previous row at the same depth across branches; stops at the ends.
43. `[H]` `r` → rename with ranked place suggestions; `↑/↓` pick, `tab` fills, `ctrl+e` (more places) widens the radius; names typed in earlier reviews are offered.
44. `[H]` `r`, `m`, `x` on a Year or Month folder → refused with a ⚠ status line.
45. `[H]` `space` (or `shift+↑↓`) + extend + `m` → one folder (hint `m merge`) under the common ancestor, named after the row the selection started on (or the spanned day range for Date folders); emptied chains pruned; same-named children merged recursively; cursor on the result, in name order.
46. `[H]` `m` with one row, no selection, or on Year or Month rows → flagged rejection, no change; day folders of different months or years merge.
47. `[H]` `f` → subfolders flattened into the folder, count unchanged (hint `f flatten`); `x` → folder deleted from the plan, what was inside lifts to its parent (hint `x delete from plan`, receipt "Deleted … from the plan; what was inside moved up a level"); no file on disk changes; over a selection each folder stays separate.
48. `[H]` `u` repeatedly → each edit undone in reverse order, whatever its kind, then "nothing left to undo".
49. `[H]` `ctrl+u` → draft deleted, tree back to the proposed plan.
50. `[H]` `p` → preview copy (≤ 250 MB) opens in the OS browser; a parent and its only-child leaf open the same copy; copies survive quitting. Delete one of the folder's originals first → the rest open; delete them all → "Preview failed".
51. `[H]` edits, then `kill -9` and reopen → same tree; `esc` → home says the edits wait for `copy`.
52. `[H]` narrow terminal (~50 cols) → key help wraps, last tree row still visible.

## 6. Copy

53. `[A]` `copy` after review edits → files land under the edited folders, draft gone, `.wandersort.db.zst` written.
54. `[A]` `copy --dry-run` → reports the edited target paths and "Would copy N files (size)", writes nothing; `--json` has `"copied":0` and `"wouldCopy":N`.
55. `[A]` too little free space → refuses before changing anything; draft still there. The room needed is the files, three times the database and 64 MB, whatever the drive's size.
55a. `[A]` `add` of a folder holding one it can't open (`chmod 000`) → "Couldn't open <folder>, so nothing in there was added…", `"unopened":1`, exit 3.
56. `[A]` after `copy`, every source file is byte-identical and still in place.
56a. `[H]` `copy` in a terminal → Copy tab: size, free space, edits; sizes in KB/MB/GB; enter runs Check space / Apply edits (only with edits) / Back up records / Copy & check with a byte bar; ends with "All done" or the files left out by reason.
57. `[A]` a source edited after the scan (same size) → `checksum-mismatch` error, nothing lands, source kept; exit 3; `~/.wandersort/logs/<run>.html` lists it under its drive with what to do.
57a. `[A]` delete a planned photo's original, then `copy` → "Skipped 1 file whose original was deleted or moved", not a failure, exit 0; put it back and `copy` → it is copied. From a card on Windows, or from btrfs → a failure, "Original is gone".
57b. `[H]` eject the card holding planned photos, then `copy` → each is a failure ("Original is gone", plug in the drive), exit 3, never skipped; the same with another card of the same name in its place.
57c. `[A]` two identical photos in two folders, delete the planned one, `copy` → "Original was deleted, but another copy was found", exit 3; add the folder it was deleted from (the one above if that is gone) and `copy` → the other one is copied.
58. `[A]` an occupied target name → lands at `_1`, nothing overwritten; the same file already there → recorded, not copied twice.
59. `[A]` kill mid-run, run again → resumes; nothing copied twice; files that failed last run are tried again.
60. `[A]` re-add the same card after copy → nothing proposed again.

## 7. Check

61. `[A]` `check` → existence and size of every placed file; `check --help` says `--full` re-reads contents; a mismatch ends with "Run 'wandersort check --full'…".
62. `[A]` truncate a placed file → listed under its problem heading, non-zero exit; corrupt bytes → only `check --full` finds it.
63. `[A]` delete a placed file → listed as gone and forgotten; the next check doesn't list it; `add` can bring a source copy back.
64. `[A]` leftover `.copy-*` file → listed as safe to delete, exit 0.

## 8. Admin

65. `[A]` `admin clear` → preview copies removed, no question, database untouched.
66. `[H]` `admin db --reset` → confirmation (mentions placed files); "no" keeps data; `--yes` backs up then wipes, keeping settings.
67. `[A]` `admin db --reset` on an empty database → "nothing to reset", backup untouched.
68. `[A]` `admin db --restore --yes` → data back, `.wandersort.db.before-restore` kept; with the database open elsewhere → refused.
68b. `[A]` a library with only its backup, `admin db --restore --yes` killed at any moment → `add`, `copy` and `check` still refuse and name the restore, or the library is whole; never empty.
68a. `[A]` `admin db --restore --yes` while another `wandersort` holds the library → the busy message of 70 alone, no "restore failed:" in front; exit 4.
68c. `[A]` `admin left-out` → "Nothing is left out.", or each reason with its count and files; `--put-back <reason>` puts them back in the plan (with Organise edits waiting and a scan since they were left out, it asks first; `--yes` skips that); an unknown reason → exit 2.
68d. `[A]` with a photo left out (`Session.LeaveOut`), `add` its folder again, then `copy` → neither it, a duplicate elsewhere, nor its `.MOV`/`.AAE` is copied; Organise counts it as "1 left out", in no folder.
68d.1. `[A]` leave out the JPG of a RAW + JPG shot, or its edited `IMG_E`, or the RAW → all of them are left out with their `.MOV`/`.AAE`, also one that only a later `add` finds; putting any back brings all back. Two photos of one name taken at another second or by another camera stay apart.
68e. `[A]` with a photo left out, make its folder copy as is → `copy` asks for a scan first, then brings the whole folder, that photo too, and `admin left-out` marks it "(not left out: its folder is copied as is)" without counting it; take the rule away and scan → it is left out again.
69. `[A]` `admin report` → zip in the current directory: `about.txt`, up to 5 recent logs (`$HOME` in place of the home directory), `errors.json`; `--include-db` adds the database; `--redact-paths` replaces paths and leaves logs out.

## 9. Concurrency & logs

70. `[A]` a second process against the same library (`add`, `copy`, `check`, `admin db`) → "wandersort already has this library open (PID …). Stop it, then try again.", exit 4.
71. `[A]` a session that opens no library → no log file, nothing written; one that only looks around a library changes nothing in it (its run log is kept).
72. `[A]` `--plain` → plain line log on the console; the JSON log in `~/.wandersort/logs/` has the detail either way, with counts of the files found and skipped instead of a line per file.
73. `[H]` quit the app idle, mid scan and mid copy → it exits cleanly and the run's log ends with "Closing databases"; a settings change logs "Settings changed — re-proposing the folder structure".
74. `[A]` `wandersort --bogus --json` → one JSON object with `"exit":2`, no crash; `check --json -o <empty folder>` → `"library"` names that folder, exit 1.
