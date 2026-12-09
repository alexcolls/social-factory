// Package studio is the content agent. It plans clip ideas with an LLM, renders them with Higgsfield
// inside each account's daily budget, and learns from the owner's reviews and from how posts perform.
package studio

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/alexcolls/the-social-factory/internal/higgsfield"
	"github.com/alexcolls/the-social-factory/internal/httpx"
	"github.com/alexcolls/the-social-factory/internal/openrouter"
	"github.com/alexcolls/the-social-factory/internal/store"
)

type Studio struct {
	DB          *store.DB
	LLM         *openrouter.Client
	HF          *higgsfield.Client
	DataDir     string  // finished clips are saved in DataDir/clips
	OwnerCapUSD float64 // most one owner can spend in any 24 hours, across all their accounts
}

// notesEvery is how many new reviews it takes to rewrite an account's style notes.
const notesEvery = 10

// fallbackClipUSD is what a clip is assumed to cost when Higgsfield can't estimate it.
const fallbackClipUSD = 1.0

// Usage is what an account has queued and spent, and what its owner has spent overall.
type Usage struct {
	Pending, GeneratedToday int
	SpentToday              float64 // this account, since midnight in its time zone
	OwnerSpent, OwnerCap    float64 // all the owner's accounts, last 24 hours
}

func (s *Studio) Usage(acc store.Account, now time.Time) (u Usage, err error) {
	err = s.DB.QueryRow(`SELECT
		COUNT(*) FILTER (WHERE status IN ('generating','pending')),
		COUNT(*) FILTER (WHERE created_at>=?), -- failures count too, so a broken model id can't retry all day
		COALESCE(SUM(cost_usd) FILTER (WHERE created_at>=?), 0)
		FROM clips WHERE account_id=?`, acc.DayStart(now).Unix(), acc.DayStart(now).Unix(), acc.ID).
		Scan(&u.Pending, &u.GeneratedToday, &u.SpentToday)
	if err != nil {
		return
	}
	u.OwnerCap = s.OwnerCapUSD
	err = s.DB.QueryRow(`SELECT COALESCE(SUM(c.cost_usd), 0) FROM clips c JOIN accounts a ON a.id=c.account_id
		WHERE a.owner_id=? AND c.created_at>=?`, acc.OwnerID, now.Add(-24*time.Hour).Unix()).Scan(&u.OwnerSpent)
	return
}

// affordable reports whether one more clip at cost fits both the account's budget and the owner's cap.
// ponytail: checked, not locked; two generations racing can overshoot by one clip.
func (u Usage) affordable(acc store.Account, cost float64) bool {
	return u.SpentToday+cost <= acc.DailyBudgetUSD && u.OwnerSpent+cost <= u.OwnerCap
}

// Generate plans and submits up to n clips. force (the "Generate now" button) skips the queue
// and per-day count limits, never the account's budget or the owner's cap.
func (s *Studio) Generate(ctx context.Context, acc store.Account, n int, force bool, now time.Time) (int, error) {
	u, err := s.Usage(acc, now)
	if err != nil {
		return 0, err
	}
	if !force {
		n = min(n, acc.QueueTarget-u.Pending, acc.GenPerDay-u.GeneratedToday)
	}
	if n <= 0 || !u.affordable(acc, 0.01) { // nothing costs less than a cent; skip the LLM call when broke
		return 0, nil
	}
	ideas, err := s.ideate(ctx, acc, n)
	if err != nil {
		return 0, err
	}
	started := 0
	for _, idea := range ideas {
		body := higgsfield.VideoBody(idea.VideoPrompt, acc.ClipSeconds)
		cost, err := s.HF.Estimate(ctx, acc.VideoModel, body)
		if err != nil {
			// ponytail: video estimate isn't documented for every model; assume a pricey clip so the budget still holds.
			slog.Warn("estimate failed, assuming fallback cost", "account", acc.ID, "err", err)
			cost = fallbackClipUSD
		}
		if !u.affordable(acc, cost) {
			break
		}
		res, err := s.DB.Exec(`INSERT INTO clips(account_id, status, hook, video_prompt, caption, hashtags, cost_usd, created_at)
			VALUES(?, 'generating', ?, ?, ?, ?, ?, ?)`,
			acc.ID, idea.Hook, idea.VideoPrompt, idea.Caption, hashtags(idea.Hashtags), cost, now.Unix())
		if err != nil {
			return started, err
		}
		id, _ := res.LastInsertId()
		reqID, err := s.HF.Submit(ctx, acc.VideoModel, body, "clip-"+strconv.FormatInt(id, 10))
		if err != nil {
			// Rejected submissions aren't charged.
			s.DB.Exec(`UPDATE clips SET status='failed', cost_usd=0, error=? WHERE id=?`, err.Error(), id)
			return started, err
		}
		s.DB.Exec(`UPDATE clips SET hf_request_id=? WHERE id=?`, reqID, id)
		u.SpentToday += cost
		u.OwnerSpent += cost
		started++
	}
	return started, nil
}

func (s *Studio) ideate(ctx context.Context, acc store.Account, n int) ([]idea, error) {
	approved, err := s.DB.AccountClips(acc.ID, `c.status='approved' ORDER BY c.reviewed_at DESC LIMIT 10`)
	if err != nil {
		return nil, err
	}
	rejected, err := s.DB.AccountClips(acc.ID, `c.status='rejected' ORDER BY c.reviewed_at DESC LIMIT 10`)
	if err != nil {
		return nil, err
	}
	top, bottom, err := s.Performance(acc.ID, time.Now())
	if err != nil {
		return nil, err
	}
	var out struct{ Ideas []idea }
	prompt := ideationPrompt(acc, approved, rejected, perfSection(top, bottom), n)
	if err := s.LLM.JSON(ctx, acc.LLMModel, ideateSystem, prompt, "clip_ideas", ideasSchema, &out); err != nil {
		return nil, err
	}
	if len(out.Ideas) > n {
		out.Ideas = out.Ideas[:n]
	}
	return out.Ideas, nil
}

func hashtags(tags []string) string {
	var out []string
	for _, t := range tags {
		t = strings.Join(strings.Fields(t), "")
		if t == "" {
			continue
		}
		if !strings.HasPrefix(t, "#") {
			t = "#" + t
		}
		out = append(out, t)
	}
	return strings.Join(out, " ")
}

// PollGenerations moves finished Higgsfield requests into the review queue.
func (s *Studio) PollGenerations(ctx context.Context) {
	// A crash between saving a clip and submitting it leaves it without a request id; don't let it hold a queue slot forever.
	s.DB.Exec(`UPDATE clips SET status='failed', error='submission lost' WHERE status='generating' AND hf_request_id='' AND created_at<?`,
		time.Now().Add(-10*time.Minute).Unix())
	clips, err := store.QueryAll(s.DB, store.ScanClip, `SELECT `+store.ClipCols+` FROM clips c WHERE c.status='generating' AND c.hf_request_id!=''`)
	if err != nil {
		slog.Error("list generating", "err", err)
		return
	}
	for _, c := range clips {
		st, err := s.HF.Status(ctx, c.HFRequestID)
		if err != nil {
			slog.Warn("higgsfield status", "clip", c.ID, "err", err)
			continue
		}
		switch st.Status {
		case "completed":
			if st.Video == nil || st.Video.URL == "" {
				s.failClip(c.ID, "completed without a video")
				continue
			}
			path := filepath.Join(s.DataDir, "clips", strconv.FormatInt(c.ID, 10)+".mp4")
			if err := httpx.Download(ctx, st.Video.URL, path); err != nil {
				slog.Warn("download clip", "clip", c.ID, "err", err) // retried next tick
				continue
			}
			s.DB.Exec(`UPDATE clips SET status='pending', video_path=? WHERE id=?`, path, c.ID)
		case "failed", "nsfw", "canceled":
			msg := st.Status
			if st.Error != nil {
				msg += ": " + *st.Error
			}
			s.failClip(c.ID, msg)
		}
	}
}

// failClip zeroes the cost: Higgsfield refunds failed, nsfw and canceled requests.
func (s *Studio) failClip(id int64, msg string) {
	s.DB.Exec(`UPDATE clips SET status='failed', cost_usd=0, error=? WHERE id=?`, msg, id)
}

// Review records the owner's decision on one of their clips. Approved clips go to the drive and get posted.
func (s *Studio) Review(owner, clipID int64, approve bool, caption, hashtagsText, reason, tags string, now time.Time) error {
	c, err := s.DB.Clip(owner, clipID)
	if err != nil {
		return err
	}
	if c.Status != "pending" && c.Status != "approved" && c.Status != "rejected" {
		return fmt.Errorf("clip is %s", c.Status)
	}
	status := "rejected"
	if approve {
		status = "approved"
		reason = ""
	}
	_, err = s.DB.Exec(`UPDATE clips SET status=?, caption=?, hashtags=?, reason=?, tags=?, reviewed_at=? WHERE id=?`,
		status, caption, hashtagsText, reason, tags, now.Unix(), c.ID)
	return err
}

// Perf is a posted clip with its stats summed over every platform it went to.
type Perf struct {
	store.Clip
	store.Stats
}

// Performance ranks the account's posted clips by audience response, once their stats have had 2 days to settle.
// ponytail: score is likes + 3×replies summed over platforms (views aren't reported everywhere);
// normalize per platform if one network dwarfs the others.
func (s *Studio) Performance(accountID int64, now time.Time) (top, bottom []Perf, err error) {
	rows, err := s.DB.Query(`SELECT `+store.ClipCols+`, SUM(p.views), SUM(p.likes), SUM(p.replies)
		FROM clips c JOIN posts p ON p.clip_id=c.id
		WHERE c.account_id=? AND p.stats_at>0 AND p.published_at<?
		GROUP BY c.id ORDER BY SUM(p.likes)+3*SUM(p.replies) DESC, c.id LIMIT 200`,
		accountID, now.Add(-48*time.Hour).Unix())
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var all []Perf
	for rows.Next() {
		var p Perf
		c := &p.Clip
		if err := rows.Scan(&c.ID, &c.AccountID, &c.Status, &c.Hook, &c.VideoPrompt, &c.Caption, &c.Hashtags, &c.HFRequestID,
			&c.VideoPath, &c.CostUSD, &c.Error, &c.Reason, &c.Tags, &c.CreatedAt, &c.ReviewedAt,
			&p.Views, &p.Likes, &p.Replies); err != nil {
			return nil, nil, err
		}
		all = append(all, p)
	}
	k := min(5, len(all)/2) // with fewer than 2 ranked clips there's nothing to compare
	return all[:k], all[len(all)-k:], rows.Err()
}

// RefreshStyleNotes rewrites an account's notes once notesEvery new reviews have piled up.
func (s *Studio) RefreshStyleNotes(ctx context.Context, acc store.Account, now time.Time) error {
	recent, err := s.DB.AccountClips(acc.ID, `c.status IN ('approved','rejected') AND c.reviewed_at>? ORDER BY c.reviewed_at`, acc.NotesUpdatedAt)
	if err != nil || len(recent) < notesEvery {
		return err
	}
	top, bottom, err := s.Performance(acc.ID, now)
	if err != nil {
		return err
	}
	var out struct {
		Notes string `json:"notes"`
	}
	prompt := notesPrompt(acc, recent, perfSection(top, bottom))
	if err := s.LLM.JSON(ctx, acc.LLMModel, notesSystem, prompt, "style_notes", stringSchema("notes"), &out); err != nil {
		return err
	}
	_, err = s.DB.Exec(`UPDATE accounts SET style_notes=?, notes_updated_at=? WHERE id=?`,
		strings.TrimSpace(out.Notes), recent[len(recent)-1].ReviewedAt, acc.ID)
	return err
}

// DraftReply suggests a reply to a comment for the owner to edit and send; empty means "don't answer".
func (s *Studio) DraftReply(ctx context.Context, acc store.Account, postText, comment string) (string, error) {
	var out struct {
		Reply string `json:"reply"`
	}
	user := profile(acc) + "\nPost: " + postText + "\nComment: " + comment
	err := s.LLM.JSON(ctx, acc.LLMModel, replySystem, user, "reply", stringSchema("reply"), &out)
	return strings.TrimSpace(out.Reply), err
}
