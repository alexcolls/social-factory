CREATE TABLE IF NOT EXISTS owners (
  id       INTEGER PRIMARY KEY,
  email    TEXT NOT NULL UNIQUE,
  pw_hash  BLOB NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
  token      TEXT PRIMARY KEY,
  owner_id   INTEGER NOT NULL REFERENCES owners(id) ON DELETE CASCADE,
  expires_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS accounts (
  id               INTEGER PRIMARY KEY,
  owner_id         INTEGER NOT NULL REFERENCES owners(id) ON DELETE CASCADE,
  name             TEXT NOT NULL,
  niche            TEXT NOT NULL DEFAULT '',
  voice            TEXT NOT NULL DEFAULT '',
  audience         TEXT NOT NULL DEFAULT '',
  avoid            TEXT NOT NULL DEFAULT '',
  style_notes      TEXT NOT NULL DEFAULT '',
  notes_updated_at INTEGER NOT NULL DEFAULT 0,
  llm_model        TEXT NOT NULL,
  video_model      TEXT NOT NULL,
  clip_seconds     INTEGER NOT NULL DEFAULT 5,
  queue_target     INTEGER NOT NULL DEFAULT 5,
  gen_per_day      INTEGER NOT NULL DEFAULT 3,
  daily_budget_usd REAL NOT NULL DEFAULT 5,
  posts_per_day    INTEGER NOT NULL DEFAULT 1 CHECK (posts_per_day BETWEEN 0 AND 3),
  window_start     INTEGER NOT NULL DEFAULT 9 CHECK (window_start BETWEEN 0 AND 23),
  window_end       INTEGER NOT NULL DEFAULT 21 CHECK (window_end BETWEEN 1 AND 24),
  tz               TEXT NOT NULL DEFAULT 'UTC',
  active           INTEGER NOT NULL DEFAULT 1
);

CREATE TABLE IF NOT EXISTS connections (
  id          INTEGER PRIMARY KEY,
  account_id  INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  platform    TEXT NOT NULL,
  external_id TEXT NOT NULL,
  handle      TEXT NOT NULL DEFAULT '',
  token_enc   BLOB NOT NULL,
  expires_at  INTEGER NOT NULL DEFAULT 0, -- 0: doesn't expire or unknown
  error       TEXT NOT NULL DEFAULT '',   -- set when the login stops working; cleared by a reconnect
  UNIQUE (account_id, platform, external_id)
);

CREATE TABLE IF NOT EXISTS clips (
  id            INTEGER PRIMARY KEY,
  account_id    INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  status        TEXT NOT NULL CHECK (status IN ('generating','pending','approved','rejected','failed')),
  hook          TEXT NOT NULL DEFAULT '',
  video_prompt  TEXT NOT NULL,
  caption       TEXT NOT NULL DEFAULT '',
  hashtags      TEXT NOT NULL DEFAULT '',
  hf_request_id TEXT NOT NULL DEFAULT '',
  video_path    TEXT NOT NULL DEFAULT '',
  cost_usd      REAL NOT NULL DEFAULT 0,
  error         TEXT NOT NULL DEFAULT '',
  reason        TEXT NOT NULL DEFAULT '',
  tags          TEXT NOT NULL DEFAULT '',
  created_at    INTEGER NOT NULL,
  reviewed_at   INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS clips_account_status ON clips(account_id, status);

CREATE TABLE IF NOT EXISTS posts (
  id            INTEGER PRIMARY KEY,
  clip_id       INTEGER NOT NULL REFERENCES clips(id) ON DELETE CASCADE,
  connection_id INTEGER NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
  external_id   TEXT NOT NULL DEFAULT '',
  url           TEXT NOT NULL DEFAULT '',
  status        TEXT NOT NULL CHECK (status IN ('published','failed')),
  error         TEXT NOT NULL DEFAULT '',
  published_at  INTEGER NOT NULL,
  views         INTEGER NOT NULL DEFAULT 0,
  likes         INTEGER NOT NULL DEFAULT 0,
  replies       INTEGER NOT NULL DEFAULT 0,
  stats_at      INTEGER NOT NULL DEFAULT 0, -- 0: no stats (yet, or the platform has no API for them)
  UNIQUE (clip_id, connection_id)
);

CREATE TABLE IF NOT EXISTS comments (
  id          INTEGER PRIMARY KEY,
  post_id     INTEGER NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
  external_id TEXT NOT NULL,
  author      TEXT NOT NULL DEFAULT '',
  text        TEXT NOT NULL DEFAULT '',
  draft       TEXT NOT NULL DEFAULT '',
  status      TEXT NOT NULL CHECK (status IN ('new','drafted','sent','ignored')),
  error       TEXT NOT NULL DEFAULT '',
  created_at  INTEGER NOT NULL,
  UNIQUE (post_id, external_id)
);

CREATE TABLE IF NOT EXISTS oauth_states (
  state      TEXT PRIMARY KEY,
  owner_id   INTEGER NOT NULL REFERENCES owners(id) ON DELETE CASCADE,
  account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  platform   TEXT NOT NULL,
  verifier   TEXT NOT NULL,
  expires_at INTEGER NOT NULL
);
