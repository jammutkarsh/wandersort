package library

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/jammutkarsh/wandersort/pkg/config"
	"github.com/jammutkarsh/wandersort/pkg/core/execute"
	"github.com/jammutkarsh/wandersort/pkg/core/vfs"
	"github.com/jammutkarsh/wandersort/pkg/db"
	"github.com/jammutkarsh/wandersort/pkg/location"
	"github.com/jammutkarsh/wandersort/pkg/lock"
	"github.com/jammutkarsh/wandersort/pkg/logger"
)

// Session is one process's hold on at most one library: its database, the
// output lock that keeps other processes out, and the work running on it.
// Every method may be called from any goroutine.
type Session struct {
	// Work is background work on the library; Close waits for work on it.
	Work WorkGroup

	log     logger.Logger
	logFile *logger.File

	// stopping ends with Shutdown; work the session runs stops with it
	stopping context.Context
	stop     context.CancelFunc

	// reviewMu makes Review build one review at a time and guards review, the
	// last one built. Taken before everything else.
	reviewMu sync.Mutex
	review   *Review

	// mu guards the fields below. Taken after Work's library lock, never
	// before it.
	mu   sync.RWMutex
	cfg  config.Configuration
	db   *db.DB
	lock *lock.Lock
	// onPlanStep hears each step of a re-plan (OnPlanStep)
	onPlanStep func(vfs.Step)
	// refused is the library failing to open when last tried, until one opens
	refused bool
}

// New is a session over cfg's output folder with no library open yet. It
// keeps its own copy of cfg. logFile is this process's log, buffered in memory
// until a library opens (or a warning) persists it; nil means no file log.
func New(cfg *config.Configuration, log logger.Logger, logFile *logger.File) *Session {
	stopping, stop := context.WithCancel(context.Background())
	return &Session{cfg: copyConfig(*cfg), log: log, logFile: logFile, stopping: stopping, stop: stop}
}

// OnPlanStep sets what hears each step of a plan made again by UpdateSettings,
// SaveSettings or PutBack, as it starts; the plan waits for it. A scan reports its
// own (workflow.Deps).
func (s *Session) OnPlanStep(hear func(vfs.Step)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onPlanStep = hear
}

func (s *Session) planStep() func(vfs.Step) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.onPlanStep
}

// Shutdown stops the work running on the library, waits for it, then closes
// the library. Nothing new starts once it has begun (ErrClosing).
func (s *Session) Shutdown() {
	s.stop()
	s.Work.CloseAndWait()
	s.Close()
}

// bound is ctx, also cancelled once Shutdown begins.
func (s *Session) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	unhook := context.AfterFunc(s.stopping, cancel)
	return ctx, func() { unhook(); cancel() }
}

// copyConfig is c sharing nothing a caller could change underneath it.
func copyConfig(c config.Configuration) config.Configuration {
	c.Settings = copySettings(c.Settings)
	return c
}

func copySettings(s config.Settings) config.Settings {
	s.Rules = slices.Clone(s.Rules)
	s.FolderRules = slices.Clone(s.FolderRules)
	return s
}

// Log is the session's logger.
func (s *Session) Log() logger.Logger { return s.log }

// LogFile is this process's log file, or nil.
func (s *Session) LogFile() *logger.File { return s.logFile }

// DB is the open library's database, or nil while none is open. Work that
// queries it runs under Work.StartOnLibrary, so no switch or close shuts it
// meanwhile.
func (s *Session) DB() *db.DB {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.db
}

// Settings is the open library's settings; its plan was built from them,
// folder rules saved since aside (ErrRulesWait).
func (s *Session) Settings() config.Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return copySettings(s.cfg.Settings)
}

// OutputDir is the library folder the session works in.
func (s *Session) OutputDir() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.OutputDir()
}

// Configuration is a copy of the session's configuration as it is now.
func (s *Session) Configuration() *config.Configuration {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c := copyConfig(s.cfg)
	return &c
}

// LibraryExists reports whether the output folder already holds a library
// (its database file exists). Opens nothing.
func (s *Session) LibraryExists() bool {
	_, err := os.Stat(config.DBPath(s.OutputDir()))
	return err == nil
}

// Open opens the output folder as a library, once per session: check it may
// be one, take the output lock, open the database, load its settings, then
// remember it. In that order, a refused folder or a lost lock race writes
// nothing into the folder. A library another process holds fails with a
// *lock.AlreadyRunningError in the chain.
func (s *Session) Open(ctx context.Context) (err error) {
	// registered, so a library opened after shutdown began is refused rather
	// than left with nothing to close it
	done, ok := s.Work.Start()
	if !ok {
		return ErrClosing
	}
	defer done()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		return nil
	}
	defer func() { s.refused = err != nil }()
	// From here the run touches (or tried to touch) user data: keep its log.
	s.logFile.Persist()
	outputDir := s.cfg.OutputDir()
	if err := s.cfg.CheckRemembered(outputDir); err != nil {
		return err
	}
	if err := config.CheckLibrary(outputDir); err != nil {
		return err
	}
	appDB, l, settings, err := s.openLibrary(ctx, outputDir)
	if err != nil {
		return err
	}
	s.db, s.lock = appDB, l
	s.cfg.Settings = settings
	// only a real library goes in the recent list
	if err := s.cfg.Remember(outputDir); err != nil {
		s.log.Warn("could not record this library as recently used", "error", err)
	}
	return nil
}

// openLibrary takes the lock of the library in dir, opens its database and
// reads its settings (defaults if never saved). It publishes nothing, so a
// failure leaves nothing held.
func (s *Session) openLibrary(ctx context.Context, dir string) (*db.DB, *lock.Lock, config.Settings, error) {
	l, err := lock.AcquireOutput(dir)
	if err != nil {
		return nil, nil, config.Settings{}, fmt.Errorf("acquire lock: %w", err)
	}
	appDB, err := db.New(ctx, config.DBPath(dir), s.log)
	if err != nil {
		l.Unlock()
		return nil, nil, config.Settings{}, fmt.Errorf("app db: %w", err)
	}
	settings, err := config.LoadSettings(ctx, appDB)
	if err != nil {
		appDB.Close()
		l.Unlock()
		return nil, nil, config.Settings{}, err
	}
	return appDB, l, settings, nil
}

// Close flushes and closes the open library and releases its lock, once work
// on it has finished; with none open it does nothing.
func (s *Session) Close() {
	s.Work.library.Lock()
	defer s.Work.library.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		// another process may hold the library next: an open review is stale
		s.Work.plan.Add(1)
	}
	s.closeLibrary(s.db, s.lock)
	s.db, s.lock = nil, nil
}

// closeLibrary flushes and closes d, then releases l; either may be nil.
func (s *Session) closeLibrary(d *db.DB, l *lock.Lock) {
	// a failed Close can leave WAL/SHM locked (locking_mode=EXCLUSIVE); log it
	if d != nil {
		if err := d.Writer.Flush(); err != nil {
			s.log.Error("some writes were lost before closing", "error", err)
		}
		s.log.Info("Closing databases")
		if err := d.Close(); err != nil {
			s.log.Error("failed to close app database", "error", err)
		}
	}
	l.Unlock() // nil-safe; after Close, so no other process opens the database mid-close
}

// ErrReplanning refuses changing the settings or the library while a plan
// rewrite, which reads both, is waiting or running.
var ErrReplanning = errors.New("still saving the last change; try again in a moment")

// ErrLibraryChanged refuses a settings save whose library was switched away
// while the save waited: the settings were chosen for the other one.
var ErrLibraryChanged = errors.New("the library changed before these settings were saved; nothing was saved")

// ErrSettingsChanged refuses a settings save made from settings the library
// no longer holds: saving it would undo the change made since.
var ErrSettingsChanged = errors.New("the settings changed since they were shown; nothing was saved, look again and save")

// ErrDiscardsEdits refuses a settings save that would sort the files not copied
// yet again while Organise edits wait, which it would lose: ask, then save with
// overEdits.
var ErrDiscardsEdits = errors.New("saving these settings would discard the edits made in Organise; nothing was saved")

// ErrClosing refuses work once the session is shutting down.
var ErrClosing = errors.New("shutting down")

// ErrNotOpen refuses work on a library that isn't there yet: reading one
// never creates it.
var ErrNotOpen = errors.New("no library is open")

// openExisting opens the library if one is in the output folder: work that
// only reads or edits a plan opens it as Scan does, but never creates one.
func (s *Session) openExisting(ctx context.Context) error {
	if s.DB() != nil {
		return nil
	}
	if !s.LibraryExists() {
		return ErrNotOpen
	}
	return s.Open(ctx)
}

// ErrBusy refuses work that would overlap other work on the library: two
// scans, a scan and a copy, or a switch while either runs.
var ErrBusy = errors.New("busy with this library; try again when it's done")

// BusyError is ErrBusy naming the job in the way, so a front end can say which.
type BusyError struct{ Job Job }

func (e *BusyError) Error() string { return fmt.Sprintf("%s (a %s is running)", ErrBusy, e.Job) }

func (e *BusyError) Unwrap() error { return ErrBusy }

// SaveSettings makes settings the library's, opening it first if none is
// open, provided the library is still dir and its settings still base, the
// ones settings were made from: otherwise it refuses (ErrLibraryChanged,
// ErrSettingsChanged) rather than undo a change made since, such as a folder
// rule. A change rebuilds the plan from them and writes both in one
// transaction, so the library never holds settings its plan was not built
// from, folder rules aside: a save that fails or is cancelled leaves the
// library and Settings as they were. A change to folder rules alone waits for
// the next scan, which sorts by it: it is written without re-planning, the
// review's edits stay, an open review is stale if it showed a file of a folder
// ignored now (or lacks one no longer ignored), and a copy that would go against
// the rules is refused (ErrRulesWait). It waits for work running on the library, may take minutes
// on a large one, and meanwhile refuses other saves and switches (ErrReplanning). A scan or
// copy running refuses it (ErrBusy). places opens the location database the
// plan names places from; it is waited for before the library is held, so a
// download never keeps other work off the library. A save that would discard
// Organise edits is refused (ErrDiscardsEdits) unless overEdits. A change to
// some fields only is UpdateSettings.
func (s *Session) SaveSettings(ctx context.Context, dir string, base, settings config.Settings, places func(context.Context) (*location.Resolver, error), overEdits bool) error {
	return s.UpdateSettings(ctx, dir, func(current *config.Settings) error {
		if !current.Equal(base) {
			return ErrSettingsChanged
		}
		*current = copySettings(settings)
		return nil
	}, places, overEdits)
}

// UpdateSettings is SaveSettings for a change to part of the settings: edit
// changes the settings of the library in dir as they are once the save holds
// the library, so a front end never writes back a copy it read earlier. Two
// changes asked for at once both land, and one asked for a library switched
// away from is refused (ErrLibraryChanged). An edit that fails changes nothing.
// Whether Organise edits would be lost is decided with the library held, after
// every wait: ErrDiscardsEdits then changes nothing, and an open review stays
// good. A draft that can't be read counts as edits, as in State.
func (s *Session) UpdateSettings(ctx context.Context, dir string, edit func(*config.Settings) error, places func(context.Context) (*location.Resolver, error), overEdits bool) error {
	ctx, cancel := s.bound(ctx)
	defer cancel()
	if s.Work.Rewriting() {
		return ErrReplanning
	}
	// a change that changes nothing throws no plan or review edit away
	early := s.Settings()
	if s.DB() != nil && s.OutputDir() == dir {
		changed := copySettings(early)
		// edits look at folders on disk: bounded, so a hung share holds nothing
		if err := config.WithinBudget(ctx, func() error { return edit(&changed) }); err != nil || changed.Equal(early) {
			return err
		}
	}
	resolver, err := places(ctx)
	if err != nil {
		return fmt.Errorf("location database: %w", err)
	}
	enter, err := s.Work.StartRewrite()
	if err != nil {
		return err
	}
	done, err := enter()
	if err != nil {
		return err
	}
	defer done()
	// switched away from before this was asked for, or while it waited
	if s.OutputDir() != dir {
		return ErrLibraryChanged
	}
	if err := s.Open(ctx); err != nil {
		return err
	}
	// read while held: no other save lands between this and the write
	before := s.Settings()
	settings := copySettings(before)
	if err := config.WithinBudget(ctx, func() error { return edit(&settings) }); err != nil {
		return err
	}
	if settings.Equal(before) {
		return nil
	}
	// the plan's save checks too (vfs.Propose); a rules-only one has only this
	if err := vfs.CheckFolderRules(settings); err != nil {
		return err
	}
	// the library can't be switched or closed while this holds it
	cfg := s.Configuration()
	cfg.Settings = settings
	if settings.SamePlan(before) {
		changed, err := vfs.SaveFolderRules(ctx, s.DB(), before, settings, func() []config.FolderRule { return s.folderRules(ctx, settings) })
		if err != nil {
			return err
		}
		if changed {
			s.Work.plan.Add(1)
		}
	} else {
		// no edit lands from here on: a review refuses them during a rewrite
		if !overEdits {
			if n, err := vfs.CountEdits(dir); err != nil || n > 0 {
				return ErrDiscardsEdits
			}
		}
		// looked up bounded, and given up on with the save: a hung share never holds the library
		resolved := settings.Resolved(ctx, s.DB(), config.DiskSpelling)
		s.log.Info("Settings changed — re-proposing the folder structure", logger.UserKey, true)
		s.Work.plan.Add(1)
		if _, err := vfs.Propose(ctx, s.DB(), resolver, cfg, resolved.FolderRules, s.log, s.planStep()); err != nil {
			return fmt.Errorf("re-plan: %w", err)
		}
	}
	s.mu.Lock()
	s.cfg.Settings = cfg.Settings
	s.mu.Unlock()
	return nil
}

// ErrRulesWait refuses a copy that would go against the folder rules: some were
// saved since the plan was made, or a photo left out that stays in a folder
// copied as is has no place in it. A scan, of no folder at all too, sorts by them.
var ErrRulesWait = errors.New("the files aren't sorted by the folder rules yet; scan again before copying")

// unlooked is a config.Spell that looks at no disk, so a UI goroutine may use
// it: a rule takes its folder's every spelling recorded, letter case aside.
func unlooked(string) (string, error) { return "", config.ErrNoAnswer }

// rulesWait reports whether folder rules saved since the plan was made change
// what a copy does (vfs.RulesWait), their folders spelled as spell says, or a
// folder copied as is wouldn't be whole (vfs.AsIsWaits).
func rulesWait(ctx context.Context, d *db.DB, spell config.Spell) (bool, error) {
	if waits, err := vfs.AsIsWaits(ctx, d); err != nil || waits {
		return waits, err
	}
	rules, waiting, err := config.PlanRules(ctx, d)
	if err != nil || !waiting {
		return false, err
	}
	now, err := config.LoadSettings(ctx, d)
	if err != nil {
		return false, err
	}
	planned := now
	planned.FolderRules = rules
	return vfs.RulesWait(ctx, d, planned.Resolved(ctx, d, spell), now.Resolved(ctx, d, spell))
}

// SettingsPreview is what saving a settings change would do to the plan.
type SettingsPreview struct {
	// Replans is false when the save keeps the plan and its Organise edits.
	Replans bool
	// Tree is nil when Replans is false.
	Tree []vfs.Node
}

// PreviewSettings is what saving edit would do, without writing. It holds the
// library while planning (seconds on a large one): call off the UI goroutine
// and cancel before a save or switch.
func (s *Session) PreviewSettings(ctx context.Context, edit func(*config.Settings) error, places func(context.Context) (*location.Resolver, error)) (SettingsPreview, error) {
	ctx, cancel := s.bound(ctx)
	defer cancel()
	resolver, err := places(ctx)
	if err != nil {
		return SettingsPreview{}, fmt.Errorf("location database: %w", err)
	}
	done, err := s.Work.StartOnLibrary()
	if err != nil {
		return SettingsPreview{}, err
	}
	defer done()
	if err := s.openExisting(ctx); err != nil {
		return SettingsPreview{}, err
	}
	cfg := s.Configuration()
	before := cfg.Settings
	cfg.Settings = copySettings(before)
	if err := config.WithinBudget(ctx, func() error { return edit(&cfg.Settings) }); err != nil {
		return SettingsPreview{}, err
	}
	// refused as the save refuses it, settings-only or not
	if err := cfg.Settings.CheckRuleFolders(); err != nil {
		return SettingsPreview{}, err
	}
	if cfg.Settings.SamePlan(before) {
		return SettingsPreview{}, nil
	}
	resolved := cfg.Settings.Resolved(ctx, s.DB(), config.DiskSpelling)
	tree, err := vfs.PreviewTree(ctx, s.DB(), resolver, cfg, resolved.FolderRules)
	if err != nil {
		return SettingsPreview{}, err
	}
	return SettingsPreview{Replans: true, Tree: tree}, nil
}

// PreviewExample is the tree edit's folder settings make of vfs.ExampleSamples,
// named for the home town: a settings preview before a library has files waiting.
func (s *Session) PreviewExample(ctx context.Context, edit func(*config.Settings) error) ([]vfs.Node, error) {
	cfg := s.Configuration()
	cfg.Settings = copySettings(cfg.Settings)
	if err := config.WithinBudget(ctx, func() error { return edit(&cfg.Settings) }); err != nil {
		return nil, err
	}
	// refused as the save refuses it
	if err := vfs.CheckFolderRules(cfg.Settings); err != nil {
		return nil, err
	}
	return vfs.ExampleTree(vfs.ConfigFor(cfg), cfg.HomeTown), nil
}

// Switch makes dir the session's library. A library there opens with its own
// settings; a new one takes the current ones. New means no settings saved and
// nothing recorded, not "no database yet", so a library a failed switch left
// half made takes them on the next try. The new library is ready before the
// old one closes, so a switch that fails leaves the session as it was.
func (s *Session) Switch(ctx context.Context, dir string) error {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs // as SetOutput: the history and the database URI need it absolute
	}
	if sameFolder(dir, s.OutputDir()) {
		return nil
	}
	if s.Work.Rewriting() {
		return ErrReplanning
	}
	if err := s.Configuration().CheckRemembered(dir); err != nil {
		return err
	}
	if err := config.CheckLibrary(dir); err != nil {
		return err
	}
	// registered, so shutdown waits for it and a switch after shutdown never
	// takes a lock nothing would release
	stop, ok := s.Work.Start()
	if !ok {
		return ErrClosing
	}
	defer stop()
	release, err := s.Work.HoldLibrary(JobSwitch)
	if err != nil {
		return err
	}
	defer release()
	// a save registered after the check above waits for this hold; refuse
	// rather than hand it a library it was not meant for
	if s.Work.Rewriting() {
		return ErrReplanning
	}

	s.logFile.Persist()
	appDB, l, settings, err := s.openLibrary(ctx, dir)
	if err != nil {
		return err
	}
	fresh, err := isNew(ctx, appDB)
	if err == nil && fresh {
		settings = s.Settings()
		err = config.SaveSettings(ctx, appDB, settings)
	}
	if err != nil {
		s.closeLibrary(appDB, l)
		return err
	}
	// one step: no reader ever sees the old library half closed or none open
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeLibrary(s.db, s.lock)
	s.cfg.SetOutput(dir)
	s.db, s.lock = appDB, l
	s.refused = false
	s.cfg.Settings = settings
	s.Work.plan.Add(1) // another library, another plan
	if err := s.cfg.Remember(dir); err != nil {
		s.log.Warn("could not record this library as recently used", "error", err)
	}
	return nil
}

// sameFolder reports whether a and b name one folder however spelled (a
// symlink, another letter case): its lock is ours, so opening it again would
// find it busy.
func sameFolder(a, b string) bool {
	if a == b {
		return true
	}
	fa, err := os.Stat(a)
	if err != nil {
		return false
	}
	fb, err := os.Stat(b)
	return err == nil && os.SameFile(fa, fb)
}

// isNew reports whether the library in d has never been used: no settings
// saved and no file, folder or label recorded.
func isNew(ctx context.Context, d *db.DB) (bool, error) {
	saved, err := config.SettingsSaved(ctx, d)
	if err != nil || saved {
		return false, err
	}
	return d.IsEmpty(ctx)
}

// Restore puts the library's backup back over its database (see Restore),
// holding the output lock meanwhile. A library this session has open is
// closed first (a restore needs every connection closed) and opened again
// after; one another process has open is db.ErrInUse. Shutdown waits for it.
func (s *Session) Restore(ctx context.Context) (err error) {
	stop, ok := s.Work.Start()
	if !ok {
		return ErrClosing
	}
	defer stop()
	release, err := s.Work.HoldLibrary(JobRestore)
	if err != nil {
		return err
	}
	defer release()
	s.mu.Lock()
	wasOpen, dbPath := s.db != nil, s.cfg.AppDBPath
	s.closeLibrary(s.db, s.lock)
	s.db, s.lock = nil, nil
	s.mu.Unlock()
	if wasOpen {
		defer func() {
			// the restore is done; shutdown closes the library anyway
			if openErr := s.Open(ctx); err == nil && !errors.Is(openErr, ErrClosing) {
				err = openErr
			}
		}()
	}
	// taking the output lock creates the folder: refuse first if it is a
	// remembered library whose drive is unplugged
	if err := s.Configuration().CheckRemembered(filepath.Dir(dbPath)); err != nil {
		return err
	}
	s.logFile.Persist()
	// the output lock, not the session's, keeps Open out meanwhile: an Open now
	// finds the library busy, and getters never wait for the restore
	l, err := lock.AcquireOutput(filepath.Dir(dbPath))
	if err != nil {
		return fmt.Errorf("acquire lock: %w", err)
	}
	defer l.Unlock()
	defer s.Work.plan.Add(1) // the plan is the backup's now
	return restore(ctx, dbPath, s.log)
}

// RememberSources records the folders a scan walked; the first given ends up newest.
func (s *Session) RememberSources(roots []string) {
	s.mu.Lock() // one writer of the history files at a time
	defer s.mu.Unlock()
	for _, root := range slices.Backward(roots) {
		if err := s.cfg.RememberSource(root); err != nil {
			s.log.Warn("could not record a scanned folder as recently used", "error", err)
			return
		}
	}
}

// State answers "what can the user do next?" in one place. Exists and Edits
// are read without opening anything; Open, Planned and Placed stay zero until
// the session opens the library (which takes the lock and may create it), and
// Planned and Placed stay zero while a re-plan waits or runs.
type State struct {
	// Edits is how many review edits wait in the draft for execute. An
	// unreadable draft counts as one, so the user still hears about it.
	Edits int

	// Planned is how many files are proposed and not yet placed, Sidecars included.
	Planned int
	// Sidecars is how many of Planned are edit files travelling with a photo; Planned-Sidecars is the photo count.
	Sidecars int
	// Placed is how many files are in the library.
	Placed int
	// LeftOut is how many files not in the library are left out of it
	// (Session.LeaveOut); none of them is in Planned.
	LeftOut int
	// Exists is "the output folder already holds a library". Known from a
	// stat, without opening anything.
	Exists bool

	// Open is whether the session has the library open.
	Open bool
	// Refused is the library failing to open the last time it was tried
	// (busy, from an older version, its drive gone), until one opens.
	Refused bool

	// Running is the job running on the library, "" for none.
	Running Job
	// Replanning is a plan rewrite (a settings save, a change to what is left
	// out) waiting or running.
	Replanning bool
	// RulesWait is true when folder rules saved since the plan was made change
	// what a copy does, or the plan lacks a photo that a folder copied as is keeps
	// though it is left out: it is refused (ErrRulesWait) until a scan, which needs
	// no folder.
	RulesWait bool
}

// Idle reports no job and no re-plan on the library: nothing is about to
// change the plan or apply the draft.
func (st State) Idle() bool { return st.Running == "" && !st.Replanning }

// CanOrganise reports whether review edits can be made now. Never while a
// copy runs: it applies the draft and removes it, so an edit then is lost.
func (st State) CanOrganise() bool { return st.Idle() && st.CanReview() }

// CanCopy reports whether a copy can start now: files planned by the folder
// rules as they are, nothing running.
func (st State) CanCopy() bool { return st.Idle() && st.Planned > 0 && !st.RulesWait }

// CanScan reports whether a scan can start now.
func (st State) CanScan() bool { return st.Idle() }

// CanChangeSettings reports whether settings can be saved or the library switched now.
func (st State) CanChangeSettings() bool { return st.Idle() }

// Live is st with the work running now, read without touching the database.
func (s *Session) Live(st State) State {
	st.Running, st.Replanning = s.Work.Running(), s.Work.Rewriting()
	return st
}

// CanReview reports whether there is a plan worth reviewing: "probably" while
// the library is shut, unless it refused to open; the planned count once open.
func (st State) CanReview() bool {
	if st.Open {
		return st.Planned > 0
	}
	return st.Exists && !st.Refused
}

// HasEdits reports whether review edits are waiting.
func (st State) HasEdits() bool { return st.Edits > 0 }

// State reads what the session can cheaply know about the library. Opens,
// locks and writes nothing.
func (s *Session) State(ctx context.Context) State {
	// held throughout, so the counts are of the library the folder names
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, err := os.Stat(s.cfg.AppDBPath)
	st := s.Live(State{Exists: err == nil})

	// counts without repairing: a torn draft is the holder's to fix, and this
	// session may not hold the library
	if n, err := vfs.CountEdits(s.cfg.OutputDir()); err != nil {
		st.Edits = 1 // unreadable: something is there, and execute will say what
	} else {
		st.Edits = n
	}

	d := s.db
	if d == nil {
		st.Refused = s.refused
		return st
	}
	st.Open = true
	// one database connection: counting now would wait out the whole re-plan,
	// or a scan's plan step, holding mu all the while
	if st.Replanning || st.Running == JobScan {
		return st
	}
	planned, _, err := execute.Pending(ctx, d)
	st.Planned = planned
	if err != nil {
		// A library we can't count is still a library; the caller keeps it
		// reachable and the screen behind it reports the real error.
		s.log.Warn("could not count the planned files", "error", err)
		st.Planned = 1
	} else if st.Sidecars, err = execute.PendingSidecars(ctx, d); err != nil {
		s.log.Warn("could not count the planned sidecars", "error", err)
		st.Sidecars = 0
	}
	if st.Placed, err = d.PlacedCount(ctx); err != nil {
		s.log.Warn("could not count the placed files", "error", err)
	}
	if row, err := vfs.LeftOutRow(ctx, d); err != nil {
		s.log.Warn("could not count the files left out", "error", err)
	} else {
		st.LeftOut = row.FileCount
	}
	if st.RulesWait, err = rulesWait(ctx, d, unlooked); err != nil {
		s.log.Warn("could not check the folder rules against the plan", "error", err)
	}
	return st
}

// WorkGroup tracks background work so shutdown can wait for it; work that
// would start after shutdown began is refused instead.
type WorkGroup struct {
	// mu is taken last: nothing else is locked while it is held, except the
	// non-blocking TryRLock in whileIdle and a Review's own snapshot lock.
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
	// library is read-held by work on the open library and write-held while
	// it is swapped or its plan is rewritten
	library sync.RWMutex
	// rewrites counts plan rewrites registered and not yet ended
	rewrites atomic.Int32
	// plan counts changes to the plan (see Plan)
	plan atomic.Uint64
	// job is the scan or copy running, "" for none; guarded by mu
	job Job
	// holds names the holds taken or waited for, oldest first (HoldLibrary);
	// guarded by mu
	holds []Job
}

// Job is work that changes the plan or what is placed, or takes the whole
// library (the holds): one at a time.
type Job string

const (
	JobScan  Job = "scan"
	JobCopy  Job = "copy"
	JobCheck Job = "check"

	// holds, see HoldLibrary
	JobSwitch  Job = "switch"
	JobDiscard Job = "discard"
	JobReset   Job = "reset"
	JobRestore Job = "restore"
)

// StartJob registers j on the open library, ended by done. It refuses once
// shutdown began (ErrClosing), while a re-plan waits or runs (ErrReplanning),
// and while another job runs or holds the library (*BusyError): a scan
// replacing the pending plan under a copy working through it would copy files the plan no longer holds.
// Plan moves on: anything built over the plan before the job is stale.
func (g *WorkGroup) StartJob(j Job) (done func(), err error) {
	g.mu.Lock()
	switch {
	case g.closed:
		err = ErrClosing
	case g.rewrites.Load() > 0:
		err = ErrReplanning
	case g.job != "":
		err = &BusyError{Job: g.job}
	case len(g.holds) > 0:
		err = &BusyError{Job: g.holds[0]}
	}
	if err != nil {
		g.mu.Unlock()
		return nil, err
	}
	g.job = j
	g.wg.Add(1)
	g.plan.Add(1)
	g.mu.Unlock()
	g.library.RLock()
	return func() {
		g.library.RUnlock()
		g.mu.Lock()
		g.job = ""
		g.mu.Unlock()
		g.wg.Done()
	}, nil
}

// Running is the job running on the library, "" for none.
func (g *WorkGroup) Running() Job {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.job
}

// Start registers one piece of work, ended by done, or reports false once shutdown began.
func (g *WorkGroup) Start() (done func(), ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return nil, false
	}
	g.wg.Add(1)
	return g.wg.Done, true
}

// StartOnLibrary is Start for a short read of the open library; the library
// can't be switched while it runs. It refuses once shutdown began
// (ErrClosing) and while a re-plan runs or waits (ErrReplanning), rather than
// wait the re-plan out.
func (g *WorkGroup) StartOnLibrary() (done func(), err error) {
	g.mu.Lock()
	switch {
	case g.closed:
		err = ErrClosing
	case g.rewrites.Load() > 0:
		err = ErrReplanning
	}
	if err != nil {
		g.mu.Unlock()
		return nil, err
	}
	g.wg.Add(1)
	stop := g.wg.Done
	g.mu.Unlock()
	g.library.RLock()
	return func() {
		g.library.RUnlock()
		stop()
	}, nil
}

// StartRewrite registers work that replaces the library's whole plan: from
// this call Rewriting is true until the work ends. The work moves Plan on just
// before it replaces the plan, so work that ends up keeping it stales no
// review. enter, called where the work runs, registers it with shutdown, waits
// for the work already on the library, then holds it alone: rewrites run one at
// a time and nothing else runs beside one. Shutdown waits only for a rewrite
// that entered, so one never entered can't hang it; both calls refuse once
// shutdown began (ErrClosing), and StartRewrite refuses while a job runs or
// holds the library (*BusyError).
func (g *WorkGroup) StartRewrite() (enter func() (done func(), err error), err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return nil, ErrClosing
	}
	if g.job != "" {
		return nil, &BusyError{Job: g.job}
	}
	if len(g.holds) > 0 {
		return nil, &BusyError{Job: g.holds[0]}
	}
	g.rewrites.Add(1)
	return func() (func(), error) {
		stop, ok := g.Start()
		if !ok {
			g.rewrites.Add(-1)
			return nil, ErrClosing
		}
		g.library.Lock()
		return func() {
			g.library.Unlock()
			g.rewrites.Add(-1)
			stop()
		}, nil
	}, nil
}

// Rewriting reports whether a plan rewrite is waiting or running.
func (g *WorkGroup) Rewriting() bool { return g.rewrites.Load() > 0 }

// Plan counts changes to the plan: a job registered, a re-plan, a switch,
// discard or restore. Anything built over the plan when Plan read n is stale
// once it reads more.
func (g *WorkGroup) Plan() uint64 { return g.plan.Load() }

// HoldLibrary takes the library from all work, as j. It is refused while a job
// (*BusyError naming it) or a re-plan (ErrReplanning) runs or waits, and waits
// out short reads (a review being built, a copy plan); no job or re-plan
// starts while it waits or holds.
func (g *WorkGroup) HoldLibrary(j Job) (release func(), err error) {
	g.mu.Lock()
	switch {
	case g.job != "":
		err = &BusyError{Job: g.job}
	case g.rewrites.Load() > 0:
		err = ErrReplanning
	}
	if err != nil {
		g.mu.Unlock()
		return nil, err
	}
	g.holds = append(g.holds, j)
	g.mu.Unlock()
	g.library.Lock()
	return func() {
		g.library.Unlock()
		g.mu.Lock()
		i := slices.Index(g.holds, j)
		g.holds = slices.Delete(g.holds, i, i+1)
		g.mu.Unlock()
	}, nil
}

// CloseAndWait refuses new work and waits for what is running.
func (g *WorkGroup) CloseAndWait() {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
	g.wg.Wait()
}
