package store

import "time"

// Account is one social media identity the owner runs: its profile, models, budget and posting schedule.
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

const AccountCols = `id, owner_id, name, niche, voice, audience, avoid, style_notes, notes_updated_at,
	llm_model, video_model, clip_seconds, queue_target, gen_per_day, daily_budget_usd,
	posts_per_day, window_start, window_end, tz, active`

func ScanAccount(s Scanner) (Account, error) {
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

// Clip is one generated video and its caption, from generation through the owner's review.
type Clip struct {
	ID, AccountID                                                        int64
	Status, Hook, VideoPrompt, Caption, Hashtags, HFRequestID, VideoPath string
	CostUSD                                                              float64
	Error, Reason, Tags                                                  string
	CreatedAt, ReviewedAt                                                int64
}

// ClipCols are the clip columns, from a table aliased "c".
const ClipCols = `c.id, c.account_id, c.status, c.hook, c.video_prompt, c.caption, c.hashtags, c.hf_request_id,
	c.video_path, c.cost_usd, c.error, c.reason, c.tags, c.created_at, c.reviewed_at`

func ScanClip(s Scanner) (Clip, error) {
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

// Connection is an account linked to one platform profile, with its OAuth token sealed by APP_KEY.
type Connection struct {
	ID, AccountID                int64
	Platform, ExternalID, Handle string
	TokenEnc                     []byte
	ExpiresAt                    int64  // when the login ends, if the platform says; 0 otherwise
	Error                        string // why the login stopped working; empty while it works
}

// ConnCols are the connection columns, from a table aliased "n", in Fields order.
const ConnCols = `n.id, n.account_id, n.platform, n.external_id, n.handle, n.token_enc, n.expires_at, n.error`

// Fields are scan targets for ConnCols, for queries that select a connection alongside other columns.
func (c *Connection) Fields() []any {
	return []any{&c.ID, &c.AccountID, &c.Platform, &c.ExternalID, &c.Handle, &c.TokenEnc, &c.ExpiresAt, &c.Error}
}

func ScanConn(s Scanner) (Connection, error) {
	var c Connection
	err := s.Scan(c.Fields()...)
	return c, err
}

// Post is one attempt to publish a clip on one connection.
type Post struct {
	ID, ClipID, ConnectionID       int64
	ExternalID, URL, Status, Error string
	PublishedAt                    int64
	Stats
	StatsAt int64
}

// Stats are a post's public numbers; Views is 0 where the platform doesn't report it.
type Stats struct{ Views, Likes, Replies int64 }

// Comment is someone else's comment on a post, with the reply drafted for the owner to send.
type Comment struct {
	ID, PostID                                        int64
	ExternalID, Author, AuthorID, Text, Draft, Status string
	Error                                             string
	CreatedAt                                         int64
}
