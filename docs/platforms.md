# Platforms

Each platform is enabled when both `<NAME>_CLIENT_ID` and `<NAME>_CLIENT_SECRET` are set; restart
the server after changing them. Every platform redirects back to the same pattern, so register this
**redirect URI** in each developer app:

```text
$BASE_URL/oauth/<platform>/callback      e.g. https://factory.example.com/oauth/youtube/callback
```

`<platform>` is `youtube`, `instagram`, `facebook`, `tiktok`, `linkedin` or `x`. Then open an
account's **settings** tab and press *Connect &lt;platform&gt;*.

If a login stops working (revoked, expired, or rejected with a `401`), the connection is flagged.
The account's pages show a banner, and settings has a *Reconnect* link that runs the same flow again.

| Platform | Posts as | Comment inbox | Stats | AI label sent |
|---|---|---|---|---|
| [YouTube](#youtube) | Shorts upload | read and reply | views, likes, comments | `containsSyntheticMedia` |
| [Instagram](#instagram) | Reels | read and reply | likes, comments | `is_ai_generated` |
| [Facebook](#facebook) | Page Reels | read and reply | — | `is_ai_generated` |
| [TikTok](#tiktok) | Direct post | — | views, likes, comments (public posts) | `is_aigc` |
| [LinkedIn](#linkedin) | Member post | — | — | — |
| [X](#x) | Post with video | read and reply | impressions, likes, replies | `made_with_ai` |

The scopes below are exactly what the code requests. Every platform has its own app review: until
your app passes it, expect sandbox limits such as test users only or private posts.

## YouTube

YouTube Data API v3. Source: [`internal/platform/youtube.go`](../internal/platform/youtube.go).

- **App:** a Google Cloud project with the *YouTube Data API v3* enabled, plus an OAuth client of type
  *Web application*. `YOUTUBE_CLIENT_ID` / `YOUTUBE_CLIENT_SECRET` are that client's id and secret.
- **Scope:** `https://www.googleapis.com/auth/youtube.force-ssl` (upload, read comments, reply).
  It asks for offline access with `prompt=consent`, so a refresh token is always returned. PKCE is used.
- **Connects:** the first channel of the Google account that logs in.
- **Posts:** a resumable upload, `public`, category 22, title from the hook (95 characters), description
  from caption and hashtags plus `#Shorts`. It declares *not made for kids*, *synthetic media* and *no
  paid placement*.
- **Limits:** the default quota is about 100 uploads a day per Google Cloud project, shared by every
  channel connected through it.

## Instagram

The *Instagram API with Instagram Login*, so no Facebook Page is needed. Graph API `v27.0`. Source:
[`internal/platform/instagram.go`](../internal/platform/instagram.go).

- **App:** a Meta app with the Instagram product and *Instagram API with Instagram Login*.
  `INSTAGRAM_CLIENT_ID` / `INSTAGRAM_CLIENT_SECRET` are the **Instagram** app id and secret, which are
  shown separately from the Meta app's own.
- **Scopes:** `instagram_business_basic`, `instagram_business_content_publish`,
  `instagram_business_manage_comments`. These need an Instagram professional (business or creator) account.
- **Tokens:** the short-lived token is exchanged for a 60-day one, refreshed automatically in its last week.
- **Posts:** this login can't upload bytes, so Instagram **downloads the clip** from a signed
  `$BASE_URL/media/...` link that is valid for 2 hours. `BASE_URL` must therefore be reachable from
  the internet over HTTPS. The container is polled for up to 5 minutes, then published. Caption limit: 2,200 characters.
- **Stats:** likes and comments. Views need an extra insights permission, which isn't requested.

## Facebook

Page Reels via the Graph API `v27.0`. Source: [`internal/platform/facebook.go`](../internal/platform/facebook.go).

- **App:** a Meta app with *Facebook Login*. `FACEBOOK_CLIENT_ID` / `FACEBOOK_CLIENT_SECRET` are the app id and secret.
- **Scopes:** `pages_show_list`, `pages_read_engagement`, `pages_manage_posts`,
  `pages_read_user_content`, `pages_manage_engagement`.
- **Connects:** **every Page** the login manages becomes its own connection (the first 25). The user
  token is exchanged for a long-lived one, and the Page tokens made from it don't expire.
- **Posts:** a Reel upload in three phases (start, upload bytes, finish), published right away, with
  title from the hook and description from caption and hashtags.
- **Stats:** none. Meta doesn't document engagement counts for Page Reels.

Bump `graphVersion` in `facebook.go` (shared with Instagram) before Meta retires it; each version is
supported for about two years.

## TikTok

Content Posting API, direct post. Source: [`internal/platform/tiktok.go`](../internal/platform/tiktok.go).

- **App:** a TikTok for Developers app with *Login Kit* and the *Content Posting API* (Direct Post).
  TikTok calls the id a **client key**: put it in `TIKTOK_CLIENT_ID`, and the client secret in `TIKTOK_CLIENT_SECRET`.
- **Scopes:** `user.info.basic`, `video.publish`, `video.list`.
- **Posts:** the privacy level is `PUBLIC_TO_EVERYONE` when the creator allows it, else `SELF_ONLY`.
  **Until TikTok audits your app, every post is private.** A private post has no public id, so the
  publish id is stored instead and it has no stats. Uploads are a single chunk, so clips over 64 MB fail.
- **Comments:** not available through this API.

## LinkedIn

Videos and Posts APIs, as the member who logs in. Source: [`internal/platform/linkedin.go`](../internal/platform/linkedin.go).

- **App:** a LinkedIn app with the *Share on LinkedIn* and *Sign In with LinkedIn using OpenID Connect* products.
- **Scopes:** `openid`, `profile`, `w_member_social`.
- **Logins:** they aren't refreshed and end after 60 days. Settings warns from 7 days before, and
  *Reconnect* starts a new 60 days.
- **Posts:** the video is uploaded in the parts LinkedIn asks for, processed (polled for up to 5
  minutes), then posted publicly to the main feed. The caption is escaped for LinkedIn's *little* text
  format, and hashtags are appended as real hashtags.
- **Comments and stats:** both need restricted LinkedIn products (Community Management API, member
  post analytics), so neither is read.
- **API version:** requests send `LinkedIn-Version: 202611`. LinkedIn retires versions after about a
  year, so bump `liVersion` in `linkedin.go` before then.

## X

API v2. Source: [`internal/platform/x.go`](../internal/platform/x.go).

- **App:** an X developer app with OAuth 2.0 enabled as a confidential client (web app).
  `X_CLIENT_ID` / `X_CLIENT_SECRET` are its OAuth 2.0 client id and secret. **Posting needs paid API credits.**
- **Scopes:** `tweet.read`, `tweet.write`, `users.read`, `media`, `offline.access`. PKCE is used.
- **Posts:** a chunked media upload (4 MB parts), polled until processing finishes, then a post of up
  to 280 characters, marked `made_with_ai`.
- **Comments:** replies from the last 7 days via recent search on the conversation, **billed per post read**.
- **Replies:** since February 2026, self-serve apps may only reply when *summoned*, so a reply from
  the inbox can be refused with a 403. The error is shown on the comment.
- **Stats:** `public_metrics` (impressions are shown as views), **billed as one post read** per call.
