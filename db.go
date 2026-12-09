package main

import (
	"database/sql"
	_ "embed"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schema string

func openDB(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	// ponytail: one connection serializes all writes; fine for one box, move to Postgres if it ever needs more.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		return nil, err
	}
	return db, nil
}

type scanner interface{ Scan(...any) error }

type Account struct {
	ID, OwnerID                         int64
	Name, Niche, Voice, Audience, Avoid string
	StyleNotes                          string
	NotesUpdatedAt                      int64
	LLMModel, VideoModel                string
	ClipSeconds, QueueTarget, GenPerDay int
	DailyBudgetUSD                      float64
	PostsPerDay, WindowStart, WindowEnd int
	TZ                                  string
	Active                              bool
}

const accountCols = `id, owner_id, name, niche, voice, audience, avoid, style_notes, notes_updated_at,
	llm_model, video_model, clip_seconds, queue_target, gen_per_day, daily_budget_usd,
	posts_per_day, window_start, window_end, tz, active`

func scanAccount(s scanner) (Account, error) {
	var a Account
	err := s.Scan(&a.ID, &a.OwnerID, &a.Name, &a.Niche, &a.Voice, &a.Audience, &a.Avoid, &a.StyleNotes, &a.NotesUpdatedAt,
		&a.LLMModel, &a.VideoModel, &a.ClipSeconds, &a.QueueTarget, &a.GenPerDay, &a.DailyBudgetUSD,
		&a.PostsPerDay, &a.WindowStart, &a.WindowEnd, &a.TZ, &a.Active)
	return a, err
}

func (a Account) Loc() *time.Location {
	if l, err := time.LoadLocation(a.TZ); err == nil {
		return l
	}
	return time.UTC
}

// DayStart is midnight of t's day in the account's time zone.
func (a Account) DayStart(t time.Time) time.Time {
	y, m, d := t.In(a.Loc()).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, a.Loc())
}

type Clip struct {
	ID, AccountID                                                        int64
	Status, Hook, VideoPrompt, Caption, Hashtags, HFRequestID, VideoPath string
	CostUSD                                                              float64
	Error, Reason, Tags                                                  string
	CreatedAt, ReviewedAt                                                int64
}

const clipCols = `c.id, c.account_id, c.status, c.hook, c.video_prompt, c.caption, c.hashtags, c.hf_request_id,
	c.video_path, c.cost_usd, c.error, c.reason, c.tags, c.created_at, c.reviewed_at`

func scanClip(s scanner) (Clip, error) {
	var c Clip
	err := s.Scan(&c.ID, &c.AccountID, &c.Status, &c.Hook, &c.VideoPrompt, &c.Caption, &c.Hashtags, &c.HFRequestID,
		&c.VideoPath, &c.CostUSD, &c.Error, &c.Reason, &c.Tags, &c.CreatedAt, &c.ReviewedAt)
	return c, err
}

// Text is the post text: caption plus hashtags, cut to limit runes (0 = no limit).
func (c Clip) Text(limit int) string {
	t := c.Caption
	if c.Hashtags != "" {
		t += "\n\n" + c.Hashtags
	}
	if r := []rune(t); limit > 0 && len(r) > limit {
		t = string(r[:limit])
	}
	return t
}

type Connection struct {
	ID, AccountID                int64
	Platform, ExternalID, Handle string
	TokenEnc                     []byte
}

type Post struct {
	ID, ClipID, ConnectionID       int64
	ExternalID, URL, Status, Error string
	PublishedAt                    int64
	Stats
	StatsAt int64
}

// Stats are a post's public numbers; Views is 0 where the platform doesn't report it.
type Stats struct{ Views, Likes, Replies int64 }

type Comment struct {
	ID, PostID                                        int64
	ExternalID, Author, AuthorID, Text, Draft, Status string
	Error                                             string
	CreatedAt                                         int64
}

func queryAll[T any](db *sql.DB, scan func(scanner) (T, error), q string, args ...any) ([]T, error) {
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

func scanConn(s scanner) (Connection, error) {
	var c Connection
	err := s.Scan(&c.ID, &c.AccountID, &c.Platform, &c.ExternalID, &c.Handle, &c.TokenEnc)
	return c, err
}

const connCols = `n.id, n.account_id, n.platform, n.external_id, n.handle, n.token_enc`

// Owner-scoped lookups: every handler goes through these, so another owner's id is just "not found".

func (a *App) account(owner, id int64) (Account, error) {
	return scanAccount(a.db.QueryRow(`SELECT `+accountCols+` FROM accounts WHERE id=? AND owner_id=?`, id, owner))
}

func (a *App) clip(owner, id int64) (Clip, error) {
	return scanClip(a.db.QueryRow(`SELECT `+clipCols+` FROM clips c JOIN accounts a ON a.id=c.account_id
		WHERE c.id=? AND a.owner_id=?`, id, owner))
}

func (a *App) accountClips(accountID int64, where string, args ...any) ([]Clip, error) {
	return queryAll(a.db, scanClip, `SELECT `+clipCols+` FROM clips c WHERE c.account_id=? AND `+where,
		append([]any{accountID}, args...)...)
}

func (a *App) connections(accountID int64) ([]Connection, error) {
	return queryAll(a.db, scanConn, `SELECT `+connCols+` FROM connections n WHERE n.account_id=? ORDER BY n.platform`, accountID)
}
