// Command the-social-factory is an AI content studio: it plans and generates short clips per account,
// queues them for the owner's approval, and posts approved clips through each platform's official API.
package main

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type Config struct {
	Addr, DataDir, BaseURL   string
	SignupCode               string // empty: signup is off, owners only come from `adduser`
	Key                      []byte
	DefaultLLM, DefaultVideo string
}

type App struct {
	db        *sql.DB
	cfg       Config
	llm       *OpenRouter
	hf        *Higgsfield
	platforms map[string]Platform
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: the-social-factory serve | adduser <email>")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(cmd string, args []string) error {
	cfg := Config{
		Addr:         env("ADDR", ":8080"),
		DataDir:      env("DATA_DIR", "data"),
		BaseURL:      strings.TrimRight(env("BASE_URL", "http://localhost:8080"), "/"),
		DefaultLLM:   env("DEFAULT_LLM_MODEL", "anthropic/claude-sonnet-5.5"),
		DefaultVideo: env("DEFAULT_VIDEO_MODEL", "kling-video/v3.0/pro/text-to-video"),
		SignupCode:   os.Getenv("SIGNUP_CODE"),
	}
	if err := os.MkdirAll(filepath.Join(cfg.DataDir, "clips"), 0o700); err != nil {
		return err
	}
	db, err := openDB(filepath.Join(cfg.DataDir, "factory.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	a := &App{db: db, cfg: cfg}

	switch cmd {
	case "adduser":
		if len(args) != 1 {
			return errors.New("usage: adduser <email>")
		}
		// ponytail: password is echoed; read it with golang.org/x/term if this runs anywhere shared.
		fmt.Fprint(os.Stderr, "password (10+ chars): ")
		pw, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && pw == "" {
			return err
		}
		if err := a.addOwner(args[0], strings.TrimRight(pw, "\r\n"), true); err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "owner saved:", args[0])
		return nil
	case "serve":
		return a.serve()
	}
	return fmt.Errorf("unknown command %q", cmd)
}

func (a *App) serve() error {
	key, err := base64.StdEncoding.DecodeString(os.Getenv("APP_KEY"))
	if err != nil || len(key) != 32 {
		return errors.New("APP_KEY must be 32 random bytes, base64 (openssl rand -base64 32); it encrypts OAuth tokens, keep it safe")
	}
	a.cfg.Key = key
	a.llm = &OpenRouter{URL: env("OPENROUTER_URL", "https://openrouter.ai/api/v1"), Key: os.Getenv("OPENROUTER_API_KEY")}
	a.hf = &Higgsfield{URL: env("HIGGSFIELD_URL", "https://api.higgsfield.ai"), Key: os.Getenv("HIGGSFIELD_KEY"), Secret: os.Getenv("HIGGSFIELD_SECRET")}
	if a.llm.Key == "" || a.hf.Key == "" || a.hf.Secret == "" {
		return errors.New("OPENROUTER_API_KEY, HIGGSFIELD_KEY and HIGGSFIELD_SECRET are required")
	}
	a.platforms = loadPlatforms()
	var names []string
	for n := range a.platforms {
		names = append(names, n)
	}
	slog.Info("platforms enabled", "platforms", names)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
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
