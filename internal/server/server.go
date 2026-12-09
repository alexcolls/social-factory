// Package server is the running service: the owner dashboard over HTTP, the OAuth connect flow, and
// the once-a-minute scheduler that generates clips, publishes approved ones, and reads back comments and stats.
package server

import (
	"context"
	"crypto/subtle"
	"embed"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/alexcolls/the-social-factory/internal/auth"
	"github.com/alexcolls/the-social-factory/internal/config"
	"github.com/alexcolls/the-social-factory/internal/higgsfield"
	"github.com/alexcolls/the-social-factory/internal/openrouter"
	"github.com/alexcolls/the-social-factory/internal/platform"
	"github.com/alexcolls/the-social-factory/internal/store"
	"github.com/alexcolls/the-social-factory/internal/studio"
)

type App struct {
	db        *store.DB
	cfg       config.Config
	auth      *auth.Auth
	studio    *studio.Studio
	platforms map[string]platform.Platform
}

func New(db *store.DB, cfg config.Config, llm *openrouter.Client, hf *higgsfield.Client, platforms map[string]platform.Platform) *App {
	return &App{
		db:        db,
		cfg:       cfg,
		auth:      auth.New(db, strings.HasPrefix(cfg.BaseURL, "https://")),
		studio:    &studio.Studio{DB: db, LLM: llm, HF: hf, DataDir: cfg.DataDir, OwnerCapUSD: cfg.OwnerCapUSD},
		platforms: platforms,
	}
}

// Run serves the dashboard and runs the scheduler until ctx is done.
func (a *App) Run(ctx context.Context) error {
	go a.runScheduler(ctx)
	srv := &http.Server{
		Addr:              a.cfg.Addr,
		Handler:           http.NewCrossOriginProtection().Handler(a.routes()),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(shut)
	}()
	slog.Info("listening", "addr", a.cfg.Addr, "base_url", a.cfg.BaseURL)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (a *App) routes() http.Handler {
	authed := a.auth.Require
	m := http.NewServeMux()
	m.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) { a.authPage(w, "login", "") })
	m.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		if !a.auth.Login(w, r.FormValue("email"), r.FormValue("password")) {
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
		a.auth.Logout(w, r)
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	})
	m.HandleFunc("GET /{$}", authed(a.home))
	m.HandleFunc("POST /accounts", authed(a.createAccount))
	m.HandleFunc("GET /accounts/{id}", authed(a.accountPage))
	m.HandleFunc("POST /accounts/{id}", authed(a.saveAccount))
	m.HandleFunc("POST /accounts/{id}/delete", authed(a.deleteAccount))
	m.HandleFunc("POST /accounts/{id}/generate", authed(a.generateNow))
	m.HandleFunc("POST /clips/{id}/review", authed(a.reviewClip))
	m.HandleFunc("GET /clips/{id}/video", authed(a.video))
	m.HandleFunc("POST /posts/{id}/retry", authed(a.retryPost))
	m.HandleFunc("POST /comments/{id}", authed(a.answerComment))
	m.HandleFunc("POST /connections/{id}/delete", authed(a.deleteConnection))
	m.HandleFunc("GET /media/{file}", a.media) // signed, public: platforms that fetch by URL
	m.HandleFunc("GET /connect/{platform}", authed(a.connect))
	m.HandleFunc("GET /oauth/{platform}/callback", authed(a.oauthCallback))
	return m
}

//go:embed templates/*.html
var templatesFS embed.FS

var tmpl = template.Must(template.New("").Funcs(template.FuncMap{
	"list": func(s ...string) []string { return s },
	"date": func(unix int64) string {
		if unix == 0 {
			return ""
		}
		return time.Unix(unix, 0).Format("Jan 2 15:04")
	},
}).ParseFS(templatesFS, "templates/*.html"))

func render(w http.ResponseWriter, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := tmpl.ExecuteTemplate(w, name, data); err != nil {
		slog.Error("render", "template", name, "err", err)
	}
}

func httpErr(w http.ResponseWriter, err error) {
	if store.NotFound(err) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	slog.Error("request failed", "err", err)
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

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
	if a.auth.LockedOut("signup-code", time.Now(), false) {
		fail(http.StatusTooManyRequests, "Too many wrong invite codes. Try again in 15 minutes.")
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("code")), []byte(a.cfg.SignupCode)) != 1 {
		a.auth.LockedOut("signup-code", time.Now(), true)
		fail(http.StatusForbidden, "Wrong invite code.")
		return
	}
	email, pw := r.FormValue("email"), r.FormValue("password")
	if err := a.auth.AddOwner(email, pw, false); err != nil {
		fail(http.StatusBadRequest, err.Error())
		return
	}
	a.auth.Login(w, email, pw)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
