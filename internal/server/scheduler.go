package server

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/alexcolls/the-social-factory/internal/httpx"
	"github.com/alexcolls/the-social-factory/internal/platform"
	"github.com/alexcolls/the-social-factory/internal/store"
)

func (a *App) runScheduler(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	var lastComments time.Time
	for {
		now := time.Now()
		comments := now.Sub(lastComments) >= 15*time.Minute
		if comments {
			lastComments = now
		}
		a.tick(ctx, now, comments)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ponytail: jobs run one after another, so a slow upload delays the rest; add a worker pool per job if accounts grow.
func (a *App) tick(ctx context.Context, now time.Time, comments bool) {
	a.studio.PollGenerations(ctx)
	accs, err := store.QueryAll(a.db, store.ScanAccount, `SELECT `+store.AccountCols+` FROM accounts WHERE active=1`)
	if err != nil {
		slog.Error("list accounts", "err", err)
		return
	}
	for _, acc := range accs {
		if _, err := a.studio.Generate(ctx, acc, acc.QueueTarget, false, now); err != nil {
			slog.Warn("generate", "account", acc.ID, "err", err)
		}
		if err := a.studio.RefreshStyleNotes(ctx, acc, now); err != nil {
			slog.Warn("style notes", "account", acc.ID, "err", err)
		}
		a.publishDue(ctx, acc, now)
	}
	if comments {
		posts := a.recentPosts(now)
		a.pollComments(ctx, now, posts)
		a.pollStats(ctx, now, posts)
	}
}

// slotOpen spreads posts_per_day evenly over the posting window: post k is due once
// the window is k/posts_per_day through, and nothing posts outside the window.
func slotOpen(acc store.Account, now time.Time, postedToday int) bool {
	if postedToday >= acc.PostsPerDay || acc.WindowEnd <= acc.WindowStart {
		return false
	}
	y, m, d := now.In(acc.Loc()).Date()
	start := time.Date(y, m, d, acc.WindowStart, 0, 0, 0, acc.Loc())
	end := time.Date(y, m, d, acc.WindowEnd, 0, 0, 0, acc.Loc())
	slot := start.Add(end.Sub(start) * time.Duration(postedToday) / time.Duration(acc.PostsPerDay))
	return !now.Before(slot) && now.Before(end)
}

// publishDue posts the oldest approved clip that a connection hasn't had yet, when its slot is open.
// No approved clip means no post.
func (a *App) publishDue(ctx context.Context, acc store.Account, now time.Time) {
	conns, err := a.db.Connections(acc.ID)
	if err != nil {
		slog.Error("list connections", "account", acc.ID, "err", err)
		return
	}
	for _, conn := range conns {
		if _, ok := a.platforms[conn.Platform]; !ok {
			continue
		}
		var tried int // failed attempts count too, so a broken connection can't burn the whole drive in a day
		a.db.QueryRow(`SELECT COUNT(*) FROM posts WHERE connection_id=? AND published_at>=?`, conn.ID, acc.DayStart(now).Unix()).Scan(&tried)
		if !slotOpen(acc, now, tried) {
			continue
		}
		clip, err := store.ScanClip(a.db.QueryRow(`SELECT `+store.ClipCols+` FROM clips c
			WHERE c.account_id=? AND c.status='approved' AND c.video_path!=''
			AND NOT EXISTS (SELECT 1 FROM posts p WHERE p.clip_id=c.id AND p.connection_id=?)
			ORDER BY c.reviewed_at LIMIT 1`, acc.ID, conn.ID))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			slog.Error("next clip", "connection", conn.ID, "err", err)
			continue
		}
		a.publish(ctx, conn, clip, now)
	}
}

func (a *App) publish(ctx context.Context, conn store.Connection, clip store.Clip, now time.Time) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	var id, url string
	tok, err := a.token(ctx, conn)
	if err == nil {
		var data []byte
		// ponytail: whole clip in memory; short clips are a few MB, stream if long videos ever get added.
		if data, err = os.ReadFile(clip.VideoPath); err == nil {
			v := platform.Video{Data: data, URL: a.mediaURL(clip.ID, now.Add(2*time.Hour))}
			id, url, err = a.platforms[conn.Platform].Publish(ctx, tok, conn, clip, v)
		}
	}
	status, msg := "published", ""
	if he := (*httpx.Error)(nil); errors.As(err, &he) && he.Status == http.StatusUnauthorized {
		a.markConnection(conn.ID, "the platform rejected the login (401), reconnect "+conn.Platform)
	}
	if err != nil {
		status, msg = "failed", err.Error()
		slog.Warn("publish failed", "clip", clip.ID, "platform", conn.Platform, "err", err)
	}
	if _, err := a.db.Exec(`INSERT INTO posts(clip_id, connection_id, external_id, url, status, error, published_at)
		VALUES(?,?,?,?,?,?,?)`, clip.ID, conn.ID, id, url, status, msg, now.Unix()); err != nil {
		slog.Error("record post", "clip", clip.ID, "err", err)
	}
}

type postRow struct {
	post store.Post
	conn store.Connection
	clip store.Clip
}

// recentPosts are published posts from the last 14 days on active accounts: the ones worth checking for comments and stats.
func (a *App) recentPosts(now time.Time) []postRow {
	rows, err := a.db.Query(`SELECT p.id, p.external_id, p.stats_at, `+store.ConnCols+`, `+store.ClipCols+`
		FROM posts p JOIN connections n ON n.id=p.connection_id JOIN clips c ON c.id=p.clip_id
		JOIN accounts a ON a.id=n.account_id
		WHERE p.status='published' AND p.external_id!='' AND p.published_at>? AND a.active=1`,
		now.Add(-14*24*time.Hour).Unix())
	if err != nil {
		slog.Error("list posts", "err", err)
		return nil
	}
	defer rows.Close()
	var out []postRow
	for rows.Next() {
		var r postRow
		c := &r.clip
		dest := append([]any{&r.post.ID, &r.post.ExternalID, &r.post.StatsAt}, r.conn.Fields()...)
		dest = append(dest, &c.ID, &c.AccountID, &c.Status, &c.Hook, &c.VideoPrompt, &c.Caption, &c.Hashtags, &c.HFRequestID,
			&c.VideoPath, &c.CostUSD, &c.Error, &c.Reason, &c.Tags, &c.CreatedAt, &c.ReviewedAt)
		if err := rows.Scan(dest...); err != nil {
			slog.Error("scan post", "err", err)
			continue
		}
		out = append(out, r)
	}
	return out
}

// pollStats refreshes views, likes and replies twice a day; they feed the agent's next ideas.
// ponytail: every 12h for 14 days is ~28 reads per post; on X each read costs API credit.
func (a *App) pollStats(ctx context.Context, now time.Time, posts []postRow) {
	for _, r := range posts {
		p, ok := a.platforms[r.conn.Platform]
		if !ok || now.Unix()-r.post.StatsAt < 12*3600 {
			continue
		}
		tok, err := a.token(ctx, r.conn)
		if err != nil {
			continue
		}
		s, err := p.Stats(ctx, tok, r.conn, r.post.ExternalID)
		if errors.Is(err, platform.ErrUnsupported) {
			continue
		}
		if err != nil {
			slog.Warn("post stats", "post", r.post.ID, "err", err)
			continue
		}
		a.db.Exec(`UPDATE posts SET views=?, likes=?, replies=?, stats_at=? WHERE id=?`, s.Views, s.Likes, s.Replies, now.Unix(), r.post.ID)
	}
}

// pollComments pulls new comments on recent posts and drafts replies for the owner to approve.
func (a *App) pollComments(ctx context.Context, now time.Time, todo []postRow) {
	for _, r := range todo {
		p, ok := a.platforms[r.conn.Platform]
		if !ok {
			continue
		}
		tok, err := a.token(ctx, r.conn)
		if err != nil {
			slog.Warn("comments token", "connection", r.conn.ID, "err", err)
			continue
		}
		list, err := p.Comments(ctx, tok, r.conn, r.post.ExternalID)
		if errors.Is(err, platform.ErrUnsupported) {
			continue
		}
		if err != nil {
			slog.Warn("list comments", "post", r.post.ID, "err", err)
			continue
		}
		acc, err := store.ScanAccount(a.db.QueryRow(`SELECT `+store.AccountCols+` FROM accounts WHERE id=?`, r.conn.AccountID))
		if err != nil {
			continue
		}
		for _, cm := range list {
			if cm.AuthorID == r.conn.ExternalID || (cm.Author != "" && cm.Author == r.conn.Handle) {
				continue // the account's own replies
			}
			res, err := a.db.Exec(`INSERT OR IGNORE INTO comments(post_id, external_id, author, text, status, created_at)
				VALUES(?,?,?,?, 'new', ?)`, r.post.ID, cm.ExternalID, cm.Author, cm.Text, now.Unix())
			if err != nil {
				continue
			}
			if n, _ := res.RowsAffected(); n == 0 {
				continue // already seen
			}
			id, _ := res.LastInsertId()
			draft, err := a.studio.DraftReply(ctx, acc, r.clip.Text(0), cm.Text)
			if err != nil {
				a.db.Exec(`UPDATE comments SET error=? WHERE id=?`, err.Error(), id)
				continue
			}
			a.db.Exec(`UPDATE comments SET draft=?, status='drafted' WHERE id=?`, draft, id)
		}
	}
}
