// Package store is the SQLite database: the schema, the row types, and the owner-scoped lookups
// that every request goes through.
package store

import (
	"database/sql"
	_ "embed"
	"errors"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schema string

// DB embeds *sql.DB, so raw queries still read db.Exec, db.Query and db.QueryRow.
type DB struct{ *sql.DB }

// Open opens (or creates) the database at path and applies the schema.
func Open(path string) (*DB, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	// ponytail: one connection serializes all writes; fine for one box, move to Postgres if it ever needs more.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		return nil, err
	}
	return &DB{db}, nil
}

// NotFound reports whether err means there was no such row, or it belongs to another owner.
func NotFound(err error) bool { return errors.Is(err, sql.ErrNoRows) }

// Scanner is a *sql.Row or *sql.Rows.
type Scanner interface{ Scan(...any) error }

// QueryAll runs q and scans every row with scan.
func QueryAll[T any](db *DB, scan func(Scanner) (T, error), q string, args ...any) ([]T, error) {
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Owner-scoped lookups: every handler goes through these, so another owner's id is just "not found".

func (db *DB) Account(owner, id int64) (Account, error) {
	return ScanAccount(db.QueryRow(`SELECT `+AccountCols+` FROM accounts WHERE id=? AND owner_id=?`, id, owner))
}

func (db *DB) Clip(owner, id int64) (Clip, error) {
	return ScanClip(db.QueryRow(`SELECT `+ClipCols+` FROM clips c JOIN accounts a ON a.id=c.account_id
		WHERE c.id=? AND a.owner_id=?`, id, owner))
}

// AccountClips lists an account's clips; where filters and orders them (the clips table is "c").
func (db *DB) AccountClips(accountID int64, where string, args ...any) ([]Clip, error) {
	return QueryAll(db, ScanClip, `SELECT `+ClipCols+` FROM clips c WHERE c.account_id=? AND `+where,
		append([]any{accountID}, args...)...)
}

func (db *DB) Connections(accountID int64) ([]Connection, error) {
	return QueryAll(db, ScanConn, `SELECT `+ConnCols+` FROM connections n WHERE n.account_id=? ORDER BY n.platform`, accountID)
}
