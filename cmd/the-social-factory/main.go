// Command the-social-factory is an AI content studio: it plans and generates short clips per account,
// queues them for the owner's approval, and posts approved clips through each platform's official API.
//
//	the-social-factory serve            run the dashboard and the scheduler
//	the-social-factory adduser <email>  create an owner, or reset their password
//	the-social-factory backup <dir>     snapshot the database and copy new clips into dir (safe while serving)
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/alexcolls/the-social-factory/internal/auth"
	"github.com/alexcolls/the-social-factory/internal/config"
	"github.com/alexcolls/the-social-factory/internal/higgsfield"
	"github.com/alexcolls/the-social-factory/internal/openrouter"
	"github.com/alexcolls/the-social-factory/internal/platform"
	"github.com/alexcolls/the-social-factory/internal/server"
	"github.com/alexcolls/the-social-factory/internal/store"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: the-social-factory serve | adduser <email> | backup <dir>")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(cmd string, args []string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(cfg.DataDir, "clips"), 0o700); err != nil {
		return err
	}
	db, err := store.Open(filepath.Join(cfg.DataDir, "factory.db"))
	if err != nil {
		return err
	}
	defer db.Close()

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
		if err := auth.New(db, false).AddOwner(args[0], strings.TrimRight(pw, "\r\n"), true); err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "owner saved:", args[0])
		return nil
	case "backup":
		if len(args) != 1 {
			return errors.New("usage: backup <dir>")
		}
		snap, copied, err := db.Backup(filepath.Join(cfg.DataDir, "clips"), args[0], time.Now(), 14)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "database snapshot: %s\nnew clips copied: %d\nAPP_KEY is not in the backup; keep it somewhere safe.\n", snap, copied)
		return nil
	case "serve":
		return serve(db, cfg)
	}
	return fmt.Errorf("unknown command %q", cmd)
}

func serve(db *store.DB, cfg config.Config) error {
	if err := cfg.CheckServe(); err != nil {
		return err
	}
	platforms := platform.Load()
	var names []string
	for n := range platforms {
		names = append(names, n)
	}
	slices.Sort(names)
	slog.Info("platforms enabled", "platforms", names)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	llm := &openrouter.Client{URL: cfg.OpenRouterURL, Key: cfg.OpenRouterKey}
	hf := &higgsfield.Client{URL: cfg.HiggsfieldURL, Key: cfg.HiggsfieldKey, Secret: cfg.HiggsfieldSecret}
	return server.New(db, cfg, llm, hf, platforms).Run(ctx)
}
