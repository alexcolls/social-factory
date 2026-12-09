// Package auth is the owners' login: bcrypt passwords, cookie sessions kept in the database, and a
// lockout after repeated failures.
package auth

import (
	"crypto/rand"
	"errors"
	"net/http"
	"net/mail"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/alexcolls/the-social-factory/internal/store"
)

const sessionCookie = "sf_session"
const sessionTTL = 30 * 24 * time.Hour

// MaxFailures failed attempts within failWindow lock a key (an email, or the signup code) for failWindow.
const MaxFailures, failWindow = 10, 15 * time.Minute

var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("timing-equalizer"), bcrypt.DefaultCost)

var ErrEmailTaken = errors.New("that email is already registered")

type Auth struct {
	db     *store.DB
	secure bool // session cookie only over HTTPS

	// ponytail: in-memory, resets on restart; fine for one server.
	mu       sync.Mutex
	failures map[string][]time.Time
}

func New(db *store.DB, secure bool) *Auth {
	return &Auth{db: db, secure: secure, failures: map[string][]time.Time{}}
}

// AddOwner creates an owner. replace (CLI only) resets an existing owner's password;
// signup never does, so it can't take over an account.
func (a *Auth) AddOwner(email, password string, replace bool) error {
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
		return ErrEmailTaken
	}
	return nil
}

// LockedOut records a failure for key when failed is set, and reports whether key is locked.
func (a *Auth) LockedOut(key string, now time.Time, failed bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	recent := a.failures[key][:0]
	for _, t := range a.failures[key] {
		if now.Sub(t) < failWindow {
			recent = append(recent, t)
		}
	}
	if failed {
		recent = append(recent, now)
	}
	a.failures[key] = recent
	if len(recent) == 0 {
		delete(a.failures, key)
	}
	return len(recent) >= MaxFailures
}

// Login checks the password and, when it's right, sets the session cookie.
func (a *Auth) Login(w http.ResponseWriter, email, password string) bool {
	email = strings.ToLower(strings.TrimSpace(email))
	if a.LockedOut(email, time.Now(), false) {
		return false
	}
	ok := a.checkLogin(w, email, password)
	if !ok {
		a.LockedOut(email, time.Now(), true)
	}
	return ok
}

func (a *Auth) checkLogin(w http.ResponseWriter, email, password string) bool {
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
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: a.secure,
	})
	return true
}

func (a *Auth) Logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		a.db.Exec(`DELETE FROM sessions WHERE token=?`, c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", MaxAge: -1})
}

// Owner is the logged-in owner's id.
func (a *Auth) Owner(r *http.Request) (int64, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return 0, false
	}
	var id int64
	err = a.db.QueryRow(`SELECT owner_id FROM sessions WHERE token=? AND expires_at>?`, c.Value, time.Now().Unix()).Scan(&id)
	return id, err == nil
}

// Require wraps a handler that needs a logged-in owner; anyone else goes to /login.
func (a *Auth) Require(h func(w http.ResponseWriter, r *http.Request, owner int64)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		owner, ok := a.Owner(r)
		if !ok {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		h(w, r, owner)
	}
}
