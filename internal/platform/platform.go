// Package platform is one client per social network's official API: OAuth, publishing a clip, and
// reading back comments and stats where the API allows it. One file per network.
package platform

import (
	"context"
	"errors"
	"os"
	"strings"

	"golang.org/x/oauth2"

	"github.com/alexcolls/the-social-factory/internal/store"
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
	Publish(ctx context.Context, tok string, c store.Connection, clip store.Clip, v Video) (id, url string, err error)
	Comments(ctx context.Context, tok string, c store.Connection, postID string) ([]store.Comment, error)
	Reply(ctx context.Context, tok string, c store.Connection, commentID, text string) error
	Stats(ctx context.Context, tok string, c store.Connection, postID string) (store.Stats, error) // ErrUnsupported if none
}

// Video is the clip to publish: its bytes, and a signed public link for APIs that fetch by URL.
type Video struct {
	Data []byte
	URL  string
}

// Linked is one profile an OAuth login can post as.
type Linked struct {
	ExternalID, Handle string
	Token              *oauth2.Token
}

// Load enables each platform whose <NAME>_CLIENT_ID and <NAME>_CLIENT_SECRET are set.
func Load() map[string]Platform {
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
