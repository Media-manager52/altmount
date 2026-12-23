package metadata

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kipsilabs/altmount/internal/config"
	"github.com/robfig/cron/v3"
)

type BackupWorker struct {
	configGetter  config.ConfigGetter
	cronRunner    *cron.Cron
	workerCtx     context.Context
	workerCancel  context.CancelFunc
	workerMu      sync.Mutex
	workerRunning bool
	// running allows one backup at a time; catchUp is the one made at start.
	running sync.Mutex
	catchUp sync.WaitGroup
}

func NewBackupWorker(configGetter config.ConfigGetter) *BackupWorker {
	return &BackupWorker{
		configGetter: configGetter,
	}
}

func (w *BackupWorker) Start(ctx context.Context) error {
	w.workerMu.Lock()
	defer w.workerMu.Unlock()

	if w.workerRunning {
		return nil
	}

	cfg := w.configGetter()
	if cfg.Metadata.Backup.Enabled == nil || !*cfg.Metadata.Backup.Enabled {
		return nil
	}

	w.workerCtx, w.workerCancel = context.WithCancel(ctx)

	// Catch-up logic
	if w.shouldTriggerImmediateBackup(cfg.Metadata.Backup.Path) {
		w.catchUp.Go(w.performBackup)
	}

	w.cronRunner = cron.New(cron.WithLocation(time.UTC))
	if _, err := w.cronRunner.AddFunc(cfg.Metadata.Backup.Schedule, w.performBackup); err != nil {
		w.workerCancel()
		return fmt.Errorf("invalid backup schedule %q: %w", cfg.Metadata.Backup.Schedule, err)
	}
	w.cronRunner.Start()
	w.workerRunning = true

	slog.InfoContext(ctx, "Metadata backup worker started",
		"schedule", cfg.Metadata.Backup.Schedule,
		"keep_backups", cfg.Metadata.Backup.KeepBackups,
		"path", cfg.Metadata.Backup.Path)
	return nil
}

func (w *BackupWorker) shouldTriggerImmediateBackup(backupRoot string) bool {
	if _, err := os.ReadDir(backupRoot); err != nil {
		return false
	}
	newest := newestBackup(backupRoot)
	if newest == "" {
		return true
	}
	made, err := time.ParseInLocation(backupNameLayout, filepath.Base(newest), time.Local)
	return err != nil || time.Since(made) > 24*time.Hour || made.After(time.Now())
}

func (w *BackupWorker) Stop(ctx context.Context) {
	w.workerMu.Lock()
	defer w.workerMu.Unlock()

	if !w.workerRunning {
		return
	}

	w.workerCancel()
	cronCtx := w.cronRunner.Stop()
	<-cronCtx.Done()
	w.catchUp.Wait()
	w.cronRunner = nil
	w.workerRunning = false
	slog.InfoContext(ctx, "Metadata backup worker stopped")
}

// backupSource is a directory to walk plus the filename filter deciding which of
// its files belong in the backup.
type backupSource struct {
	path    string
	matches func(name string) bool
	// required stops the backup when the directory itself cannot be read.
	required bool
}

func isMetaFile(name string) bool {
	return strings.HasSuffix(name, ".meta")
}

func isNzbFile(name string) bool {
	return strings.HasSuffix(name, ".nzbz") || strings.HasSuffix(name, ".nzb")
}

// nzbStorePath mirrors importer.Service.GetNzbFolder: the persistent NZB store
// lives next to the database file.
func nzbStorePath(cfg *config.Config) string {
	if cfg.Database.Path == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(cfg.Database.Path), ".nzbs")
}

func (w *BackupWorker) performBackup() {
	if !w.running.TryLock() {
		slog.WarnContext(w.workerCtx, "Metadata backup skipped, the previous one is still running")
		return
	}
	defer w.running.Unlock()
	cfg := w.configGetter()
	backupRoot := cfg.Metadata.Backup.Path
	metadataDir := cfg.Metadata.RootPath

	timestamp := time.Now().Format(backupNameLayout)
	finalDir := filepath.Join(backupRoot, timestamp)
	// A backup is built under another name and renamed when it is whole, so an
	// interrupted one never counts as a backup.
	backupDir := finalDir + partialSuffix
	w.removeSuffixed(backupRoot, partialSuffix, "")
	previousDir := newestBackup(backupRoot)

	if err := os.MkdirAll(backupDir, 0755); err != nil {
		slog.ErrorContext(w.workerCtx, "Failed to create backup directory", "error", err, "path", backupDir)
		return
	}

	slog.InfoContext(w.workerCtx, "Starting metadata backup (copy)", "destination", finalDir)

	count, shared := 0, 0
	// incomplete is set when something could not be read. The copy is then
	// kept under a name that never counts as a backup.
	incomplete := false
	comparer := newFileComparer()

	// Roots to back up, each with the set of files it contributes.
	rootsToBackup := []backupSource{{path: metadataDir, matches: isMetaFile, required: true}}
	if cfg.Health.LibraryDir != nil && *cfg.Health.LibraryDir != "" {
		rootsToBackup = append(rootsToBackup, backupSource{path: *cfg.Health.LibraryDir, matches: isMetaFile})
	}
	// Persistent NZB store (configDir/.nzbs) holds the .nzbz files the queue and
	// stremio endpoints replay from; without them a restored metadata set has no
	// source NZB to fall back on.
	if nzbStoreDir := nzbStorePath(cfg); nzbStoreDir != "" {
		if previousDir != "" && !holdsFiles(nzbStoreDir) && holdsFiles(filepath.Join(previousDir, filepath.Base(nzbStoreDir))) {
			slog.WarnContext(w.workerCtx, "The NZB store is missing or empty, but the previous backup has it", "path", nzbStoreDir)
			incomplete = true
		} else if info, err := os.Stat(nzbStoreDir); err == nil && info.IsDir() {
			rootsToBackup = append(rootsToBackup, backupSource{path: nzbStoreDir, matches: isNzbFile, required: true})
		}
	}

	for _, root := range rootsToBackup {
		err := filepath.Walk(root.path, func(path string, info os.FileInfo, err error) error {
			if w.workerCtx != nil {
				select {
				case <-w.workerCtx.Done():
					return w.workerCtx.Err()
				default:
				}
			}

			if err != nil {
				if path == root.path && root.required {
					// A disk that is not mounted must not become an empty backup.
					return err
				}
				if !errors.Is(err, os.ErrPermission) && !errors.Is(err, os.ErrNotExist) {
					incomplete = true
				}
				// Tolerate per-entry errors (e.g. Windows system folders like
				// "System Volume Information" / "WindowsApps", or restricted
				// dirs on Linux) so a single permission failure doesn't abort
				// the entire backup.
				slog.WarnContext(w.workerCtx, "Skipping entry during metadata backup",
					"path", path, "error", err)
				if info != nil && info.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}

			if info.IsDir() {
				return nil
			}

			if !root.matches(info.Name()) {
				return nil
			}

			relPath, err := filepath.Rel(root.path, path)
			if err != nil {
				return err
			}

			// Add subdir prefix to avoid collisions
			if root.path != metadataDir {
				relPath = filepath.Join(filepath.Base(root.path), relPath)
			}
			destPath := filepath.Join(backupDir, relPath)

			if err := os.MkdirAll(filepath.Dir(destPath), 0755); err != nil {
				return err
			}

			count++
			if previousDir != "" && comparer.share(path, filepath.Join(previousDir, relPath), destPath) {
				shared++
				return nil
			}
			if err := w.copyFile(path, destPath); err != nil {
				if _, statErr := os.Lstat(path); errors.Is(statErr, os.ErrNotExist) {
					// Deleted since its folder was read.
					count--
					return nil
				}
				return err
			}
			return nil
		})

		if err != nil {
			if errors.Is(err, context.Canceled) {
				slog.InfoContext(w.workerCtx, "Metadata backup canceled")
			} else {
				slog.ErrorContext(w.workerCtx, "Failed to complete metadata backup", "error", err)
			}
			// Cleanup failed partial backup
			os.RemoveAll(backupDir)
			return
		}
		if root.path == metadataDir && count == 0 && previousDir != "" {
			slog.ErrorContext(w.workerCtx, "Metadata backup found no files, the earlier backups are kept", "path", metadataDir)
			os.RemoveAll(backupDir)
			return
		}
	}

	if incomplete {
		finalDir += incompleteSuffix
	}
	if err := renameWithRetry(backupDir, finalDir); err != nil {
		slog.ErrorContext(w.workerCtx, "Failed to complete metadata backup", "error", err)
		return
	}
	// Whatever was made now replaces an incomplete backup from before.
	w.removeSuffixed(backupRoot, incompleteSuffix, filepath.Base(finalDir))

	if incomplete {
		slog.WarnContext(w.workerCtx, "Metadata backup is incomplete because files could not be read, every earlier backup is kept",
			"destination", finalDir, "files", count)
		return
	}
	slog.InfoContext(w.workerCtx, "Metadata backup completed successfully",
		"files", count, "files_copied", count-shared, "files_shared", shared)
	w.cleanupOldBackups(backupRoot, filepath.Base(finalDir), cfg.GetMetadataBackupKeep())
}

// holdsFiles reports whether there is anything in dir.
func holdsFiles(dir string) bool {
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) > 0
}

const (
	backupNameLayout = "20060102-150405"
	partialSuffix    = ".partial"
	incompleteSuffix = ".incomplete"
)

// isBackupDir reports a finished backup; other folders in the backup root are
// not ours to compare with, count or delete.
func isBackupDir(entry os.DirEntry) bool {
	return entry.IsDir() && isBackupName(entry.Name())
}

func isBackupName(name string) bool {
	// time.Parse also accepts fractions of a second: "20260101-040000.1".
	_, err := time.Parse(backupNameLayout, name)
	return err == nil && len(name) == len(backupNameLayout)
}

// renameWithRetry waits out a scanner that holds a file open on Windows.
func renameWithRetry(from, to string) error {
	var err error
	for attempt := range 3 {
		if err = os.Rename(from, to); err == nil {
			return nil
		}
		time.Sleep(time.Duration(attempt+1) * time.Second)
	}
	return err
}

// newestBackup is the latest finished backup, or "".
func newestBackup(backupRoot string) string {
	entries, err := os.ReadDir(backupRoot)
	if err != nil {
		return ""
	}
	newest := ""
	for _, entry := range entries {
		if isBackupDir(entry) && entry.Name() > newest {
			newest = entry.Name()
		}
	}
	if newest == "" {
		return ""
	}
	return filepath.Join(backupRoot, newest)
}

// removeSuffixed clears unfinished backups: what a crash or restart left of one
// that was being made or removed, or an earlier incomplete one. It leaves keep.
func (w *BackupWorker) removeSuffixed(backupRoot, suffix, keep string) {
	entries, err := os.ReadDir(backupRoot)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name, found := strings.CutSuffix(entry.Name(), suffix)
		if !found || !entry.IsDir() || !isBackupName(name) || entry.Name() == keep {
			continue
		}
		if err := os.RemoveAll(filepath.Join(backupRoot, entry.Name())); err != nil {
			slog.WarnContext(w.workerCtx, "Failed to remove an unfinished backup", "error", err)
		}
	}
}

// fileComparer lets a backup share unchanged files with the previous one
// through hard links, so several backups take little more room than one.
type fileComparer struct{ left, right []byte }

func newFileComparer() *fileComparer {
	const size = 256 << 10
	return &fileComparer{left: make([]byte, size), right: make([]byte, size)}
}

// share links dst to the previous backup's copy when that copy still holds
// exactly what src holds. The content decides, not size and time: metadata is
// rewritten with its old modification time, and a copy that was damaged on
// disk must be replaced by a fresh one. It reports false when the file must be
// copied, also on a file system without hard links.
func (c *fileComparer) share(src, previous, dst string) bool {
	info, err := os.Lstat(previous)
	if err != nil || !info.Mode().IsRegular() || !c.same(src, previous) {
		return false
	}
	return os.Link(previous, dst) == nil
}

func (c *fileComparer) same(a, b string) bool {
	fileA, err := os.Open(a)
	if err != nil {
		return false
	}
	defer fileA.Close()
	fileB, err := os.Open(b)
	if err != nil {
		return false
	}
	defer fileB.Close()
	infoA, errA := fileA.Stat()
	infoB, errB := fileB.Stat()
	// The same inode is the live file itself, never a copy of it.
	if errA != nil || errB != nil || infoA.Size() != infoB.Size() || os.SameFile(infoA, infoB) {
		return false
	}
	for {
		readA, errA := io.ReadFull(fileA, c.left)
		readB, errB := io.ReadFull(fileB, c.right)
		if !bytes.Equal(c.left[:readA], c.right[:readB]) {
			return false
		}
		endA := errors.Is(errA, io.EOF) || errors.Is(errA, io.ErrUnexpectedEOF)
		endB := errors.Is(errB, io.EOF) || errors.Is(errB, io.ErrUnexpectedEOF)
		if endA && endB {
			return true
		}
		if errA != nil || errB != nil {
			return false
		}
	}
}

func (w *BackupWorker) copyFile(src, dst string) error {
	const maxRetries = 3
	var lastErr error

	for i := range maxRetries {
		if lastErr = copyFileOnce(src, dst); lastErr == nil {
			return nil
		}
		if errors.Is(lastErr, os.ErrNotExist) {
			break
		}
		time.Sleep(time.Duration(i+1) * time.Second)
	}

	return fmt.Errorf("failed to copy file: %w", lastErr)
}

// copyFileOnce always writes a new file. Two names can meet in one on a file
// system that ignores case, and dst may then already be a hard link: writing
// through it would change the earlier backups.
func copyFileOnce(src, dst string) error {
	sourceFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer sourceFile.Close()
	if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	destFile, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return err
	}
	_, err = io.Copy(destFile, sourceFile)
	// A full disk or a lost network share may only be reported here.
	return errors.Join(err, destFile.Close())
}

// cleanupOldBackups removes all but keep backups. The one just made always
// stays, also when a clock or time zone change gave an older one a later name.
func (w *BackupWorker) cleanupOldBackups(backupRoot, made string, keep int) {
	entries, err := os.ReadDir(backupRoot)
	if err != nil {
		slog.ErrorContext(w.workerCtx, "Failed to read backup directory for cleanup", "error", err)
		return
	}

	// The name is the time a backup was made; a folder's own time also moves
	// when something in it is deleted.
	var names []string
	for _, entry := range entries {
		if isBackupDir(entry) && entry.Name() != made {
			names = append(names, entry.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))

	for i := max(keep-1, 0); i < len(names); i++ {
		path := filepath.Join(backupRoot, names[i])
		slog.InfoContext(w.workerCtx, "Deleting old backup directory", "path", path)
		// Renamed first, so a half-deleted backup never counts as one.
		if err := renameWithRetry(path, path+partialSuffix); err != nil {
			slog.ErrorContext(w.workerCtx, "Failed to delete old backup directory", "error", err, "path", path)
			continue
		}
		if err := os.RemoveAll(path + partialSuffix); err != nil {
			slog.ErrorContext(w.workerCtx, "Failed to delete old backup directory", "error", err, "path", path)
		}
	}
}
