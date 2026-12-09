package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

var ErrUnsupported = errors.New("not supported by this platform's API")

// Platform is one social network's official API.
type Platform interface {
	Name() string
	AuthURL(redirect, state, verifier string) string
	// Exchange turns the OAuth code into one or more connectable accounts (a Facebook login can manage several Pages).
	Exchange(ctx context.Context, redirect, code, verifier string) ([]Linked, error)
	// Refresh returns a fresh token, or t itself when it's still good.
	Refresh(ctx context.Context, t *oauth2.Token) (*oauth2.Token, error)
	Publish(ctx context.Context, tok string, c Connection, clip Clip, v Video) (id, url string, err error)
	Comments(ctx context.Context, tok string, c Connection, postID string) ([]Comment, error)
	Reply(ctx context.Context, tok string, c Connection, commentID, text string) error
	Stats(ctx context.Context, tok string, c Connection, postID string) (Stats, error) // ErrUnsupported if none
}

// Video is the clip to publish: its bytes, and a signed public link for APIs that fetch by URL.
type Video struct {
	Data []byte
	URL  string
}

type Linked struct {
	ExternalID, Handle string
	Token              *oauth2.Token
}

// loadPlatforms enables each platform whose <NAME>_CLIENT_ID and <NAME>_CLIENT_SECRET are set.
func loadPlatforms() map[string]Platform {
	makers := map[string]func(id, secret string) Platform{
		"youtube":   newYouTube,
		"instagram": newInstagram,
		"facebook":  newFacebook,
		"tiktok":    newTikTok,
		"linkedin":  newLinkedIn,
		"x":         newX,
	}
	out := map[string]Platform{}
	for name, mk := range makers {
		env := strings.ToUpper(name)
		id, secret := os.Getenv(env+"_CLIENT_ID"), os.Getenv(env+"_CLIENT_SECRET")
		if id != "" && secret != "" {
			out[name] = mk(id, secret)
		}
	}
	return out
}

func (a *App) redirectURL(platform string) string {
	return a.cfg.BaseURL + "/oauth/" + platform + "/callback"
}

// connect starts the OAuth flow for one of the owner's accounts.
func (a *App) connect(w http.ResponseWriter, r *http.Request, owner int64) {
	p, ok := a.platforms[r.PathValue("platform")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	accID, _ := strconv.ParseInt(r.FormValue("account"), 10, 64)
	if _, err := a.account(owner, accID); err != nil {
		http.NotFound(w, r)
		return
	}
	state, verifier := rand.Text(), oauth2.GenerateVerifier()
	a.db.Exec(`DELETE FROM oauth_states WHERE expires_at<?`, time.Now().Unix())
	if _, err := a.db.Exec(`INSERT INTO oauth_states(state, owner_id, account_id, platform, verifier, expires_at) VALUES(?,?,?,?,?,?)`,
		state, owner, accID, p.Name(), verifier, time.Now().Add(15*time.Minute).Unix()); err != nil {
		httpErr(w, err)
		return
	}
	http.Redirect(w, r, p.AuthURL(a.redirectURL(p.Name()), state, verifier), http.StatusSeeOther)
}

// oauthCallback finishes the flow; state must belong to the logged-in owner and this platform.
func (a *App) oauthCallback(w http.ResponseWriter, r *http.Request, owner int64) {
	p, ok := a.platforms[r.PathValue("platform")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	if e := r.FormValue("error"); e != "" {
		http.Error(w, "authorization declined: "+e+" "+r.FormValue("error_description"), http.StatusBadRequest)
		return
	}
	var accID int64
	var verifier string
	err := a.db.QueryRow(`DELETE FROM oauth_states WHERE state=? AND owner_id=? AND platform=? AND expires_at>? RETURNING account_id, verifier`,
		r.FormValue("state"), owner, p.Name(), time.Now().Unix()).Scan(&accID, &verifier)
	if err != nil {
		http.Error(w, "unknown or expired login attempt, start again", http.StatusBadRequest)
		return
	}
	linked, err := p.Exchange(r.Context(), a.redirectURL(p.Name()), r.FormValue("code"), verifier)
	if err != nil {
		httpErr(w, err)
		return
	}
	for _, l := range linked {
		tok, _ := json.Marshal(l.Token)
		if _, err := a.db.Exec(`INSERT INTO connections(account_id, platform, external_id, handle, token_enc) VALUES(?,?,?,?,?)
			ON CONFLICT(account_id, platform, external_id) DO UPDATE SET handle=excluded.handle, token_enc=excluded.token_enc`,
			accID, p.Name(), l.ExternalID, l.Handle, a.seal(tok)); err != nil {
			httpErr(w, err)
			return
		}
	}
	http.Redirect(w, r, "/accounts/"+strconv.FormatInt(accID, 10), http.StatusSeeOther)
}

// token returns a usable access token for a connection, refreshing and re-saving it when needed.
func (a *App) token(ctx context.Context, c Connection) (string, error) {
	p, ok := a.platforms[c.Platform]
	if !ok {
		return "", errors.New(c.Platform + " is not configured")
	}
	raw, err := a.open(c.TokenEnc)
	if err != nil {
		return "", err
	}
	var t oauth2.Token
	if err := json.Unmarshal(raw, &t); err != nil {
		return "", err
	}
	nt, err := p.Refresh(ctx, &t)
	if err != nil {
		return "", errors.New("token refresh failed, reconnect " + c.Platform + ": " + err.Error())
	}
	if nt.AccessToken != t.AccessToken {
		if b, err := json.Marshal(nt); err == nil {
			a.db.Exec(`UPDATE connections SET token_enc=? WHERE id=?`, a.seal(b), c.ID)
		}
	}
	return nt.AccessToken, nil
}

// std covers providers that follow OAuth 2.0 closely enough for x/oauth2 (Google, LinkedIn, X).
type std struct {
	name string
	cfg  oauth2.Config
	pkce bool
	opts []oauth2.AuthCodeOption
}

func (s *std) Name() string { return s.name }

func (s *std) conf(redirect string) *oauth2.Config {
	c := s.cfg
	c.RedirectURL = redirect
	return &c
}

func (s *std) AuthURL(redirect, state, verifier string) string {
	opts := s.opts
	if s.pkce {
		opts = append(opts[:len(opts):len(opts)], oauth2.S256ChallengeOption(verifier))
	}
	return s.conf(redirect).AuthCodeURL(state, opts...)
}

func (s *std) exchange(ctx context.Context, redirect, code, verifier string) (*oauth2.Token, error) {
	var opts []oauth2.AuthCodeOption
	if s.pkce {
		opts = append(opts, oauth2.VerifierOption(verifier))
	}
	return s.conf(redirect).Exchange(ctx, code, opts...)
}

func (s *std) Refresh(ctx context.Context, t *oauth2.Token) (*oauth2.Token, error) {
	return s.cfg.TokenSource(ctx, t).Token()
}
