package auth

import (
	"errors"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/alexcolls/the-social-factory/internal/store"
)

func newAuth(t *testing.T) *Auth {
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return New(db, true)
}

func TestLoginLocksOutAfterFailures(t *testing.T) {
	a := newAuth(t)
	if err := a.AddOwner("b@x.io", "password-b-123", false); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	if !a.Login(rec, "B@x.io ", "password-b-123") {
		t.Fatal("right password refused")
	}
	if c := rec.Result().Cookies(); len(c) != 1 || !c[0].Secure || !c[0].HttpOnly {
		t.Fatalf("session cookie = %+v", c)
	}
	if a.Login(httptest.NewRecorder(), "b@x.io", "wrong-password") {
		t.Fatal("wrong password accepted")
	}
	for range MaxFailures - 1 {
		a.Login(httptest.NewRecorder(), "b@x.io", "guess")
	}
	if a.Login(httptest.NewRecorder(), "b@x.io", "password-b-123") {
		t.Fatal("login allowed after too many failures")
	}
}

func TestAddOwnerReplacesOnlyWhenAsked(t *testing.T) {
	a := newAuth(t)
	if err := a.AddOwner("taken@x.io", "original-password", false); err != nil {
		t.Fatal(err)
	}
	if err := a.AddOwner("taken@x.io", "attacker-password", false); !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("second signup: %v, want ErrEmailTaken", err)
	}
	if !a.Login(httptest.NewRecorder(), "taken@x.io", "original-password") {
		t.Fatal("signup changed an existing owner's password")
	}
	if err := a.AddOwner("taken@x.io", "reset-password", true); err != nil { // the adduser CLI
		t.Fatal(err)
	}
	if !a.Login(httptest.NewRecorder(), "taken@x.io", "reset-password") {
		t.Fatal("adduser did not reset the password")
	}
}
