# Architecture

One Go binary, one SQLite file, one directory of clips. It runs two things side by side: the owners'
dashboard over HTTP, and a scheduler that wakes once a minute.

- [1. Packages](#1-packages)
- [2. The scheduler](#2-the-scheduler)
- [3. A clip's life](#3-a-clips-life)
- [4. Generation and budgets](#4-generation-and-budgets)
- [5. Publishing](#5-publishing)
- [6. Comments and stats](#6-comments-and-stats)
- [7. How the agent learns](#7-how-the-agent-learns)
- [8. Data model](#8-data-model)
- [9. Deliberate limits](#9-deliberate-limits)

## 1. Packages

```mermaid
flowchart TD
    cmd[cmd/the-social-factory] --> server
    cmd --> config
    server --> studio
    server --> platform
    server --> auth
    studio --> openrouter
    studio --> higgsfield
    studio --> store
    platform --> store
    auth --> store
    platform --> httpx
    openrouter --> httpx
    higgsfield --> httpx
    studio --> httpx
```

| Package | Owns |
|---|---|
| `cmd/the-social-factory` | The two commands. It reads the config, opens the database, and wires the clients into `server`. |
| `internal/config` | Environment → `Config`. `CheckServe` names the first missing secret `serve` needs. |
| `internal/store` | `schema.sql` and the columns added since (both applied on every start), the row types, `QueryAll`, the owner-scoped lookups `Account`, `Clip`, `AccountClips`, `Connections`, and `Backup`. |
| `internal/auth` | Owners, bcrypt, cookie sessions, the login and signup-code lockout. |
| `internal/studio` | The agent: ideation, budgets, generation, polling renders, reviews, performance ranking, style notes, reply drafts. `prompts.go` holds every LLM instruction. |
| `internal/platform` | The `Platform` interface and one client per network. `Load()` enables the ones with credentials. |
| `internal/server` | `App`: routes and handlers, the OAuth connect flow and token encryption, signed media links, the scheduler, and the HTML templates. |
| `internal/openrouter`, `internal/higgsfield` | Thin API clients. |
| `internal/httpx` | The single HTTP client: JSON/form/raw bodies, 5-minute timeout, 10 MB response cap, and errors with query strings removed. A non-2xx answer comes back as `*httpx.Error`, which carries the status code. |

`server` is the only package that knows about all the others. `studio` never touches a platform, and
`platform` never touches the database or the budget.

## 2. The scheduler

`server.App.Run` starts the HTTP server and `runScheduler`. Every minute, `tick` runs these steps in order:

1. `studio.PollGenerations` downloads every finished Higgsfield render into the review queue, and fails
   the ones Higgsfield failed, flagged or canceled.
2. For each **active** account:
   - `studio.Generate` tops up the review queue, within the limits in [section 4](#4-generation-and-budgets);
   - `studio.RefreshStyleNotes` rewrites the notes when 10 new reviews have piled up;
   - `publishDue` posts to every connection whose next slot is open.
3. Every 15 minutes, for posts from the last 14 days on active accounts:
   - `pollComments` reads new comments and drafts a reply to each;
   - `pollStats` re-reads a post's numbers when the last read is more than 12 hours old.

The steps run one after another, and ticks never overlap: a slow upload delays the rest of its tick,
and a tick that runs past the minute is followed by the next one straight away. On `SIGTERM` the
HTTP server gets up to 10 seconds to finish in-flight requests. The scheduler's outbound calls share
the same context, so they are canceled and the process exits.

## 3. A clip's life

```mermaid
stateDiagram-v2
    [*] --> generating: Generate (submitted to Higgsfield)
    generating --> pending: render finished, video downloaded
    generating --> failed: failed / nsfw / canceled / lost submission
    pending --> approved: owner approves
    pending --> rejected: owner rejects (reason, tags)
    rejected --> approved: "Approve after all"
    approved --> rejected: "Remove from drive"
    approved --> [*]: posted on every connection
```

- **generating** clips hold a review-queue slot. A clip saved but never submitted (a crash between
  the two) is failed after 10 minutes as *submission lost*.
- **pending** clips are the review queue. The owner can edit the caption and hashtags before approving.
- **approved** clips are the *drive*. Each connection posts the oldest one it hasn't had yet, ordered
  by approval time.
- **failed** clips cost nothing: their `cost_usd` is set to 0, because Higgsfield refunds them.

## 4. Generation and budgets

`studio.Generate(acc, n, force)` reads the account's `Usage`:

| | Counted over | Limit |
|---|---|---|
| `Pending` | clips `generating` or `pending` | `queue_target` |
| `GeneratedToday` | clips created since midnight in the account's time zone, failed ones included | `gen_per_day` |
| `SpentToday` | `cost_usd` of those clips | `daily_budget_usd` |
| `OwnerSpent` | `cost_usd` of every clip of every account of the owner, last 24 hours | `OWNER_DAILY_CAP_USD` |

Without `force`, `n` is cut to what the queue and the daily count allow. With `force` (the
*Generate a clip now* button), those two limits are skipped. The budget and the cap always apply.
When less than a cent is left under either one, it stops before calling the LLM.

For each idea, it estimates the price with Higgsfield, falling back to $1.00 when estimation fails.
It stops at the first idea that would break the budget or the cap. It saves the clip as
`generating`, then submits it with `Idempotency-Key: clip-<id>`. A rejected submission marks the
clip failed with cost 0.

The check is not a lock. Two generations for the same owner running at once (the scheduler and the
button) can each pass it and overshoot by one clip.

## 5. Publishing

`publishDue` runs per account, per connection whose platform is configured:

- **Slots.** With `posts_per_day = n` and a window from `window_start` to `window_end` (hours, in the
  account's time zone), post *k* of the day is due once the window is *k/n* of the way through. Nothing
  posts outside the window. With n = 2 and a 08:00–20:00 window, the posts are due at 08:00 and 14:00.
- **Attempts count.** Failed posts count toward the day too, so a broken connection can't burn the
  whole drive in one day. *Retry* on a failed post deletes the attempt, which makes it due again.
- **What gets posted.** The oldest approved clip with a video that this connection hasn't posted. No
  approved clip, no post.
- **How.** The token is decrypted and refreshed (and re-saved) if needed. The clip is read into memory
  and handed to the platform together with a signed 2-hour `/media/...` link, for APIs that download
  by URL. Each publish gets 15 minutes. The result, published or failed with the error, is stored in `posts`.
- **Broken logins.** When a token can't be refreshed (for a publish, a comment read, a stats read or
  a reply), or a platform answers a publish with `401`, the connection is flagged with the reason.
  Every tab of the account except settings then shows how many connections need reconnecting, and
  settings puts a *Reconnect* link next to each flagged one. LinkedIn logins aren't refreshed and end
  after 60 days, so settings starts warning about them 7 days before they end. A flagged connection
  keeps being tried at its normal slots, and each failure counts toward that day's posts. Reconnecting
  clears the flag.

## 6. Comments and stats

`pollComments` asks each platform for comments on recent posts. It skips the account's own replies
(by author id, or by handle) and comments it has already seen, then stores each new comment and asks
the LLM for a draft reply in the account's voice. An empty draft means *don't answer*: spam, abuse,
or nothing to say. Nothing is sent until the owner presses *Send reply*, optionally after editing it.

`pollStats` stores views, likes and replies per post. Platforms whose API can't do one of these
return `platform.ErrUnsupported`, which is skipped without logging. Which platform supports what:
[platforms.md](./platforms.md).

## 7. How the agent learns

Every ideation prompt ([`prompts.go`](../internal/studio/prompts.go)) carries:

1. the account profile and its **style notes**;
2. the last 10 **approved** clips (prompt and caption);
3. the last 10 **rejected** clips, with the owner's reason and tags;
4. the **best and worst performers**: up to 5 of each among posted clips whose stats are at least
   2 days old, scored as *likes + 3 × replies* summed over platforms. Views are shown when known but
   not scored, because not every platform reports them.

The style notes are the agent's long-term memory. After every 10 new reviews, the LLM rewrites them
from those decisions and the performance section. It is asked to keep at most 12 bullet points and
to put the owner's taste first. The notes are editable in the account's settings, and an edit is simply the starting
point for the next rewrite.

LLM replies are constrained with a JSON schema (`response_format: json_schema`, strict). A reply
wrapped in a Markdown code fence is unwrapped before decoding.

## 8. Data model

[`schema.sql`](../internal/store/schema.sql) is applied on every start with `CREATE … IF NOT EXISTS`,
which never changes a table that already exists. So columns added to a table after it first shipped
are also listed, append-only, in `addedColumns` in [`db.go`](../internal/store/db.go), and `Open` adds
any that an older database lacks.

| Table | Holds | Belongs to |
|---|---|---|
| `owners` | email, bcrypt hash | — |
| `sessions` | session token, expiry | owner |
| `accounts` | profile, models, limits, schedule, time zone, style notes | owner |
| `connections` | platform, external id, handle, AES-GCM-sealed OAuth token, when the login ends, why it stopped working | account |
| `oauth_states` | single-use OAuth state and PKCE verifier, 15-minute expiry | owner, account |
| `clips` | status, hook, prompt, caption, hashtags, Higgsfield request id, file path, cost, review | account |
| `posts` | one publish attempt: external id, URL, status, error, stats | clip, connection |
| `comments` | author, text, draft reply, status (`new`, `drafted`, `sent`, `ignored`) | post |

Every foreign key cascades on delete. Deleting an account removes its clips, connections, posts and
comments, and the handler also deletes the clip files. Timestamps are Unix seconds.

SQLite runs in WAL mode with a 5-second busy timeout and one open connection, so every write is serialized.

## 9. Deliberate limits

Shortcuts are marked `ponytail:` in the code, each with its limit and how to lift it
(`grep -rn 'ponytail:' --include=*.go .`):

| Where | Limit | Lift it when |
|---|---|---|
| `store/db.go` | One DB connection serializes all writes. | It outgrows one box: move to Postgres. |
| `server/scheduler.go` | Jobs run one after another. | Accounts grow enough that a tick takes minutes: a worker pool per job. |
| `server/scheduler.go` | The whole clip is read into memory to publish. | Long videos are added: stream it. |
| `server/scheduler.go` | Stats are read every 12 hours for 14 days: about 28 reads per post. | X's per-read billing matters: read less often there. |
| `studio/studio.go` | Budget and cap are checked, not locked. | Overshooting by one clip matters: lock per owner. |
| `studio/studio.go` | Unestimable models are assumed to cost $1.00. | A model's real price is far above that. |
| `studio/studio.go` | Performance score is likes + 3 × replies, not normalized per platform. | One network dwarfs the others. |
| `higgsfield/higgsfield.go` | The request body uses Kling 3.0's field names. | A model with different field names is chosen. |
| `platform/tiktok.go` | Uploads are a single chunk, so clips over 64 MB fail. | Clips get that big. |
| `platform/facebook.go` | Only the first 25 Pages of a login are linked. | Someone manages more. |
| `auth/auth.go` | Login lockout counters are in memory. | It runs on more than one server. |
| `cmd/.../main.go` | `adduser` echoes the password. | It runs anywhere shared: read it with `golang.org/x/term`. |
