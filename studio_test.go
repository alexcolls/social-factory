package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

// fakeAPIs stands in for OpenRouter and Higgsfield, counting video submissions.
type fakeAPIs struct {
	srv      *httptest.Server
	submits  atomic.Int32
	llmCalls atomic.Int32
}

func newFakeAPIs(t *testing.T) *fakeAPIs {
	f := &fakeAPIs{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /llm/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		f.llmCalls.Add(1)
		content, _ := json.Marshal(map[string]any{"ideas": []Idea{
			{Hook: "latte art in 3s", VideoPrompt: "macro shot of milk pouring", Caption: "Watch this", Hashtags: []string{"coffee", "#latteart"}},
			{Hook: "second", VideoPrompt: "steam close-up", Caption: "Two", Hashtags: []string{"coffee"}},
		}})
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": string(content)}}}})
	})
	mux.HandleFunc("POST /hf/estimate/", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"usd":"0.50"}`))
	})
	mux.HandleFunc("POST /hf/kling-video/v3.0/pro/text-to-video", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Key k:s" {
			http.Error(w, `{"detail":"Invalid credentials"}`, 401)
			return
		}
		f.submits.Add(1)
		w.Write([]byte(`{"status":"queued","request_id":"req-1"}`))
	})
	mux.HandleFunc("GET /hf/requests/req-1/status", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"status": "completed", "video": map[string]string{"url": f.srv.URL + "/cdn/out.mp4"}})
	})
	mux.HandleFunc("GET /cdn/out.mp4", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("fake-mp4")) })
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

type fakePlatform struct{ publishes atomic.Int32 }

func (p *fakePlatform) Name() string                  { return "fake" }
func (p *fakePlatform) AuthURL(_, _, _ string) string { return "" }
func (p *fakePlatform) Exchange(context.Context, string, string, string) ([]Linked, error) {
	return nil, nil
}
func (p *fakePlatform) Refresh(_ context.Context, t *oauth2.Token) (*oauth2.Token, error) {
	return t, nil
}
func (p *fakePlatform) Publish(_ context.Context, tok string, _ Connection, _ Clip, v Video) (string, string, error) {
	if tok != "tok" || string(v.Data) != "fake-mp4" {
		return "", "", os.ErrInvalid
	}
	p.publishes.Add(1)
	return "post-1", "https://example.com/post-1", nil
}
func (p *fakePlatform) Comments(context.Context, string, Connection, string) ([]Comment, error) {
	return nil, ErrUnsupported
}
func (p *fakePlatform) Reply(context.Context, string, Connection, string, string) error { return nil }
func (p *fakePlatform) Stats(context.Context, string, Connection, string) (Stats, error) {
	return Stats{Views: 100, Likes: 7, Replies: 2}, nil
}

func newTestApp(t *testing.T, f *fakeAPIs) (*App, *fakePlatform) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "clips"), 0o700)
	db, err := openDB(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	fp := &fakePlatform{}
	a := &App{
		db:        db,
		cfg:       Config{DataDir: dir, BaseURL: "https://factory.test", Key: []byte("0123456789abcdef0123456789abcdef")},
		llm:       &OpenRouter{URL: f.srv.URL + "/llm", Key: "or"},
		hf:        &Higgsfield{URL: f.srv.URL + "/hf", Key: "k", Secret: "s"},
		platforms: map[string]Platform{"fake": fp},
	}
	return a, fp
}

func mustExec(t *testing.T, a *App, q string, args ...any) int64 {
	t.Helper()
	res, err := a.db.Exec(q, args...)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func newAccount(t *testing.T, a *App, owner int64) Account {
	id := mustExec(t, a, `INSERT INTO accounts(owner_id, name, niche, llm_model, video_model, queue_target, gen_per_day, daily_budget_usd)
		VALUES(?, 'Coffee', 'espresso', 'm', 'kling-video/v3.0/pro/text-to-video', 5, 3, 5)`, owner)
	acc, err := a.account(owner, id)
	if err != nil {
		t.Fatal(err)
	}
	return acc
}

func TestIdeationPromptLearnsFromReviews(t *testing.T) {
	acc := Account{Name: "Coffee", Niche: "espresso", StyleNotes: "- close-ups beat wide shots"}
	p := ideationPrompt(acc,
		[]Clip{{VideoPrompt: "macro crema", Caption: "yes"}},
		[]Clip{{VideoPrompt: "busy cafe", Caption: "no", Reason: "too generic", Tags: "weak hook"}},
		perfSection([]perf{{Clip{VideoPrompt: "slow pour"}, Stats{Likes: 90, Replies: 4}}}, []perf{{Clip{VideoPrompt: "menu board"}, Stats{Likes: 1}}}), 3)
	for _, want := range []string{"close-ups beat wide shots", "APPROVED", "macro crema", "REJECTED", "too generic", "weak hook",
		"BEST", "slow pour", "likes 90", "WORST", "menu board", "Plan 3"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt missing %q:\n%s", want, p)
		}
	}
}

func TestGenerateToQueueAndGuards(t *testing.T) {
	f := newFakeAPIs(t)
	a, _ := newTestApp(t, f)
	owner := mustExec(t, a, `INSERT INTO owners(email, pw_hash) VALUES('a@x', 'h')`)
	acc := newAccount(t, a, owner)
	now := time.Now()
	ctx := context.Background()

	n, err := a.generate(ctx, acc, 2, false, now)
	if err != nil || n != 2 || f.submits.Load() != 2 {
		t.Fatalf("generate: n=%d submits=%d err=%v", n, f.submits.Load(), err)
	}
	a.pollGenerations(ctx)
	clips, _ := a.accountClips(acc.ID, `c.status='pending'`)
	if len(clips) != 2 {
		t.Fatalf("want 2 pending clips, got %d", len(clips))
	}
	if b, err := os.ReadFile(clips[0].VideoPath); err != nil || string(b) != "fake-mp4" {
		t.Fatalf("clip file: %q %v", b, err)
	}
	if clips[0].Hashtags != "#coffee #latteart" {
		t.Errorf("hashtags = %q", clips[0].Hashtags)
	}

	// Full queue: nothing new is planned or submitted.
	a.db.Exec(`UPDATE accounts SET queue_target=2 WHERE id=?`, acc.ID)
	acc, _ = a.account(owner, acc.ID)
	llmBefore := f.llmCalls.Load()
	if n, _ := a.generate(ctx, acc, 5, false, now); n != 0 || f.llmCalls.Load() != llmBefore {
		t.Fatalf("full queue still generated %d", n)
	}

	// Budget spent ($1.00 of $1.00): even "Generate now" submits nothing.
	a.db.Exec(`UPDATE accounts SET queue_target=10, daily_budget_usd=1 WHERE id=?`, acc.ID)
	acc, _ = a.account(owner, acc.ID)
	if n, _ := a.generate(ctx, acc, 1, true, now); n != 0 || f.submits.Load() != 2 {
		t.Fatalf("over budget still submitted: n=%d submits=%d", n, f.submits.Load())
	}
}

func TestPublishOnlyApprovedClips(t *testing.T) {
	f := newFakeAPIs(t)
	a, fp := newTestApp(t, f)
	owner := mustExec(t, a, `INSERT INTO owners(email, pw_hash) VALUES('a@x', 'h')`)
	acc := newAccount(t, a, owner)
	acc.WindowStart, acc.WindowEnd, acc.PostsPerDay = 0, 24, 1
	a.db.Exec(`UPDATE accounts SET window_start=0, window_end=24 WHERE id=?`, acc.ID)
	tok, _ := json.Marshal(oauth2.Token{AccessToken: "tok"})
	mustExec(t, a, `INSERT INTO connections(account_id, platform, external_id, token_enc) VALUES(?, 'fake', 'me', ?)`, acc.ID, a.seal(tok))
	path := filepath.Join(a.cfg.DataDir, "clips", "1.mp4")
	os.WriteFile(path, []byte("fake-mp4"), 0o600)
	clipID := mustExec(t, a, `INSERT INTO clips(account_id, status, video_prompt, video_path, created_at) VALUES(?, 'pending', 'p', ?, 0)`, acc.ID, path)
	now := time.Now()

	a.publishDue(context.Background(), acc, now)
	if fp.publishes.Load() != 0 {
		t.Fatal("published a clip that was never approved")
	}

	if err := a.review(owner, clipID, true, "cap", "#x", "", "", now); err != nil {
		t.Fatal(err)
	}
	a.publishDue(context.Background(), acc, now)
	a.publishDue(context.Background(), acc, now) // posts_per_day=1 and the clip is used: no second post
	if fp.publishes.Load() != 1 {
		t.Fatalf("want exactly 1 publish, got %d", fp.publishes.Load())
	}
}

func TestSlotOpenSpreadsPosts(t *testing.T) {
	acc := Account{TZ: "UTC", PostsPerDay: 2, WindowStart: 8, WindowEnd: 20}
	at := func(h int) time.Time { return time.Date(2026, 12, 9, h, 0, 0, 0, time.UTC) }
	cases := []struct {
		hour, posted int
		want         bool
	}{
		{7, 0, false}, {8, 0, true}, {13, 1, false}, {14, 1, true}, {15, 2, false}, {20, 0, false},
	}
	for _, c := range cases {
		if got := slotOpen(acc, at(c.hour), c.posted); got != c.want {
			t.Errorf("hour %d posted %d: got %v want %v", c.hour, c.posted, got, c.want)
		}
	}
}

func TestOwnersAreIsolated(t *testing.T) {
	f := newFakeAPIs(t)
	a, _ := newTestApp(t, f)
	if err := a.addOwner("a@x.io", "password-a-123", false); err != nil {
		t.Fatal(err)
	}
	if err := a.addOwner("b@x.io", "password-b-123", false); err != nil {
		t.Fatal(err)
	}
	var ownerA int64
	a.db.QueryRow(`SELECT id FROM owners WHERE email='a@x.io'`).Scan(&ownerA)
	acc := newAccount(t, a, ownerA)
	path := filepath.Join(a.cfg.DataDir, "clips", "9.mp4")
	os.WriteFile(path, []byte("fake-mp4"), 0o600)
	clipID := mustExec(t, a, `INSERT INTO clips(account_id, status, video_prompt, video_path, created_at) VALUES(?, 'approved', 'p', ?, 0)`, acc.ID, path)

	srv := httptest.NewServer(a.routes())
	defer srv.Close()
	login := func(email, pw string) *http.Cookie {
		rec := httptest.NewRecorder()
		if !a.login(rec, email, pw) {
			t.Fatalf("login %s failed", email)
		}
		return rec.Result().Cookies()[0]
	}
	get := func(c *http.Cookie, path string) int {
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		req.AddCookie(c)
		resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if a.login(httptest.NewRecorder(), "a@x.io", "wrong-password") {
		t.Fatal("wrong password accepted")
	}
	for range maxFailures {
		a.login(httptest.NewRecorder(), "b@x.io", "guess")
	}
	if a.login(httptest.NewRecorder(), "b@x.io", "password-b-123") {
		t.Fatal("login allowed after too many failures")
	}
	failures.m = map[string][]time.Time{}
	ca, cb := login("a@x.io", "password-a-123"), login("b@x.io", "password-b-123")
	accPath, vidPath := "/accounts/"+itoa(acc.ID), "/clips/"+itoa(clipID)+"/video"
	if s := get(ca, accPath); s != 200 {
		t.Fatalf("owner A account page: %d", s)
	}
	if s := get(ca, vidPath); s != 200 {
		t.Fatalf("owner A video: %d", s)
	}
	for _, p := range []string{accPath, accPath + "?tab=settings", vidPath} {
		if s := get(cb, p); s != 404 {
			t.Errorf("owner B got %d on %s, want 404", s, p)
		}
	}

	// Signed media links work until tampered with or expired.
	good := strings.TrimPrefix(a.mediaURL(clipID, time.Now().Add(time.Hour)), a.cfg.BaseURL)
	expired := strings.TrimPrefix(a.mediaURL(clipID, time.Now().Add(-time.Minute)), a.cfg.BaseURL)
	if s := get(&http.Cookie{Name: "x", Value: "y"}, good); s != 200 {
		t.Errorf("signed media link: %d", s)
	}
	for _, p := range []string{expired, strings.Replace(good, "/media/"+itoa(clipID), "/media/"+itoa(clipID+1), 1)} {
		if s := get(&http.Cookie{Name: "x", Value: "y"}, p); s != 404 {
			t.Errorf("bad media link %s: %d, want 404", p, s)
		}
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestSignupNeedsInviteAndCantTakeOverEmails(t *testing.T) {
	f := newFakeAPIs(t)
	a, _ := newTestApp(t, f)
	srv := httptest.NewServer(a.routes())
	defer srv.Close()
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	post := func(code, email, pw string) int {
		resp, err := noFollow.PostForm(srv.URL+"/signup", url.Values{"code": {code}, "email": {email}, "password": {pw}})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if s := post("anything", "new@x.io", "long-enough-pw"); s != 404 {
		t.Fatalf("signup without SIGNUP_CODE: %d, want 404", s)
	}
	a.cfg.SignupCode = "invite-123"
	if err := a.addOwner("taken@x.io", "original-password", false); err != nil {
		t.Fatal(err)
	}
	if s := post("wrong", "new@x.io", "long-enough-pw"); s != 403 {
		t.Errorf("wrong code: %d, want 403", s)
	}
	if s := post("invite-123", "new@x.io", "long-enough-pw"); s != 303 {
		t.Errorf("valid signup: %d, want 303", s)
	}
	if s := post("invite-123", "taken@x.io", "attacker-password"); s != 400 {
		t.Errorf("signup over existing email: %d, want 400", s)
	}
	if !a.login(httptest.NewRecorder(), "taken@x.io", "original-password") {
		t.Error("existing owner's password was changed by signup")
	}
	failures.m = map[string][]time.Time{}
}

func TestStatsFeedPerformanceRanking(t *testing.T) {
	f := newFakeAPIs(t)
	a, _ := newTestApp(t, f)
	owner := mustExec(t, a, `INSERT INTO owners(email, pw_hash) VALUES('a@x.io', 'h')`)
	acc := newAccount(t, a, owner)
	tok, _ := json.Marshal(oauth2.Token{AccessToken: "tok"})
	conn := mustExec(t, a, `INSERT INTO connections(account_id, platform, external_id, token_enc) VALUES(?, 'fake', 'me', ?)`, acc.ID, a.seal(tok))
	now := time.Now()
	old := now.Add(-3 * 24 * time.Hour).Unix()
	post := func(prompt string, likes, replies int64) {
		c := mustExec(t, a, `INSERT INTO clips(account_id, status, video_prompt, created_at) VALUES(?, 'approved', ?, 0)`, acc.ID, prompt)
		mustExec(t, a, `INSERT INTO posts(clip_id, connection_id, external_id, status, published_at, likes, replies, stats_at)
			VALUES(?, ?, ?, 'published', ?, ?, ?, ?)`, c, conn, prompt, old, likes, replies, old)
	}
	post("hit", 50, 10)
	post("ok", 20, 0)
	post("flop", 1, 0)
	post("meh", 5, 1)

	top, bottom, err := a.performance(acc.ID, now)
	if err != nil || len(top) != 2 || top[0].VideoPrompt != "hit" || bottom[1].VideoPrompt != "flop" {
		t.Fatalf("ranking: top=%v bottom=%v err=%v", top, bottom, err)
	}

	// pollStats refreshes stale stats from the platform.
	a.pollStats(context.Background(), now, a.recentPosts(now))
	var likes, statsAt int64
	a.db.QueryRow(`SELECT likes, stats_at FROM posts WHERE external_id='hit'`).Scan(&likes, &statsAt)
	if likes != 7 || statsAt != now.Unix() {
		t.Fatalf("stats not refreshed: likes=%d stats_at=%d", likes, statsAt)
	}

	// The drive shows them.
	v := accountView{Account: acc, Tab: "drive"}
	v.Clips, _ = a.accountClips(acc.ID, `c.status='approved'`)
	v.Posts, _ = a.postsByClip(acc.ID)
	var page strings.Builder
	if err := tmpl.ExecuteTemplate(&page, "account", v); err != nil || !strings.Contains(page.String(), "100 views · 7 likes · 2 replies") {
		t.Fatalf("drive page missing stats (err=%v)", err)
	}
}
