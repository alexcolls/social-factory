# Deployment

The supported setup is one Linux server running [`compose.yml`](../compose.yml): the app, behind
[Caddy](https://caddyserver.com), which gets and renews the TLS certificate for your domain.

- [Requirements](#requirements)
- [First start](#first-start)
- [Owners](#owners)
- [Upgrading](#upgrading)
- [Backups](#backups)
- [Running without Docker](#running-without-docker)

## Requirements

- A server with Docker and the Compose plugin.
- A domain whose DNS points at the server, with ports **80 and 443** open. Caddy needs both to get
  its certificate. The app's own port 8080 is not published.
- An OpenRouter API key and a Higgsfield API key and secret.
- A developer app for each platform you want to post to. See [platforms.md](./platforms.md).

## First start

```sh
git clone https://github.com/alexcolls/the-social-factory.git && cd the-social-factory
cp .env.example .env
```

Edit `.env`:

| | |
|---|---|
| `BASE_URL` | `https://<your domain>`, the same domain Caddy serves |
| `APP_KEY` | `openssl rand -base64 32`, and keep a copy somewhere safe (see [Backups](#backups)) |
| `OPENROUTER_API_KEY`, `HIGGSFIELD_KEY`, `HIGGSFIELD_SECRET` | your API keys |
| `OWNER_DAILY_CAP_USD` | the most one owner may spend on video in 24 hours |
| `<PLATFORM>_CLIENT_ID` / `_SECRET` | for each platform you set up |

`ADDR` and `DATA_DIR` don't matter here. `compose.yml` pins them to `:8080` and `/data` (the
volume) whatever `.env` says.

```sh
DOMAIN=factory.example.com docker compose up -d --build
docker compose logs -f app      # "platforms enabled" lists what's configured, then "listening"
```

`DOMAIN` can also go in a `.env` file next to `compose.yml`. Compose reads it for variable
substitution, and it's the same file the app reads.

## Owners

Create the first owner (the password prompt reads from your terminal, and the password is echoed):

```sh
docker compose exec app /sf adduser you@example.com
```

Running it again for the same email resets that owner's password. To let others sign up at
`/signup`, set `SIGNUP_CODE` to a long random code and restart. See [SECURITY.md](../SECURITY.md)
before you do: every owner spends your API credit, within `OWNER_DAILY_CAP_USD`.

## Upgrading

```sh
git pull
docker compose up -d --build
```

The database is brought up to date on every start: new tables, indexes and columns are added on
their own. A change that can't be made that way is called out as a breaking change in the
[changelog](../CHANGELOG.md), with what to do. Take a [backup](#backups) first all the same.
A render that was in flight during the restart is picked up again on the next start, because its
Higgsfield request id is already saved.

## Backups

Everything the app keeps is in the `data` volume:

| Path | |
|---|---|
| `/data/factory.db` (+ `-wal`, `-shm`) | owners, accounts, the review history the agent learns from, and the encrypted platform tokens |
| `/data/clips/<id>.mp4` | every downloaded clip |

`the-social-factory backup <dir>` copies both while the app keeps serving. It writes a consistent
snapshot of the database to `<dir>/factory-<UTC time>.db` (SQLite's `VACUUM INTO`), copies the clips
that `<dir>/clips` doesn't have yet, and deletes all but the newest 14 snapshots. Run daily, that's
two weeks of history.

**`APP_KEY` is not in the backup, on purpose.** The tokens in a snapshot can't be decrypted without
it, so keep it somewhere else, such as a password manager. Losing it isn't fatal, but every platform
then has to be reconnected.

The image runs as distroless's `nonroot` user (uid 65532), so the backup folder must belong to that
user. A folder it can't write to fails with `mkdir /backups/clips: permission denied`. Create it once:

```sh
sudo install -d -o 65532 -g 65532 -m 700 /srv/factory-backups
```

Then, from the project directory, by hand or from root's crontab:

```sh
docker compose run --rm -v /srv/factory-backups:/backups app backup /backups

# crontab -e (as root), daily at 03:00:
# 0 3 * * * cd /path/to/the-social-factory && docker compose run --rm -v /srv/factory-backups:/backups app backup /backups
```

A backup on the same disk doesn't survive that disk, so copy `/srv/factory-backups` off the server
as well (rsync, restic, object storage…).

### Restoring

On a new server, run `docker compose up -d` once first: that creates the `data` volume, owned by the
app's user. Then, with the **same `APP_KEY`** in `.env`:

```sh
docker compose stop app
docker run --rm --user 65532:65532 \
  -v "$(basename "$PWD")_data:/data" -v /srv/factory-backups:/backups:ro alpine sh -c '
    cp /backups/factory-20261209-030000.db /data/factory.db &&
    rm -f /data/factory.db-wal /data/factory.db-shm &&
    cp -n /backups/clips/*.mp4 /data/clips/'
docker compose start app
```

Replace `factory-20261209-030000.db` with the snapshot you want. The volume is named after the
compose project, which by default is the directory name; check it with `docker volume ls`.

## Running without Docker

```sh
make build
set -a; . ./.env; set +a
./the-social-factory adduser you@example.com
./the-social-factory serve
./the-social-factory backup /var/backups/the-social-factory   # e.g. daily from cron
```

Put it behind any reverse proxy that terminates HTTPS for `BASE_URL`, and keep `DATA_DIR` on a
disk you back up. The binary is static (`CGO_ENABLED=0`, pure-Go SQLite), and it needs CA
certificates and time zone data from the system. The image gets both from distroless.
