package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/http"
	"net/mail"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const sessionCookie = "sf_session"
const sessionTTL = 30 * 24 * time.Hour

var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("timing-equalizer"), bcrypt.DefaultCost)

var errEmailTaken = errors.New("that email is already registered")

// addOwner creates an owner. replace (CLI only) resets an existing owner's password;
// signup never does, so it can't take over an account.
func (a *App) addOwner(email, password string, replace bool) error {
	email = strings.ToLower(strings.TrimSpace(email))
	if addr, err := mail.ParseAddress(email); err != nil || addr.Address != email {
		return errors.New("not a valid email address")
	}
	if len(password) < 10 || len(password) > 72 { // bcrypt ignores bytes past 72
		return errors.New("password must be 10–72 characters")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	q := `INSERT INTO owners(email, pw_hash) VALUES(?, ?) ON CONFLICT(email) DO NOTHING`
	if replace {
		q = `INSERT INTO owners(email, pw_hash) VALUES(?, ?) ON CONFLICT(email) DO UPDATE SET pw_hash=excluded.pw_hash`
	}
	res, err := a.db.Exec(q, email, hash)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errEmailTaken
	}
	return nil
}

// failures counts recent failed logins per email; after maxFailures the email is locked for failWindow.
// ponytail: in-memory, resets on restart; fine for one server.
var failures = struct {
	sync.Mutex
	m map[string][]time.Time
}{m: map[string][]time.Time{}}

const maxFailures, failWindow = 10, 15 * time.Minute

func lockedOut(email string, now time.Time, failed bool) bool {
	failures.Lock()
	defer failures.Unlock()
	recent := failures.m[email][:0]
	for _, t := range failures.m[email] {
		if now.Sub(t) < failWindow {
			recent = append(recent, t)
		}
	}
	if failed {
		recent = append(recent, now)
	}
	failures.m[email] = recent
	if len(recent) == 0 {
		delete(failures.m, email)
	}
	return len(recent) >= maxFailures
}

func (a *App) login(w http.ResponseWriter, email, password string) bool {
	email = strings.ToLower(strings.TrimSpace(email))
	if lockedOut(email, time.Now(), false) {
		return false
	}
	ok := a.checkLogin(w, email, password)
	if !ok {
		lockedOut(email, time.Now(), true)
	}
	return ok
}

func (a *App) checkLogin(w http.ResponseWriter, email, password string) bool {
	var id int64
	var hash []byte
	err := a.db.QueryRow(`SELECT id, pw_hash FROM owners WHERE email=?`, email).Scan(&id, &hash)
	if err != nil {
		// Same cost as a real check, so response time doesn't reveal which emails exist.
		bcrypt.CompareHashAndPassword(dummyHash, []byte(password))
		return false
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(password)) != nil {
		return false
	}
	a.db.Exec(`DELETE FROM sessions WHERE expires_at<?`, time.Now().Unix())
	token := rand.Text()
	exp := time.Now().Add(sessionTTL)
	if _, err := a.db.Exec(`INSERT INTO sessions(token, owner_id, expires_at) VALUES(?, ?, ?)`, token, id, exp.Unix()); err != nil {
		return false
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/", Expires: exp,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: strings.HasPrefix(a.cfg.BaseURL, "https://"),
	})
	return true
}

func (a *App) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		a.db.Exec(`DELETE FROM sessions WHERE token=?`, c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", MaxAge: -1})
}

func (a *App) ownerID(r *http.Request) (int64, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return 0, false
	}
	var id int64
	err = a.db.QueryRow(`SELECT owner_id FROM sessions WHERE token=? AND expires_at>?`, c.Value, time.Now().Unix()).Scan(&id)
	return id, err == nil
}

// authed wraps a handler that needs a logged-in owner.
func (a *App) authed(h func(w http.ResponseWriter, r *http.Request, owner int64)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		owner, ok := a.ownerID(r)
		if !ok {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		h(w, r, owner)
	}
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

func notFound(err error) bool { return errors.Is(err, sql.ErrNoRows) }
