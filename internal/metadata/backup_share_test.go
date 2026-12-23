package metadata

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/kipsilabs/altmount/internal/config"
	"github.com/stretchr/testify/require"
)

type backupFixture struct {
	t              *testing.T
	metadata, root string
	worker         *BackupWorker
}

func newBackupFixture(t *testing.T) *backupFixture {
	t.Helper()
	f := &backupFixture{t: t, metadata: filepath.Join(t.TempDir(), "metadata"), root: filepath.Join(t.TempDir(), "backups")}
	enabled := true
	cfg := &config.Config{Metadata: config.MetadataConfig{RootPath: f.metadata, Backup: config.MetadataBackupConfig{
		Enabled: &enabled, Schedule: "0 3 * * *", KeepBackups: 3, Path: f.root,
	}}}
	f.worker = NewBackupWorker(func() *config.Config { return cfg })
	return f
}

func (f *backupFixture) write(name string, content []byte) string {
	f.t.Helper()
	path := filepath.Join(f.metadata, name)
	require.NoError(f.t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(f.t, os.WriteFile(path, content, 0o644))
	return path
}

// backup runs one backup and moves it to the given earlier day, so that the
// next one is a newer backup without waiting.
func (f *backupFixture) backup(day string) string {
	f.t.Helper()
	before := newestBackup(f.root)
	f.worker.performBackup()
	made := newestBackup(f.root)
	require.NotEqual(f.t, before, made)
	dated := filepath.Join(f.root, day+"-040000")
	require.NoError(f.t, os.Rename(made, dated))
	return dated
}

func sameInode(t *testing.T, a, b string) bool {
	t.Helper()
	infoA, err := os.Stat(a)
	require.NoError(t, err)
	infoB, err := os.Stat(b)
	require.NoError(t, err)
	return os.SameFile(infoA, infoB)
}

func TestBackupSharesUnchangedFilesOnly(t *testing.T) {
	f := newBackupFixture(t)
	big := bytes.Repeat([]byte("0123456789abcdef"), 40_000) // more than one buffer
	kept := f.write("movies/kept.meta", big)
	changed := f.write("movies/changed.meta", []byte("first"))
	f.write("empty.meta", nil)
	first := f.backup("20260101")

	// Metadata is rewritten with its old modification time.
	info, err := os.Stat(changed)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(changed, []byte("other"), 0o644))
	require.NoError(t, os.Chtimes(changed, info.ModTime(), info.ModTime()))
	f.write("movies/new.meta", []byte("new"))
	second := f.backup("20260102")

	require.True(t, sameInode(t, filepath.Join(first, "movies/kept.meta"), filepath.Join(second, "movies/kept.meta")))
	require.True(t, sameInode(t, filepath.Join(first, "empty.meta"), filepath.Join(second, "empty.meta")))
	require.False(t, sameInode(t, kept, filepath.Join(second, "movies/kept.meta")), "a backup must never share a file with the live data")
	for path, want := range map[string]string{
		filepath.Join(first, "movies/changed.meta"): "first", filepath.Join(second, "movies/changed.meta"): "other", filepath.Join(second, "movies/new.meta"): "new",
	} {
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, want, string(got), path)
	}

	// Removing the oldest backup leaves the shared files of the others whole.
	require.NoError(t, os.RemoveAll(first))
	got, err := os.ReadFile(filepath.Join(second, "movies/kept.meta"))
	require.NoError(t, err)
	require.Equal(t, big, got)
}

func TestBackupReplacesADamagedCopy(t *testing.T) {
	f := newBackupFixture(t)
	content := bytes.Repeat([]byte("abcdefgh"), 100_000)
	f.write("film.meta", content)
	first := filepath.Join(f.backup("20260101"), "film.meta")
	damaged := bytes.Clone(content)
	damaged[len(damaged)-1] ^= 1
	require.NoError(t, os.WriteFile(first, damaged, 0o644))

	second := filepath.Join(f.backup("20260102"), "film.meta")
	require.False(t, sameInode(t, first, second))
	got, err := os.ReadFile(second)
	require.NoError(t, err)
	require.Equal(t, content, got)
}

func TestBackupIgnoresInterruptedAndForeignFolders(t *testing.T) {
	f := newBackupFixture(t)
	f.write("film.meta", []byte("film"))
	partial := filepath.Join(f.root, "20990101-040000"+partialSuffix)
	foreign := filepath.Join(f.root, "20250101-040000.1")
	require.NoError(t, os.MkdirAll(partial, 0o755))
	require.NoError(t, os.MkdirAll(foreign, 0o755))
	require.Empty(t, newestBackup(f.root))
	require.True(t, f.worker.shouldTriggerImmediateBackup(f.root))

	for _, day := range []string{"20260101", "20260102", "20260103"} {
		f.backup(day)
	}
	f.worker.performBackup()
	require.NoDirExists(t, partial)
	require.DirExists(t, foreign)
	require.NoDirExists(t, filepath.Join(f.root, "20260101-040000"))
	require.DirExists(t, filepath.Join(f.root, "20260102-040000"))
}

// Two names can meet in one on a file system that ignores case. The second
// must not write through the link that the first one made.
func TestCopyNeverWritesThroughAnEarlierBackup(t *testing.T) {
	dir := t.TempDir()
	earlier, linked, src := filepath.Join(dir, "earlier"), filepath.Join(dir, "linked"), filepath.Join(dir, "src")
	require.NoError(t, os.WriteFile(earlier, []byte("earlier"), 0o644))
	require.NoError(t, os.WriteFile(src, []byte("second"), 0o644))
	require.NoError(t, os.Link(earlier, linked))
	require.NoError(t, (&BackupWorker{}).copyFile(src, linked))
	got, err := os.ReadFile(earlier)
	require.NoError(t, err)
	require.Equal(t, "earlier", string(got))
}

func TestBackupRunsOneAtATime(t *testing.T) {
	f := newBackupFixture(t)
	f.write("film.meta", []byte("film"))
	f.worker.running.Lock()
	f.worker.performBackup()
	require.Empty(t, newestBackup(f.root))
	f.worker.running.Unlock()
	f.worker.performBackup()
	require.NotEmpty(t, newestBackup(f.root))
}

func TestMissingOrEmptyMetadataKeepsTheBackups(t *testing.T) {
	f := newBackupFixture(t)
	f.write("film.meta", []byte("film"))
	// The upload store is on another disk and still there.
	cfg := f.worker.configGetter()
	cfg.Database.Path = filepath.Join(t.TempDir(), "altmount.db")
	store := filepath.Join(filepath.Dir(cfg.Database.Path), ".nzbs")
	require.NoError(t, os.MkdirAll(store, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(store, "film.nzbz"), []byte("nzb"), 0o644))
	kept := f.backup("20260101")
	require.NoError(t, os.RemoveAll(f.metadata))
	f.worker.performBackup() // the disk is not there
	require.NoError(t, os.MkdirAll(f.metadata, 0o755))
	f.worker.performBackup() // an empty mount point
	entries, err := os.ReadDir(f.root)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, kept, newestBackup(f.root))
}

func TestIncompleteBackupNeverReplacesAGoodOne(t *testing.T) {
	f := newBackupFixture(t)
	f.write("film.meta", []byte("film"))
	cfg := f.worker.configGetter()
	cfg.Metadata.Backup.KeepBackups = 1
	cfg.Database.Path = filepath.Join(t.TempDir(), "altmount.db")
	store := filepath.Join(filepath.Dir(cfg.Database.Path), ".nzbs")
	upload := filepath.Join(store, "film.nzbz")
	require.NoError(t, os.MkdirAll(store, 0o755))
	require.NoError(t, os.WriteFile(upload, []byte("nzb"), 0o644))
	good := f.backup("20260101")

	// The disk with the uploads is gone for a night.
	require.NoError(t, os.RemoveAll(store))
	f.worker.performBackup()
	require.Equal(t, good, newestBackup(f.root))
	require.FileExists(t, filepath.Join(good, ".nzbs/film.nzbz"))
	left, err := filepath.Glob(filepath.Join(f.root, "*"+incompleteSuffix))
	require.NoError(t, err)
	require.Len(t, left, 1)

	// Back again: the next backup is whole and replaces both.
	require.NoError(t, os.MkdirAll(store, 0o755))
	require.NoError(t, os.WriteFile(upload, []byte("nzb"), 0o644))
	f.worker.performBackup()
	entries, err := os.ReadDir(f.root)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.FileExists(t, filepath.Join(newestBackup(f.root), ".nzbs/film.nzbz"))
}

func TestTheNewBackupStaysAfterAClockChange(t *testing.T) {
	f := newBackupFixture(t)
	f.write("film.meta", []byte("film"))
	f.worker.configGetter().Metadata.Backup.KeepBackups = 1
	future := f.backup("20990101")
	require.True(t, f.worker.shouldTriggerImmediateBackup(f.root))
	f.worker.performBackup()
	require.NoDirExists(t, future)
	require.NotEmpty(t, newestBackup(f.root))
}
