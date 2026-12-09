package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

//go:embed templates.html
var templatesFS embed.FS

var tmpl = template.Must(template.New("").Funcs(template.FuncMap{
	"list": func(s ...string) []string { return s },
	"date": func(unix int64) string {
		if unix == 0 {
			return ""
		}
		return time.Unix(unix, 0).Format("Jan 2 15:04")
	},
}).ParseFS(templatesFS, "templates.html"))

func (a *App) routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) { a.authPage(w, "login", "") })
	m.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		if !a.login(w, r.FormValue("email"), r.FormValue("password")) {
			w.WriteHeader(http.StatusUnauthorized)
			a.authPage(w, "login", "Wrong email or password.")
			return
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	m.HandleFunc("GET /signup", func(w http.ResponseWriter, r *http.Request) {
		if a.cfg.SignupCode == "" {
			http.NotFound(w, r)
			return
		}
		a.authPage(w, "signup", "")
	})
	m.HandleFunc("POST /signup", a.signup)
	m.HandleFunc("POST /logout", func(w http.ResponseWriter, r *http.Request) {
		a.logout(w, r)
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	})
	m.HandleFunc("GET /{$}", a.authed(a.home))
	m.HandleFunc("POST /accounts", a.authed(a.createAccount))
	m.HandleFunc("GET /accounts/{id}", a.authed(a.accountPage))
	m.HandleFunc("POST /accounts/{id}", a.authed(a.saveAccount))
	m.HandleFunc("POST /accounts/{id}/delete", a.authed(a.deleteAccount))
	m.HandleFunc("POST /accounts/{id}/generate", a.authed(a.generateNow))
	m.HandleFunc("POST /clips/{id}/review", a.authed(a.reviewClip))
	m.HandleFunc("GET /clips/{id}/video", a.authed(a.video))
	m.HandleFunc("POST /posts/{id}/retry", a.authed(a.retryPost))
	m.HandleFunc("POST /comments/{id}", a.authed(a.answerComment))
	m.HandleFunc("POST /connections/{id}/delete", a.authed(a.deleteConnection))
	m.HandleFunc("GET /media/{file}", a.media) // signed, public: platforms that fetch by URL
	m.HandleFunc("GET /connect/{platform}", a.authed(a.connect))
	m.HandleFunc("GET /oauth/{platform}/callback", a.authed(a.oauthCallback))
	return m
}

func render(w http.ResponseWriter, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := tmpl.ExecuteTemplate(w, name, data); err != nil {
		slog.Error("render", "template", name, "err", err)
	}
}

func httpErr(w http.ResponseWriter, err error) {
	if notFound(err) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	slog.Error("request failed", "err", err)
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

var modelPath = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*(/[a-z0-9._-]+)*$`)

// back returns to the page the form was on (same host only).
func back(w http.ResponseWriter, r *http.Request) {
	dest := "/"
	if u, err := url.Parse(r.Referer()); err == nil && u.Host == r.Host {
		dest = u.RequestURI()
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

func pathID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

func (a *App) home(w http.ResponseWriter, r *http.Request, owner int64) {
	accs, err := queryAll(a.db, scanAccount, `SELECT `+accountCols+` FROM accounts WHERE owner_id=? ORDER BY name`, owner)
	if err != nil {
		httpErr(w, err)
		return
	}
	render(w, "home", accs)
}

func (a *App) createAccount(w http.ResponseWriter, r *http.Request, owner int64) {
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		http.Error(w, "name is required", http.StatusBadRequest)
		return
	}
	res, err := a.db.Exec(`INSERT INTO accounts(owner_id, name, llm_model, video_model) VALUES(?,?,?,?)`,
		owner, name, a.cfg.DefaultLLM, a.cfg.DefaultVideo)
	if err != nil {
		httpErr(w, err)
		return
	}
	id, _ := res.LastInsertId()
	http.Redirect(w, r, fmt.Sprintf("/accounts/%d?tab=settings", id), http.StatusSeeOther)
}

type accountView struct {
	Account   Account
	Tab       string
	Usage     usage
	Clips     []Clip
	Conns     []Connection
	Posts     map[int64][]postView // by clip id
	Comments  []commentView
	Platforms []string // configured, connectable
	Error     string
}

type postView struct {
	Post
	Platform, Handle string
}

type commentView struct {
	Comment
	Platform, PostURL string
}

func (a *App) accountPage(w http.ResponseWriter, r *http.Request, owner int64) {
	a.renderAccount(w, r, owner, "")
}

func (a *App) renderAccount(w http.ResponseWriter, r *http.Request, owner int64, errMsg string) {
	acc, err := a.account(owner, pathID(r))
	if err != nil {
		httpErr(w, err)
		return
	}
	v := accountView{Account: acc, Tab: r.FormValue("tab"), Error: errMsg}
	if v.Usage, err = a.usage(acc, time.Now()); err != nil {
		httpErr(w, err)
		return
	}
	switch v.Tab {
	case "settings":
		if v.Conns, err = a.connections(acc.ID); err != nil {
			httpErr(w, err)
			return
		}
		for name := range a.platforms {
			v.Platforms = append(v.Platforms, name)
		}
		slices.Sort(v.Platforms)
	case "drive":
		v.Clips, err = a.accountClips(acc.ID, `c.status='approved' ORDER BY c.reviewed_at DESC`)
		if err == nil {
			v.Posts, err = a.postsByClip(acc.ID)
		}
	case "inbox":
		v.Comments, err = a.inbox(acc.ID)
	case "history":
		v.Clips, err = a.accountClips(acc.ID, `c.status IN ('rejected','failed') ORDER BY c.id DESC LIMIT 100`)
	default:
		v.Tab = "queue"
		v.Clips, err = a.accountClips(acc.ID, `c.status IN ('generating','pending') ORDER BY c.id`)
	}
	if err != nil {
		httpErr(w, err)
		return
	}
	render(w, "account", v)
}

func (a *App) postsByClip(accountID int64) (map[int64][]postView, error) {
	rows, err := a.db.Query(`SELECT p.id, p.clip_id, p.connection_id, p.external_id, p.url, p.status, p.error, p.published_at,
		p.views, p.likes, p.replies, p.stats_at, n.platform, n.handle
		FROM posts p JOIN connections n ON n.id=p.connection_id WHERE n.account_id=? ORDER BY p.published_at`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]postView{}
	for rows.Next() {
		var p postView
		if err := rows.Scan(&p.ID, &p.ClipID, &p.ConnectionID, &p.ExternalID, &p.URL, &p.Status, &p.Error, &p.PublishedAt,
			&p.Views, &p.Likes, &p.Replies, &p.StatsAt, &p.Platform, &p.Handle); err != nil {
			return nil, err
		}
		out[p.ClipID] = append(out[p.ClipID], p)
	}
	return out, rows.Err()
}

func (a *App) inbox(accountID int64) ([]commentView, error) {
	return queryAll(a.db, func(s scanner) (commentView, error) {
		var c commentView
		err := s.Scan(&c.ID, &c.PostID, &c.ExternalID, &c.Author, &c.Text, &c.Draft, &c.Status, &c.Error, &c.CreatedAt, &c.Platform, &c.PostURL)
		return c, err
	}, `SELECT m.id, m.post_id, m.external_id, m.author, m.text, m.draft, m.status, m.error, m.created_at, n.platform, p.url
		FROM comments m JOIN posts p ON p.id=m.post_id JOIN connections n ON n.id=p.connection_id
		WHERE n.account_id=? AND m.status IN ('new','drafted') ORDER BY m.created_at`, accountID)
}

// saveAccount validates the settings form; bad input re-renders with a message.
func (a *App) saveAccount(w http.ResponseWriter, r *http.Request, owner int64) {
	acc, err := a.account(owner, pathID(r))
	if err != nil {
		httpErr(w, err)
		return
	}
	var bad []string
	num := func(field string, lo, hi int) int {
		n, err := strconv.Atoi(r.FormValue(field))
		if err != nil || n < lo || n > hi {
			bad = append(bad, fmt.Sprintf("%s must be %d–%d", field, lo, hi))
		}
		return n
	}
	acc.Name = strings.TrimSpace(r.FormValue("name"))
	acc.Niche, acc.Voice = r.FormValue("niche"), r.FormValue("voice")
	acc.Audience, acc.Avoid, acc.StyleNotes = r.FormValue("audience"), r.FormValue("avoid"), r.FormValue("style_notes")
	acc.LLMModel, acc.VideoModel = strings.TrimSpace(r.FormValue("llm_model")), strings.Trim(strings.TrimSpace(r.FormValue("video_model")), "/")
	acc.ClipSeconds = num("clip_seconds", 3, 15)
	acc.QueueTarget = num("queue_target", 0, 50)
	acc.GenPerDay = num("gen_per_day", 0, 50)
	acc.PostsPerDay = num("posts_per_day", 0, 3)
	acc.WindowStart = num("window_start", 0, 23)
	acc.WindowEnd = num("window_end", 1, 24)
	acc.TZ = strings.TrimSpace(r.FormValue("tz"))
	acc.Active = r.FormValue("active") == "on"
	budget, err := strconv.ParseFloat(r.FormValue("daily_budget_usd"), 64)
	if err != nil || budget < 0 || budget > 1000 {
		bad = append(bad, "daily budget must be 0–1000")
	}
	acc.DailyBudgetUSD = budget
	if acc.Name == "" || acc.LLMModel == "" || acc.VideoModel == "" {
		bad = append(bad, "name, LLM model and video model are required")
	}
	if !modelPath.MatchString(acc.VideoModel) || strings.Contains(acc.VideoModel, "..") {
		bad = append(bad, "video model must be a Higgsfield model path like kling-video/v3.0/pro/text-to-video")
	}
	if acc.WindowEnd <= acc.WindowStart {
		bad = append(bad, "posting window must end after it starts")
	}
	if _, err := time.LoadLocation(acc.TZ); err != nil {
		bad = append(bad, "unknown time zone "+acc.TZ)
	}
	if len(bad) > 0 {
		r.Form.Set("tab", "settings")
		w.WriteHeader(http.StatusBadRequest)
		a.renderAccount(w, r, owner, strings.Join(bad, "; "))
		return
	}
	_, err = a.db.Exec(`UPDATE accounts SET name=?, niche=?, voice=?, audience=?, avoid=?, style_notes=?, llm_model=?, video_model=?,
		clip_seconds=?, queue_target=?, gen_per_day=?, daily_budget_usd=?, posts_per_day=?, window_start=?, window_end=?, tz=?, active=?
		WHERE id=? AND owner_id=?`,
		acc.Name, acc.Niche, acc.Voice, acc.Audience, acc.Avoid, acc.StyleNotes, acc.LLMModel, acc.VideoModel,
		acc.ClipSeconds, acc.QueueTarget, acc.GenPerDay, acc.DailyBudgetUSD, acc.PostsPerDay, acc.WindowStart, acc.WindowEnd, acc.TZ, acc.Active,
		acc.ID, owner)
	if err != nil {
		httpErr(w, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/accounts/%d?tab=settings", acc.ID), http.StatusSeeOther)
}

func (a *App) deleteAccount(w http.ResponseWriter, r *http.Request, owner int64) {
	acc, err := a.account(owner, pathID(r))
	if err != nil {
		httpErr(w, err)
		return
	}
	clips, err := a.accountClips(acc.ID, `c.video_path!=''`)
	if err == nil {
		_, err = a.db.Exec(`DELETE FROM accounts WHERE id=? AND owner_id=?`, acc.ID, owner)
	}
	if err != nil {
		httpErr(w, err)
		return
	}
	for _, c := range clips {
		os.Remove(c.VideoPath)
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *App) generateNow(w http.ResponseWriter, r *http.Request, owner int64) {
	acc, err := a.account(owner, pathID(r))
	if err != nil {
		httpErr(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	n, err := a.generate(ctx, acc, 1, true, time.Now())
	if err == nil && n == 0 {
		err = errors.New("nothing started: today's budget is used up")
	}
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		a.renderAccount(w, r, owner, "Generate failed: "+err.Error())
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/accounts/%d", acc.ID), http.StatusSeeOther)
}

func (a *App) reviewClip(w http.ResponseWriter, r *http.Request, owner int64) {
	err := a.review(owner, pathID(r), r.FormValue("action") == "approve",
		strings.TrimSpace(r.FormValue("caption")), strings.TrimSpace(r.FormValue("hashtags")),
		strings.TrimSpace(r.FormValue("reason")), strings.Join(r.Form["tags"], ","), time.Now())
	if err != nil {
		httpErr(w, err)
		return
	}
	back(w, r)
}

func (a *App) video(w http.ResponseWriter, r *http.Request, owner int64) {
	c, err := a.clip(owner, pathID(r))
	if err != nil || c.VideoPath == "" {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, c.VideoPath)
}

func (a *App) retryPost(w http.ResponseWriter, r *http.Request, owner int64) {
	_, err := a.db.Exec(`DELETE FROM posts WHERE id=? AND status='failed' AND connection_id IN
		(SELECT n.id FROM connections n JOIN accounts a ON a.id=n.account_id WHERE a.owner_id=?)`, pathID(r), owner)
	if err != nil {
		httpErr(w, err)
		return
	}
	back(w, r)
}

func (a *App) deleteConnection(w http.ResponseWriter, r *http.Request, owner int64) {
	_, err := a.db.Exec(`DELETE FROM connections WHERE id=? AND account_id IN (SELECT id FROM accounts WHERE owner_id=?)`, pathID(r), owner)
	if err != nil {
		httpErr(w, err)
		return
	}
	back(w, r)
}

// answerComment sends the owner's (possibly edited) reply, or ignores the comment.
func (a *App) answerComment(w http.ResponseWriter, r *http.Request, owner int64) {
	var cm Comment
	var conn Connection
	err := a.db.QueryRow(`SELECT m.id, m.external_id, m.status, `+connCols+`
		FROM comments m JOIN posts p ON p.id=m.post_id JOIN connections n ON n.id=p.connection_id
		JOIN accounts a ON a.id=n.account_id WHERE m.id=? AND a.owner_id=?`, pathID(r), owner).
		Scan(&cm.ID, &cm.ExternalID, &cm.Status, &conn.ID, &conn.AccountID, &conn.Platform, &conn.ExternalID, &conn.Handle, &conn.TokenEnc)
	if err != nil {
		httpErr(w, err)
		return
	}
	if r.FormValue("action") == "ignore" {
		a.db.Exec(`UPDATE comments SET status='ignored' WHERE id=?`, cm.ID)
		back(w, r)
		return
	}
	text := strings.TrimSpace(r.FormValue("draft"))
	if text == "" || cm.Status == "sent" {
		http.Error(w, "nothing to send", http.StatusBadRequest)
		return
	}
	p, ok := a.platforms[conn.Platform]
	if !ok {
		http.Error(w, conn.Platform+" is not configured", http.StatusBadRequest)
		return
	}
	tok, err := a.token(r.Context(), conn)
	if err == nil {
		err = p.Reply(r.Context(), tok, conn, cm.ExternalID, text)
	}
	if err != nil {
		a.db.Exec(`UPDATE comments SET draft=?, error=? WHERE id=?`, text, err.Error(), cm.ID)
	} else {
		a.db.Exec(`UPDATE comments SET draft=?, status='sent', error='' WHERE id=?`, text, cm.ID)
	}
	back(w, r)
}

// mediaURL is an expiring public link to a clip, for APIs (Instagram) that download the video themselves.
func (a *App) mediaURL(clipID int64, exp time.Time) string {
	return fmt.Sprintf("%s/media/%d-%d-%s.mp4", a.cfg.BaseURL, clipID, exp.Unix(), a.mediaSig(clipID, exp.Unix()))
}

func (a *App) mediaSig(clipID, exp int64) string {
	k := sha256.Sum256(append([]byte("media-url:"), a.cfg.Key...)) // separate key from token encryption
	m := hmac.New(sha256.New, k[:])
	fmt.Fprintf(m, "%d.%d", clipID, exp)
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (a *App) media(w http.ResponseWriter, r *http.Request) {
	parts := strings.SplitN(strings.TrimSuffix(r.PathValue("file"), ".mp4"), "-", 3)
	if len(parts) != 3 {
		http.NotFound(w, r)
		return
	}
	id, err1 := strconv.ParseInt(parts[0], 10, 64)
	exp, err2 := strconv.ParseInt(parts[1], 10, 64)
	if err1 != nil || err2 != nil || time.Now().Unix() > exp ||
		!hmac.Equal([]byte(parts[2]), []byte(a.mediaSig(id, exp))) {
		http.NotFound(w, r)
		return
	}
	var path string
	if a.db.QueryRow(`SELECT video_path FROM clips WHERE id=? AND status='approved'`, id).Scan(&path) != nil || path == "" {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, path)
}

func (a *App) authPage(w http.ResponseWriter, mode, msg string) {
	render(w, "login", map[string]any{"Mode": mode, "Error": msg, "Signup": a.cfg.SignupCode != ""})
}

// signup needs the operator's invite code: every owner spends the server's OpenRouter and Higgsfield credit.
func (a *App) signup(w http.ResponseWriter, r *http.Request) {
	if a.cfg.SignupCode == "" {
		http.NotFound(w, r)
		return
	}
	fail := func(code int, msg string) {
		w.WriteHeader(code)
		a.authPage(w, "signup", msg)
	}
	// One shared counter for wrong codes: guessing is slowed for everyone, real codes still work after the window.
	if lockedOut("signup-code", time.Now(), false) {
		fail(http.StatusTooManyRequests, "Too many wrong invite codes. Try again in 15 minutes.")
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("code")), []byte(a.cfg.SignupCode)) != 1 {
		lockedOut("signup-code", time.Now(), true)
		fail(http.StatusForbidden, "Wrong invite code.")
		return
	}
	email, pw := r.FormValue("email"), r.FormValue("password")
	if err := a.addOwner(email, pw, false); err != nil {
		fail(http.StatusBadRequest, err.Error())
		return
	}
	a.login(w, email, pw)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
