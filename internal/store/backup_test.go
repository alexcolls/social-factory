package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBackupSnapshotsDatabaseAndCopiesNewClips(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(filepath.Join(dir, "factory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.Exec(`INSERT INTO owners(email, pw_hash) VALUES('a@x.io', 'h')`)
	clips, dest := filepath.Join(dir, "clips"), filepath.Join(dir, "backup")
	os.MkdirAll(clips, 0o700)
	os.WriteFile(filepath.Join(clips, "1.mp4"), []byte("clip-1"), 0o600)
	os.WriteFile(filepath.Join(clips, "2.mp4.part"), []byte("half"), 0o600)

	now := time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC)
	snap, copied, err := db.Backup(clips, dest, now, 2)
	if err != nil || copied != 1 {
		t.Fatalf("backup: copied=%d err=%v", copied, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "clips", "1.mp4")); string(b) != "clip-1" {
		t.Fatal("clip not copied")
	}
	if _, err := os.Stat(filepath.Join(dest, "clips", "2.mp4.part")); err == nil {
		t.Fatal("copied a half-downloaded clip")
	}
	restored, _ := sql.Open("sqlite", "file:"+snap)
	defer restored.Close()
	var email string
	if err := restored.QueryRow(`SELECT email FROM owners`).Scan(&email); err != nil || email != "a@x.io" {
		t.Fatalf("snapshot unreadable: %q %v", email, err)
	}

	// Later runs copy only new clips and keep the newest 2 snapshots.
	for i := 1; i <= 2; i++ {
		if _, copied, err := db.Backup(clips, dest, now.Add(time.Duration(i)*time.Hour), 2); err != nil || copied != 0 {
			t.Fatalf("run %d: copied=%d err=%v", i, copied, err)
		}
	}
	snaps, _ := filepath.Glob(filepath.Join(dest, "factory-*.db"))
	if len(snaps) != 2 || filepath.Base(snaps[0]) != "factory-20261209-040000.db" {
		t.Fatalf("snapshots kept: %v", snaps)
	}
}
