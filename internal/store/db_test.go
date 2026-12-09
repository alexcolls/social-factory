package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestOpenAddsColumnsToOlderDatabases(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	// connections as it shipped first, before expires_at and error.
	if _, err := old.Exec(`CREATE TABLE connections (id INTEGER PRIMARY KEY, account_id INTEGER NOT NULL, platform TEXT NOT NULL,
		external_id TEXT NOT NULL, handle TEXT NOT NULL DEFAULT '', token_enc BLOB NOT NULL, UNIQUE (account_id, platform, external_id));
		INSERT INTO connections(account_id, platform, external_id, token_enc) VALUES(1, 'x', 'me', x'00')`); err != nil {
		t.Fatal(err)
	}
	old.Close()

	for range 2 { // safe to run again on every start
		db, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		c, err := ScanConn(db.QueryRow(`SELECT ` + ConnCols + ` FROM connections n`))
		if err != nil || c.ExternalID != "me" || c.ExpiresAt != 0 || c.Error != "" {
			t.Fatalf("old row after upgrade: %+v err=%v", c, err)
		}
		db.Close()
	}
}
