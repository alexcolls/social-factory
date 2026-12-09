package server

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"golang.org/x/oauth2"

	"github.com/alexcolls/the-social-factory/internal/httpx"
	"github.com/alexcolls/the-social-factory/internal/store"
)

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
	if _, err := a.db.Account(owner, accID); err != nil {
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
		if _, err := a.db.Exec(`INSERT INTO connections(account_id, platform, external_id, handle, token_enc, expires_at) VALUES(?,?,?,?,?,?)
			ON CONFLICT(account_id, platform, external_id) DO UPDATE
			SET handle=excluded.handle, token_enc=excluded.token_enc, expires_at=excluded.expires_at, error=''`,
			accID, p.Name(), l.ExternalID, l.Handle, a.seal(tok), expiresAt(l.Token)); err != nil {
			httpErr(w, err)
			return
		}
	}
	http.Redirect(w, r, "/accounts/"+strconv.FormatInt(accID, 10), http.StatusSeeOther)
}

// token returns a usable access token for a connection, refreshing and re-saving it when needed.
func (a *App) token(ctx context.Context, c store.Connection) (string, error) {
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
		err = errors.New("login expired or was revoked, reconnect " + c.Platform + ": " + err.Error())
		a.markConnection(c.ID, err.Error())
		return "", err
	}
	if nt.AccessToken != t.AccessToken {
		if b, err := json.Marshal(nt); err == nil {
			a.db.Exec(`UPDATE connections SET token_enc=?, expires_at=? WHERE id=?`, a.seal(b), expiresAt(nt), c.ID)
		}
	}
	return nt.AccessToken, nil
}

// markConnection flags a connection whose login stopped working; the account page asks the owner to reconnect.
func (a *App) markConnection(id int64, msg string) {
	a.db.Exec(`UPDATE connections SET error=? WHERE id=?`, httpx.Trunc(msg, 300), id)
}

func expiresAt(t *oauth2.Token) int64 {
	if t.Expiry.IsZero() {
		return 0
	}
	return t.Expiry.Unix()
}

// seal/open encrypt OAuth tokens at rest with AES-256-GCM (APP_KEY).
func (a *App) seal(plain []byte) []byte {
	gcm := a.gcm()
	nonce := make([]byte, gcm.NonceSize())
	rand.Read(nonce)
	return gcm.Seal(nonce, nonce, plain, nil)
}

func (a *App) open(box []byte) ([]byte, error) {
	gcm := a.gcm()
	if len(box) < gcm.NonceSize() {
		return nil, errors.New("sealed token too short")
	}
	return gcm.Open(nil, box[:gcm.NonceSize()], box[gcm.NonceSize():], nil)
}

func (a *App) gcm() cipher.AEAD {
	block, err := aes.NewCipher(a.cfg.Key) // key length is checked at startup
	if err != nil {
		panic(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		panic(err)
	}
	return gcm
}
