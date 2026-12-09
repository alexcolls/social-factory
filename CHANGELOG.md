# the-social-factory — Changelog

All notable changes to this project are documented here. This file is generated from the commit history by semantic-release — do not edit it by hand.

Every Conventional Commit type is listed. A `feat` cuts a minor, a `fix` or `perf` a patch, and a breaking change a major. `0.1.0` is the baseline tag the automation started from; its section is the history before it.

## 0.1.0 (2026-12-09)

The first version: everything before release automation.

### Features

* **studio:** plan clip ideas per account with an OpenRouter model and render them with Higgsfield text-to-video, priced before every submission
* **studio:** learn from the owner's approvals and rejections (reasons and tags), and rewrite each account's style notes every 10 reviews
* **studio:** learn from post performance: the best and worst posted clips, by likes and replies, feed the next plan
* **studio:** cap what one owner can spend on video in any 24 hours, across all their accounts (`OWNER_DAILY_CAP_USD`, default $20)
* **publish:** post approved clips to YouTube Shorts, Instagram Reels, Facebook Reels, TikTok, LinkedIn and X, spread over each account's posting window
* **publish:** read comments back, draft replies for the owner to send, and read views, likes and replies twice a day
* **server:** owner dashboard with review queue, drive, inbox, history and settings tabs, plus the `serve` and `adduser` commands
* **platform:** flag connections whose login expired, was revoked or got a 401, ask the owner to reconnect them on every account page, and warn 7 days before a LinkedIn login ends
* **cli:** `backup <dir>`: a consistent database snapshot taken while serving, plus any new clips; the newest 14 snapshots are kept
* **store:** add the columns introduced since a table first shipped to older databases on start
* **auth:** invite-code signup for new owners (`SIGNUP_CODE`), with a lockout on wrong codes
* **core:** SQLite schema, bcrypt owner logins with lockout, OAuth tokens encrypted at rest, and owner-scoped lookups

### Bug Fixes

* **docker:** keep the database and clips on the `data` volume even when `.env` sets a relative `DATA_DIR`, as `.env.example` does; they were written inside the container and lost on rebuild

### Code Refactoring

* split the single `main` package into `cmd/the-social-factory` and `internal/` packages: `config`, `store`, `auth`, `studio`, `platform`, `server`, `openrouter`, `higgsfield` and `httpx`
* split the dashboard template into `layout`, `login`, `home` and `account`, and gather every LLM prompt in `internal/studio/prompts.go`

### Tests

* cover generation guards, publishing rules, owner isolation, signup, signed media links and stats ranking
* cover the owner spending cap across accounts, the login lockout and `adduser` password resets
* cover reconnect warnings, LinkedIn expiry warnings, column upgrades of older databases, and backups

### Documentation

* README, CONTRIBUTING, SECURITY, and `docs/` for architecture, platform setup and deployment

### Build System

* container image on distroless, run behind Caddy with automatic HTTPS by `compose.yml`
* Makefile with `check`, `test`, `lint`, `build`, `run`, `adduser` and `docker-build`

### Continuous Integration

* `ci` (lint, test with `-race`, image build), a Conventional Commit check on PR titles, semantic-release on `main`, and Dependabot

### Chores

* ignore every env variant except `.env.example`, database files, build output and editor clutter
