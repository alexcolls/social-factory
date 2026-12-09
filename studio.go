package main

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Idea struct {
	Hook        string   `json:"hook"`
	VideoPrompt string   `json:"video_prompt"`
	Caption     string   `json:"caption"`
	Hashtags    []string `json:"hashtags"`
}

var ideasSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"ideas": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"hook":         map[string]any{"type": "string"},
					"video_prompt": map[string]any{"type": "string"},
					"caption":      map[string]any{"type": "string"},
					"hashtags":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				},
				"required":             []string{"hook", "video_prompt", "caption", "hashtags"},
				"additionalProperties": false,
			},
		},
	},
	"required":             []string{"ideas"},
	"additionalProperties": false,
}

const ideateSystem = `You plan short vertical (9:16) video clips for one social media account.
Each idea has: a hook (what grabs attention in the first second), a video_prompt for a text-to-video model
(concrete visuals, camera, lighting, motion, style; no on-screen text, no real people's likenesses, no logos),
a caption in the account's voice, and 3-6 hashtags without spaces.
Learn from the owner's past decisions: repeat what they approved, avoid what they rejected and why.
When posting results are given, lean toward what the audience responded to, within what the owner approves.`

func profile(acc Account) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Account: %s\nNiche: %s\nVoice: %s\nAudience: %s\nAvoid: %s\n", acc.Name, acc.Niche, acc.Voice, acc.Audience, acc.Avoid)
	if acc.StyleNotes != "" {
		fmt.Fprintf(&b, "\nStyle notes learned from the owner's reviews:\n%s\n", acc.StyleNotes)
	}
	return b.String()
}

type perf struct {
	Clip
	Stats
}

// performance ranks the account's posted clips by audience response, once their stats have had 2 days to settle.
// ponytail: score is likes + 3×replies summed over platforms (views aren't reported everywhere);
// normalize per platform if one network dwarfs the others.
func (a *App) performance(accountID int64, now time.Time) (top, bottom []perf, err error) {
	rows, err := a.db.Query(`SELECT `+clipCols+`, SUM(p.views), SUM(p.likes), SUM(p.replies)
		FROM clips c JOIN posts p ON p.clip_id=c.id
		WHERE c.account_id=? AND p.stats_at>0 AND p.published_at<?
		GROUP BY c.id ORDER BY SUM(p.likes)+3*SUM(p.replies) DESC, c.id LIMIT 200`,
		accountID, now.Add(-48*time.Hour).Unix())
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var all []perf
	for rows.Next() {
		var p perf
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

func perfSection(top, bottom []perf) string {
	if len(top) == 0 {
		return ""
	}
	var b strings.Builder
	line := func(p perf) {
		fmt.Fprintf(&b, "- prompt: %q caption: %q (likes %d, replies %d", p.VideoPrompt, p.Caption, p.Likes, p.Replies)
		if p.Views > 0 {
			fmt.Fprintf(&b, ", views %d", p.Views)
		}
		b.WriteString(")\n")
	}
	b.WriteString("\nBEST performing posted clips (the audience liked these most):\n")
	for _, p := range top {
		line(p)
	}
	b.WriteString("\nWORST performing posted clips:\n")
	for _, p := range bottom {
		line(p)
	}
	return b.String()
}

func ideationPrompt(acc Account, approved, rejected []Clip, performance string, n int) string {
	var b strings.Builder
	b.WriteString(profile(acc))
	if len(approved) > 0 {
		b.WriteString("\nRecently APPROVED by the owner:\n")
		for _, c := range approved {
			fmt.Fprintf(&b, "- prompt: %q caption: %q\n", c.VideoPrompt, c.Caption)
		}
	}
	if len(rejected) > 0 {
		b.WriteString("\nRecently REJECTED by the owner:\n")
		for _, c := range rejected {
			fmt.Fprintf(&b, "- prompt: %q caption: %q reason: %q tags: %q\n", c.VideoPrompt, c.Caption, c.Reason, c.Tags)
		}
	}
	b.WriteString(performance)
	fmt.Fprintf(&b, "\nPlan %d new, varied clip ideas.", n)
	return b.String()
}

func (a *App) ideate(ctx context.Context, acc Account, n int) ([]Idea, error) {
	approved, err := a.accountClips(acc.ID, `c.status='approved' ORDER BY c.reviewed_at DESC LIMIT 10`)
	if err != nil {
		return nil, err
	}
	rejected, err := a.accountClips(acc.ID, `c.status='rejected' ORDER BY c.reviewed_at DESC LIMIT 10`)
	if err != nil {
		return nil, err
	}
	top, bottom, err := a.performance(acc.ID, time.Now())
	if err != nil {
		return nil, err
	}
	var out struct{ Ideas []Idea }
	prompt := ideationPrompt(acc, approved, rejected, perfSection(top, bottom), n)
	if err := a.llm.JSON(ctx, acc.LLMModel, ideateSystem, prompt, "clip_ideas", ideasSchema, &out); err != nil {
		return nil, err
	}
	if len(out.Ideas) > n {
		out.Ideas = out.Ideas[:n]
	}
	return out.Ideas, nil
}

type usage struct {
	Pending, GeneratedToday int
	SpentToday              float64
}

func (a *App) usage(acc Account, now time.Time) (u usage, err error) {
	err = a.db.QueryRow(`SELECT
		COUNT(*) FILTER (WHERE status IN ('generating','pending')),
		COUNT(*) FILTER (WHERE created_at>=?), -- failures count too, so a broken model id can't retry all day
		COALESCE(SUM(cost_usd) FILTER (WHERE created_at>=?), 0)
		FROM clips WHERE account_id=?`, acc.DayStart(now).Unix(), acc.DayStart(now).Unix(), acc.ID).
		Scan(&u.Pending, &u.GeneratedToday, &u.SpentToday)
	return
}

// generate plans and submits up to n clips. force (the "Generate now" button) skips the queue
// and per-day count limits, never the budget.
func (a *App) generate(ctx context.Context, acc Account, n int, force bool, now time.Time) (int, error) {
	u, err := a.usage(acc, now)
	if err != nil {
		return 0, err
	}
	if !force {
		n = min(n, acc.QueueTarget-u.Pending, acc.GenPerDay-u.GeneratedToday)
	}
	if n <= 0 || u.SpentToday >= acc.DailyBudgetUSD {
		return 0, nil
	}
	ideas, err := a.ideate(ctx, acc, n)
	if err != nil {
		return 0, err
	}
	started := 0
	for _, idea := range ideas {
		body := videoBody(idea.VideoPrompt, acc.ClipSeconds)
		cost, err := a.hf.Estimate(ctx, acc.VideoModel, body)
		if err != nil {
			// ponytail: video estimate isn't documented for every model; assume a pricey clip so the budget still holds.
			slog.Warn("estimate failed, assuming fallback cost", "account", acc.ID, "err", err)
			cost = fallbackClipUSD
		}
		if u.SpentToday+cost > acc.DailyBudgetUSD {
			break
		}
		res, err := a.db.Exec(`INSERT INTO clips(account_id, status, hook, video_prompt, caption, hashtags, cost_usd, created_at)
			VALUES(?, 'generating', ?, ?, ?, ?, ?, ?)`,
			acc.ID, idea.Hook, idea.VideoPrompt, idea.Caption, hashtags(idea.Hashtags), cost, now.Unix())
		if err != nil {
			return started, err
		}
		id, _ := res.LastInsertId()
		reqID, err := a.hf.Submit(ctx, acc.VideoModel, body, "clip-"+strconv.FormatInt(id, 10))
		if err != nil {
			// Rejected submissions aren't charged.
			a.db.Exec(`UPDATE clips SET status='failed', cost_usd=0, error=? WHERE id=?`, err.Error(), id)
			return started, err
		}
		a.db.Exec(`UPDATE clips SET hf_request_id=? WHERE id=?`, reqID, id)
		u.SpentToday += cost
		started++
	}
	return started, nil
}

const fallbackClipUSD = 1.0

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

// pollGenerations moves finished Higgsfield requests into the review queue.
func (a *App) pollGenerations(ctx context.Context) {
	// A crash between saving a clip and submitting it leaves it without a request id; don't let it hold a queue slot forever.
	a.db.Exec(`UPDATE clips SET status='failed', error='submission lost' WHERE status='generating' AND hf_request_id='' AND created_at<?`,
		time.Now().Add(-10*time.Minute).Unix())
	clips, err := queryAll(a.db, scanClip, `SELECT `+clipCols+` FROM clips c WHERE c.status='generating' AND c.hf_request_id!=''`)
	if err != nil {
		slog.Error("list generating", "err", err)
		return
	}
	for _, c := range clips {
		s, err := a.hf.Status(ctx, c.HFRequestID)
		if err != nil {
			slog.Warn("higgsfield status", "clip", c.ID, "err", err)
			continue
		}
		switch s.Status {
		case "completed":
			if s.Video == nil || s.Video.URL == "" {
				a.failClip(c.ID, "completed without a video")
				continue
			}
			path := filepath.Join(a.cfg.DataDir, "clips", strconv.FormatInt(c.ID, 10)+".mp4")
			if err := download(ctx, s.Video.URL, path); err != nil {
				slog.Warn("download clip", "clip", c.ID, "err", err) // retried next tick
				continue
			}
			a.db.Exec(`UPDATE clips SET status='pending', video_path=? WHERE id=?`, path, c.ID)
		case "failed", "nsfw", "canceled":
			msg := s.Status
			if s.Error != nil {
				msg += ": " + *s.Error
			}
			a.failClip(c.ID, msg)
		}
	}
}

// failClip zeroes the cost: Higgsfield refunds failed, nsfw and canceled requests.
func (a *App) failClip(id int64, msg string) {
	a.db.Exec(`UPDATE clips SET status='failed', cost_usd=0, error=? WHERE id=?`, msg, id)
}

func (a *App) review(owner, clipID int64, approve bool, caption, hashtagsText, reason, tags string, now time.Time) error {
	c, err := a.clip(owner, clipID)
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
	_, err = a.db.Exec(`UPDATE clips SET status=?, caption=?, hashtags=?, reason=?, tags=?, reviewed_at=? WHERE id=?`,
		status, caption, hashtagsText, reason, tags, now.Unix(), c.ID)
	return err
}

const notesEvery = 10

const notesSystem = `You maintain short style notes for an AI that plans video clips for one social media account.
Rewrite the notes using the owner's latest approve/reject decisions and, when given, how posted clips performed:
keep what still holds, add new lessons, drop what the evidence contradicts. The owner's taste comes first. Max 12 bullet points, concrete and actionable.`

// refreshStyleNotes rewrites an account's notes once notesEvery new reviews have piled up.
func (a *App) refreshStyleNotes(ctx context.Context, acc Account, now time.Time) error {
	recent, err := a.accountClips(acc.ID, `c.status IN ('approved','rejected') AND c.reviewed_at>? ORDER BY c.reviewed_at`, acc.NotesUpdatedAt)
	if err != nil || len(recent) < notesEvery {
		return err
	}
	var b strings.Builder
	b.WriteString(profile(acc))
	b.WriteString("\nNew decisions:\n")
	for _, c := range recent {
		fmt.Fprintf(&b, "- %s: prompt %q caption %q", strings.ToUpper(c.Status), c.VideoPrompt, c.Caption)
		if c.Status == "rejected" {
			fmt.Fprintf(&b, " reason %q tags %q", c.Reason, c.Tags)
		}
		b.WriteString("\n")
	}
	top, bottom, err := a.performance(acc.ID, now)
	if err != nil {
		return err
	}
	b.WriteString(perfSection(top, bottom))
	var out struct {
		Notes string `json:"notes"`
	}
	schema := map[string]any{"type": "object", "properties": map[string]any{"notes": map[string]any{"type": "string"}},
		"required": []string{"notes"}, "additionalProperties": false}
	if err := a.llm.JSON(ctx, acc.LLMModel, notesSystem, b.String(), "style_notes", schema, &out); err != nil {
		return err
	}
	_, err = a.db.Exec(`UPDATE accounts SET style_notes=?, notes_updated_at=? WHERE id=?`,
		strings.TrimSpace(out.Notes), recent[len(recent)-1].ReviewedAt, acc.ID)
	return err
}

const replySystem = `You draft a reply to a comment on a social media post, in the account's voice.
Be brief (1-2 sentences), friendly and specific to the comment. Never claim to be human or argue.
If the comment is spam, abusive or needs no answer, return an empty reply.`

func (a *App) draftReply(ctx context.Context, acc Account, postText, comment string) (string, error) {
	var out struct {
		Reply string `json:"reply"`
	}
	schema := map[string]any{"type": "object", "properties": map[string]any{"reply": map[string]any{"type": "string"}},
		"required": []string{"reply"}, "additionalProperties": false}
	user := profile(acc) + "\nPost: " + postText + "\nComment: " + comment
	err := a.llm.JSON(ctx, acc.LLMModel, replySystem, user, "reply", schema, &out)
	return strings.TrimSpace(out.Reply), err
}
