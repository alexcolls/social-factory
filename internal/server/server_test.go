package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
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

	"github.com/alexcolls/the-social-factory/internal/config"
	"github.com/alexcolls/the-social-factory/internal/httpx"
	"github.com/alexcolls/the-social-factory/internal/platform"
	"github.com/alexcolls/the-social-factory/internal/store"
)

type fakePlatform struct {
	publishes              atomic.Int32
	refreshErr, publishErr error
	linked                 []platform.Linked // what the next OAuth callback links
}

func (p *fakePlatform) Name() string                  { return "fake" }
func (p *fakePlatform) AuthURL(_, _, _ string) string { return "" }
func (p *fakePlatform) Exchange(context.Context, string, string, string) ([]platform.Linked, error) {
	return p.linked, nil
}
func (p *fakePlatform) Refresh(_ context.Context, t *oauth2.Token) (*oauth2.Token, error) {
	return t, p.refreshErr
}
func (p *fakePlatform) Publish(_ context.Context, tok string, _ store.Connection, _ store.Clip, v platform.Video) (string, string, error) {
	if p.publishErr != nil {
		return "", "", p.publishErr
	}
	if tok != "tok" || string(v.Data) != "fake-mp4" {
		return "", "", os.ErrInvalid
	}
	p.publishes.Add(1)
	return "post-1", "https://example.com/post-1", nil
}
func (p *fakePlatform) Comments(context.Context, string, store.Connection, string) ([]store.Comment, error) {
	return nil, platform.ErrUnsupported
}
func (p *fakePlatform) Reply(context.Context, string, store.Connection, string, string) error {
	return nil
}
func (p *fakePlatform) Stats(context.Context, string, store.Connection, string) (store.Stats, error) {
	return store.Stats{Views: 100, Likes: 7, Replies: 2}, nil
}

// newTestApp has no LLM or video API: nothing tested here generates clips (see internal/studio).
func newTestApp(t *testing.T) (*App, *fakePlatform) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "clips"), 0o700)
	db, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	cfg := config.Config{DataDir: dir, BaseURL: "https://factory.test", OwnerCapUSD: 20,
		Key: []byte("0123456789abcdef0123456789abcdef")}
	fp := &fakePlatform{}
	return New(db, cfg, nil, nil, map[string]platform.Platform{"fake": fp}), fp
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

func newAccount(t *testing.T, a *App, owner int64) store.Account {
	id := mustExec(t, a, `INSERT INTO accounts(owner_id, name, niche, llm_model, video_model, queue_target, gen_per_day, daily_budget_usd)
		VALUES(?, 'Coffee', 'espresso', 'm', 'kling-video/v3.0/pro/text-to-video', 5, 3, 5)`, owner)
	acc, err := a.db.Account(owner, id)
	if err != nil {
		t.Fatal(err)
	}
	return acc
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestPublishOnlyApprovedClips(t *testing.T) {
	a, fp := newTestApp(t)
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

	if err := a.studio.Review(owner, clipID, true, "cap", "#x", "", "", now); err != nil {
		t.Fatal(err)
	}
	a.publishDue(context.Background(), acc, now)
	a.publishDue(context.Background(), acc, now) // posts_per_day=1 and the clip is used: no second post
	if fp.publishes.Load() != 1 {
		t.Fatalf("want exactly 1 publish, got %d", fp.publishes.Load())
	}
}

func TestSlotOpenSpreadsPosts(t *testing.T) {
	acc := store.Account{TZ: "UTC", PostsPerDay: 2, WindowStart: 8, WindowEnd: 20}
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
	a, _ := newTestApp(t)
	if err := a.auth.AddOwner("a@x.io", "password-a-123", false); err != nil {
		t.Fatal(err)
	}
	if err := a.auth.AddOwner("b@x.io", "password-b-123", false); err != nil {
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
		if !a.auth.Login(rec, email, pw) {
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
	if s := get(&http.Cookie{Name: "x", Value: "y"}, accPath); s != http.StatusSeeOther {
		t.Errorf("no session: %d, want a redirect to /login", s)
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

func TestSignupNeedsInviteAndCantTakeOverEmails(t *testing.T) {
	a, _ := newTestApp(t)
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
	if err := a.auth.AddOwner("taken@x.io", "original-password", false); err != nil {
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
	if !a.auth.Login(httptest.NewRecorder(), "taken@x.io", "original-password") {
		t.Error("existing owner's password was changed by signup")
	}
}

func TestStatsFeedPerformanceRanking(t *testing.T) {
	a, _ := newTestApp(t)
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

	top, bottom, err := a.studio.Performance(acc.ID, now)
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
	v.Clips, _ = a.db.AccountClips(acc.ID, `c.status='approved'`)
	v.Posts, _ = a.postsByClip(acc.ID)
	var page strings.Builder
	if err := tmpl.ExecuteTemplate(&page, "account", v); err != nil || !strings.Contains(page.String(), "100 views · 7 likes · 2 replies") {
		t.Fatalf("drive page missing stats (err=%v)", err)
	}
}

func TestBrokenLoginsAskForReconnect(t *testing.T) {
	a, fp := newTestApp(t)
	if err := a.auth.AddOwner("a@x.io", "password-a-123", false); err != nil {
		t.Fatal(err)
	}
	var owner int64
	a.db.QueryRow(`SELECT id FROM owners WHERE email='a@x.io'`).Scan(&owner)
	acc := newAccount(t, a, owner)
	a.db.Exec(`UPDATE accounts SET window_start=0, window_end=24 WHERE id=?`, acc.ID)
	acc.WindowStart, acc.WindowEnd, acc.PostsPerDay = 0, 24, 1
	tok, _ := json.Marshal(oauth2.Token{AccessToken: "tok"})
	connID := mustExec(t, a, `INSERT INTO connections(account_id, platform, external_id, token_enc) VALUES(?, 'fake', 'me', ?)`, acc.ID, a.seal(tok))
	connErr := func() (msg string, exp int64) {
		a.db.QueryRow(`SELECT error, expires_at FROM connections WHERE id=?`, connID).Scan(&msg, &exp)
		return
	}
	conns, _ := a.db.Connections(acc.ID)
	ctx := context.Background()

	// A refresh that fails flags the connection, and every tab says so.
	fp.refreshErr = errors.New("invalid_grant")
	if _, err := a.token(ctx, conns[0]); err == nil {
		t.Fatal("token() succeeded with a failing refresh")
	}
	if msg, _ := connErr(); !strings.Contains(msg, "invalid_grant") {
		t.Fatalf("connection error = %q", msg)
	}
	srv := httptest.NewServer(a.routes())
	defer srv.Close()
	rec := httptest.NewRecorder()
	a.auth.Login(rec, "a@x.io", "password-a-123")
	cookie := rec.Result().Cookies()[0]
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	page := func(path string) (int, string) {
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		req.AddCookie(cookie)
		resp, err := noFollow.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if _, body := page("/accounts/" + itoa(acc.ID)); !strings.Contains(body, "1 connected platform needs reconnecting") {
		t.Error("queue tab has no reconnect banner")
	}
	if _, body := page("/accounts/" + itoa(acc.ID) + "?tab=settings"); !strings.Contains(body, "Reconnect fake") {
		t.Error("settings tab has no reconnect link")
	}

	// Reconnecting the same profile clears the error and records the new expiry.
	fp.refreshErr = nil
	exp := time.Now().Add(time.Hour).Truncate(time.Second)
	fp.linked = []platform.Linked{{ExternalID: "me", Handle: "me", Token: &oauth2.Token{AccessToken: "tok", Expiry: exp}}}
	mustExec(t, a, `INSERT INTO oauth_states(state, owner_id, account_id, platform, verifier, expires_at) VALUES('s1', ?, ?, 'fake', 'v', ?)`,
		owner, acc.ID, time.Now().Add(time.Minute).Unix())
	if s, _ := page("/oauth/fake/callback?state=s1&code=c"); s != http.StatusSeeOther {
		t.Fatalf("callback: %d", s)
	}
	if msg, e := connErr(); msg != "" || e != exp.Unix() {
		t.Fatalf("after reconnect: error=%q expires_at=%d, want empty and %d", msg, e, exp.Unix())
	}

	// A 401 while publishing means the platform no longer accepts the login.
	path := filepath.Join(a.cfg.DataDir, "clips", "1.mp4")
	os.WriteFile(path, []byte("fake-mp4"), 0o600)
	mustExec(t, a, `INSERT INTO clips(account_id, status, video_prompt, video_path, created_at, reviewed_at) VALUES(?, 'approved', 'p', ?, 0, 1)`, acc.ID, path)
	fp.publishErr = &httpx.Error{Status: http.StatusUnauthorized}
	a.publishDue(ctx, acc, time.Now())
	if msg, _ := connErr(); !strings.Contains(msg, "401") {
		t.Fatalf("connection error after a 401 = %q", msg)
	}
}

func TestLinkedInLoginsWarnAWeekBeforeExpiry(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	views, n := connViews([]store.Connection{
		{Platform: "linkedin", ExpiresAt: now.Add(5 * 24 * time.Hour).Unix()},
		{Platform: "linkedin", ExpiresAt: now.Add(30 * 24 * time.Hour).Unix()},
		{Platform: "youtube", ExpiresAt: now.Add(time.Hour).Unix()}, // refreshes itself
	}, now)
	if n != 1 || !strings.Contains(views[0].Warn, "Dec 14") || views[1].Warn != "" || views[2].Warn != "" {
		t.Fatalf("warnings=%d views=%+v", n, views)
	}
}
