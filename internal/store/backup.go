package store

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Backup writes a consistent snapshot of the live database into dest, copies the clip files dest
// doesn't have yet (clips never change once written), and keeps only the newest keep snapshots.
// APP_KEY is deliberately left out: the snapshot's OAuth tokens are encrypted with it, so store it
// somewhere else, like a password manager.
func (db *DB) Backup(clipsDir, dest string, now time.Time, keep int) (snapshot string, copied int, err error) {
	if err := os.MkdirAll(filepath.Join(dest, "clips"), 0o700); err != nil {
		return "", 0, err
	}
	snapshot = filepath.Join(dest, "factory-"+now.UTC().Format("20060102-150405")+".db")
	if _, err := db.Exec(`VACUUM INTO ?`, snapshot); err != nil {
		return "", 0, err
	}
	entries, err := os.ReadDir(clipsDir)
	if err != nil && !os.IsNotExist(err) {
		return snapshot, 0, err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".mp4") { // skips half-downloaded .part files
			continue
		}
		to := filepath.Join(dest, "clips", e.Name())
		if _, err := os.Stat(to); err == nil {
			continue
		}
		if err := copyFile(filepath.Join(clipsDir, e.Name()), to); err != nil {
			return snapshot, copied, err
		}
		copied++
	}
	old, _ := filepath.Glob(filepath.Join(dest, "factory-*.db")) // sorted, and the names sort by time
	for len(old) > keep {
		os.Remove(old[0])
		old = old[1:]
	}
	return snapshot, copied, nil
}

// copyFile writes through a temp file, so an interrupted backup never leaves a truncated clip behind.
func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to+".part", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(to + ".part")
		return err
	}
	return os.Rename(to+".part", to)
}
