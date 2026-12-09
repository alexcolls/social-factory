# Security policy

Contribution rules live in [CONTRIBUTING.md](./CONTRIBUTING.md).

## Reporting a vulnerability

**Do not open a public issue or pull request for a security problem.**

Report it privately through [GitHub Security Advisories](https://github.com/alexcolls/the-social-factory/security/advisories/new),
or contact the repository owner ([@alexcolls](https://github.com/alexcolls)) directly. Please include:

- what the issue is and which part it affects (logins and sessions, the dashboard, OAuth connections,
  signed media links, a platform client, the image or compose setup);
- steps to reproduce it, or a proof of concept;
- the impact you believe it has, and any fix you'd suggest.

Expect an acknowledgement within a few days. Please give us a reasonable window to ship a fix before
discussing the issue anywhere else.

## Supported versions

Only the latest release on `main` gets fixes. See [Releases](./CONTRIBUTING.md#releases).

## What the server protects, and how

The server holds OAuth tokens that can post to your social accounts, plus API keys that spend money.
These are the protections in place.

**Owners and sessions** ([`internal/auth`](./internal/auth))
- Passwords are bcrypt hashes; 10–72 characters (bcrypt ignores bytes past 72).
- A failed login takes as long for an unknown email as for a known one, so timing doesn't reveal who has an account.
- 10 failed logins for an email within 15 minutes lock that email for 15 minutes. Wrong signup codes
  share one counter, so guessing the invite code is slowed the same way. The counters live in memory
  and reset when the server restarts.
- Sessions are random tokens stored in the database. The cookie is `HttpOnly` and `SameSite=Lax`,
  lasts 30 days, and is `Secure` when `BASE_URL` is `https://`.
- Signup is off unless `SIGNUP_CODE` is set. The code is compared in constant time. Signup never
  changes an existing owner's password; only the `adduser` command can.

**Isolation between owners**
- Every lookup a request makes is scoped to the logged-in owner. Another owner's account, clip,
  post, comment or connection id answers *404 not found*, the same as an id that doesn't exist.

**Requests**
- Every state-changing form is a `POST`, and the whole handler sits behind Go's `http.CrossOriginProtection`,
  which rejects cross-origin unsafe requests.
- After a form, the server redirects only back to a page on its own host.

**Platform connections** ([`internal/server/connect.go`](./internal/server/connect.go))
- OAuth tokens are encrypted at rest with AES-256-GCM under `APP_KEY`.
- The OAuth `state` is single-use, expires after 15 minutes, and is bound to the owner, the account
  and the platform. YouTube and X also use PKCE.
- Errors from outbound API calls never include a URL's query string, where some APIs take tokens
  ([`internal/httpx`](./internal/httpx)).

**Media links** ([`internal/server/media.go`](./internal/server/media.go))
- `/media/...` is the one public route. It exists for Instagram, which downloads the clip itself.
  Each link is signed with HMAC-SHA256 under a key derived from `APP_KEY` (not the token-encryption
  key itself), expires 2 hours after publishing starts, and serves approved clips only.

## Operating it safely

- **`APP_KEY`** is the one secret that matters most. Generate it with `openssl rand -base64 32` and
  keep it out of the repository; `.env` and every `.env.*` except `.env.example` are git-ignored.
  The key alone decrypts nothing. With a copy of the database it decrypts every stored token, so if
  both may have leaked, revoke the app's access on each platform, set a new key and reconnect.
  A new key makes the old tokens unreadable either way.
- **`SIGNUP_CODE`** lets anyone who knows it spend your OpenRouter and Higgsfield credit, within
  `OWNER_DAILY_CAP_USD`. Use a long random code (`openssl rand -hex 16`), and clear it once everyone has joined.
- **Serve over HTTPS.** `compose.yml` puts the app behind Caddy, which gets a certificate for `DOMAIN`.
  Don't publish port 8080 directly.
- **Back up with `the-social-factory backup`**, as [docs/deployment.md](./docs/deployment.md#backups)
  shows. The snapshots hold every owner's data and the encrypted tokens, so keep the backup folder
  private (the documented setup makes it `0700`). `APP_KEY` is left out of them on purpose: store it
  somewhere else.
- **The API keys are spending authority.** Put spending limits on your OpenRouter and Higgsfield
  accounts too. Treat the in-app budgets as a second line of defence, not the only one.
