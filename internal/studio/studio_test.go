package studio

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alexcolls/the-social-factory/internal/higgsfield"
	"github.com/alexcolls/the-social-factory/internal/openrouter"
	"github.com/alexcolls/the-social-factory/internal/store"
)

// fakeAPIs stands in for OpenRouter and Higgsfield, counting LLM calls and video submissions.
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
		content, _ := json.Marshal(map[string]any{"ideas": []idea{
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
			http.Error(w, `{"detail":"Invalid credentials"}`, http.StatusUnauthorized)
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

func newTestStudio(t *testing.T, f *fakeAPIs) *Studio {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "clips"), 0o700)
	db, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &Studio{
		DB:          db,
		LLM:         &openrouter.Client{URL: f.srv.URL + "/llm", Key: "or"},
		HF:          &higgsfield.Client{URL: f.srv.URL + "/hf", Key: "k", Secret: "s"},
		DataDir:     dir,
		OwnerCapUSD: 20,
	}
}

func mustExec(t *testing.T, db *store.DB, q string, args ...any) int64 {
	t.Helper()
	res, err := db.Exec(q, args...)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func newAccount(t *testing.T, db *store.DB, owner int64) store.Account {
	id := mustExec(t, db, `INSERT INTO accounts(owner_id, name, niche, llm_model, video_model, queue_target, gen_per_day, daily_budget_usd)
		VALUES(?, 'Coffee', 'espresso', 'm', 'kling-video/v3.0/pro/text-to-video', 5, 3, 5)`, owner)
	acc, err := db.Account(owner, id)
	if err != nil {
		t.Fatal(err)
	}
	return acc
}

func TestIdeationPromptLearnsFromReviews(t *testing.T) {
	acc := store.Account{Name: "Coffee", Niche: "espresso", StyleNotes: "- close-ups beat wide shots"}
	p := ideationPrompt(acc,
		[]store.Clip{{VideoPrompt: "macro crema", Caption: "yes"}},
		[]store.Clip{{VideoPrompt: "busy cafe", Caption: "no", Reason: "too generic", Tags: "weak hook"}},
		perfSection(
			[]Perf{{store.Clip{VideoPrompt: "slow pour"}, store.Stats{Likes: 90, Replies: 4}}},
			[]Perf{{store.Clip{VideoPrompt: "menu board"}, store.Stats{Likes: 1}}}), 3)
	for _, want := range []string{"close-ups beat wide shots", "APPROVED", "macro crema", "REJECTED", "too generic", "weak hook",
		"BEST", "slow pour", "likes 90", "WORST", "menu board", "Plan 3"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt missing %q:\n%s", want, p)
		}
	}
}

func TestGenerateToQueueAndGuards(t *testing.T) {
	f := newFakeAPIs(t)
	s := newTestStudio(t, f)
	owner := mustExec(t, s.DB, `INSERT INTO owners(email, pw_hash) VALUES('a@x', 'h')`)
	acc := newAccount(t, s.DB, owner)
	now := time.Now()
	ctx := context.Background()

	n, err := s.Generate(ctx, acc, 2, false, now)
	if err != nil || n != 2 || f.submits.Load() != 2 {
		t.Fatalf("generate: n=%d submits=%d err=%v", n, f.submits.Load(), err)
	}
	s.PollGenerations(ctx)
	clips, _ := s.DB.AccountClips(acc.ID, `c.status='pending'`)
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
	s.DB.Exec(`UPDATE accounts SET queue_target=2 WHERE id=?`, acc.ID)
	acc, _ = s.DB.Account(owner, acc.ID)
	llmBefore := f.llmCalls.Load()
	if n, _ := s.Generate(ctx, acc, 5, false, now); n != 0 || f.llmCalls.Load() != llmBefore {
		t.Fatalf("full queue still generated %d", n)
	}

	// Budget spent ($1.00 of $1.00): even "Generate now" submits nothing.
	s.DB.Exec(`UPDATE accounts SET queue_target=10, daily_budget_usd=1 WHERE id=?`, acc.ID)
	acc, _ = s.DB.Account(owner, acc.ID)
	if n, _ := s.Generate(ctx, acc, 1, true, now); n != 0 || f.submits.Load() != 2 {
		t.Fatalf("over budget still submitted: n=%d submits=%d", n, f.submits.Load())
	}
}

// The owner's cap spans accounts: a fresh account's own budget doesn't let the owner spend past it.
func TestOwnerCapSpansAccounts(t *testing.T) {
	f := newFakeAPIs(t)
	s := newTestStudio(t, f)
	owner := mustExec(t, s.DB, `INSERT INTO owners(email, pw_hash) VALUES('a@x', 'h')`)
	now := time.Now()
	ctx := context.Background()
	if n, err := s.Generate(ctx, newAccount(t, s.DB, owner), 2, false, now); n != 2 || err != nil {
		t.Fatalf("first account: n=%d err=%v", n, err) // $1.00 spent
	}
	second := newAccount(t, s.DB, owner) // its own $5 budget is untouched

	s.OwnerCapUSD = 1
	llmBefore := f.llmCalls.Load()
	if n, _ := s.Generate(ctx, second, 2, true, now); n != 0 || f.llmCalls.Load() != llmBefore {
		t.Fatalf("owner at cap: n=%d, llm called %d times", n, f.llmCalls.Load()-llmBefore)
	}

	s.OwnerCapUSD = 1.5
	if n, _ := s.Generate(ctx, second, 2, true, now); n != 1 || f.submits.Load() != 3 {
		t.Fatalf("room for one $0.50 clip under the cap: n=%d submits=%d", n, f.submits.Load())
	}
	if u, _ := s.Usage(second, now); u.OwnerSpent != 1.5 || u.OwnerCap != 1.5 || u.SpentToday != 0.5 {
		t.Fatalf("usage = %+v", u)
	}
}
