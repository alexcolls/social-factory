package platform

import (
	"context"

	"golang.org/x/oauth2"
)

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
