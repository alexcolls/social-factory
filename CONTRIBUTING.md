# Contributing

This project is [MIT licensed](./LICENSE). Report security issues privately, as described in
[SECURITY.md](./SECURITY.md). Do not open a public issue or pull request for a vulnerability.

## The rules, in one paragraph

Every change arrives as a pull request from a branch off `main`. The pull request title is a
Conventional Commit, `make check` passes, and it lands as a single squashed commit. Versions, tags
and [CHANGELOG.md](./CHANGELOG.md) are generated from those titles: nobody edits the changelog or
bumps a version by hand.

## Branches

Name a branch `<type>/<short-description>`, where the type matches the commit types below:

```text
feat/threads-platform
fix/tiktok-token-refresh
docs/platform-setup
```

## Commits and pull request titles

[Conventional Commits](https://www.conventionalcommits.org): `<type>(<scope>): <description>`.

| Type | For | Release |
|---|---|---|
| `feat` | a new capability | minor |
| `fix` | a bug fix | patch |
| `perf` | faster, same behaviour | patch |
| `refactor` | restructuring, same behaviour | none |
| `test` | tests only | none |
| `docs` | documentation only | none |
| `build` | Dockerfile, Makefile, go.mod | none |
| `ci` | `.github/` | none |
| `style` | formatting, the dashboard's CSS | none |
| `chore` | anything else | none |
| `revert` | undoing an earlier commit | patch |

A `!` after the type (`feat(store)!: …`) or a `BREAKING CHANGE:` footer cuts a major release. Use
it for a schema change an existing database can't take as is, a renamed environment variable, or a
removed route.

Scope is the package or area the change is about: `studio`, `platform`, `server`, `auth`, `store`,
`config`, `publish`, `docker`, `deps`, or a platform's name (`tiktok`, `x`, …). Write the description
as what the change does, in the imperative: `fix(instagram): wait for the container before publishing`.

The `pr-title` check enforces the format, because the squash commit takes the PR title as its message.

## Before you open a pull request

```sh
make check   # gofmt, go vet, golangci-lint, go test -race
```

CI runs the same steps, plus `go mod tidy` and a `docker build`. Install
[golangci-lint](https://golangci-lint.run) v2, or run `make check GOLANGCI_LINT=/path/to/golangci-lint`.

## Where code goes

| You are changing… | It lives in |
|---|---|
| a setting read from the environment | `internal/config`, plus `.env.example` and the README table |
| a table or column | `internal/store/schema.sql` and `models.go` |
| what the agent asks the LLM | `internal/studio/prompts.go` |
| generation, budgets, reviews, learning | `internal/studio` |
| a social network's API | `internal/platform/<name>.go` |
| a page, route or form | `internal/server` (`handlers.go`, `templates/`) |
| what runs on a timer | `internal/server/scheduler.go` |
| logins and sessions | `internal/auth` |
| a command-line command | `cmd/the-social-factory` |

Dependencies point one way: `server` → `studio`, `platform`, `auth` → `store`, the API clients and
`httpx`. Nothing under `internal/` imports `server`. [docs/architecture.md](./docs/architecture.md)
has the map.

### The schema

`schema.sql` runs on every start, and every statement in it is `IF NOT EXISTS`. That creates new
tables and indexes on an existing database, but **it never alters a table that already exists**. A
new column therefore goes in two places:

1. the table's `CREATE TABLE` in `schema.sql`, for new databases;
2. the end of `addedColumns` in `internal/store/db.go`, with a default, for existing ones.
   `store.Open` adds whichever columns are missing.

`addedColumns` is append-only. Anything `ADD COLUMN` can't do (renaming, dropping, changing a type)
is a breaking change, and the commit has to say what operators must do.

### Adding a platform

1. Write `internal/platform/<name>.go` implementing `Platform`. Use the `std` helper when the
   provider's OAuth works with `golang.org/x/oauth2`. Return `ErrUnsupported` from `Comments`,
   `Reply` or `Stats` when the API has no way to do it; the scheduler skips those quietly.
2. Register it in `Load()` in `platform.go`. Its env vars are `<NAME>_CLIENT_ID` and `<NAME>_CLIENT_SECRET`.
3. Set the platform's AI-generated-content label, if its API has one.
4. Add both variables to `.env.example`, a row to the README's platform table, and a section to
   [docs/platforms.md](./docs/platforms.md) with scopes, redirect URI and limits.
5. Try it against the real API. The tests can't tell you whether a field name or an upload flow is right.

## Code conventions

- **The simplest thing that works.** The standard library first, then a dependency that's already
  in `go.mod`. A new dependency needs a reason in the PR.
- **`ponytail:` comments mark deliberate shortcuts.** When you cut a corner that has a known limit
  (a global lock, a single-chunk upload, an in-memory counter), say what the limit is and how to lift
  it: `// ponytail: one chunk; TikTok caps a single chunk at 64 MB, chunk the upload if clips get that big.`
  Grep for `ponytail:` to see the current list.
- **Ignored errors are deliberate.** `errcheck` is off, because deferred `Close`, writes to buffers
  and best-effort database writes are ignored on purpose. Where the reason isn't obvious, say it in a comment.
- **Owner scoping is not optional.** Every handler reads through `store.DB.Account` / `store.DB.Clip`,
  or joins to `accounts.owner_id` itself, so another owner's id is simply "not found".
- **Secrets stay out of errors and logs.** Outbound calls go through `httpx.Call`, which strips query
  strings from errors. Don't log a token, a URL that holds one, or a request body.

## Tests

Tests sit beside the code (`studio_test.go` next to `studio.go`) and are hermetic: outside APIs are
`httptest` servers, platforms are fakes behind the `Platform` interface, and SQLite runs in
`t.TempDir()`. A change that touches money (budgets, the owner cap), permissions (owner scoping,
logins, signed links) or what gets published needs a test that fails without it.

## Releases

[`.github/workflows/release.yml`](.github/workflows/release.yml) runs
[semantic-release](https://semantic-release.gitbook.io) after `ci` goes green on a push to `main`.
It reads the Conventional Commits since the last tag, then:

1. picks the next version (`feat` → minor, `fix`/`perf` → patch, breaking → major);
2. writes the release notes into `CHANGELOG.md` and the version into the README badge;
3. commits both as `chore(release): vX.Y.Z [skip actions]`, tags `vX.Y.Z` and publishes a GitHub Release.

The first run tags the current `main` as `v0.1.0`, the baseline, and releases nothing. Every release
after it is a normal bump over that tag. [`.releaserc.json`](.releaserc.json) holds the configuration.

Dependabot opens weekly update PRs for Go modules (`chore(deps)`), GitHub Actions (`ci`) and the
Docker base images (`build`). They go through the same gate as everything else.
