package platform

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"time"

	"golang.org/x/oauth2"

	"github.com/alexcolls/the-social-factory/internal/httpx"
	"github.com/alexcolls/the-social-factory/internal/store"
)

// Instagram Reels via the Instagram API with Instagram Login (no Facebook Page needed).
// That login can't upload bytes, so Instagram fetches the clip from a signed, expiring BASE_URL link.
type instagram struct{ id, secret string }

const igGraph = "https://graph.instagram.com/" + graphVersion

func newInstagram(id, secret string) Platform { return &instagram{id: id, secret: secret} }

func (g *instagram) Name() string { return "instagram" }

func (g *instagram) AuthURL(redirect, state, _ string) string {
	return "https://www.instagram.com/oauth/authorize?" + url.Values{
		"client_id": {g.id}, "redirect_uri": {redirect}, "response_type": {"code"}, "state": {state},
		"scope": {"instagram_business_basic,instagram_business_content_publish,instagram_business_manage_comments"},
	}.Encode()
}

// unwrapData accepts both {"data":[{...}]} (as documented) and a flat {...} object.
func unwrapData(raw json.RawMessage, out any) error {
	var w struct{ Data []json.RawMessage }
	if json.Unmarshal(raw, &w) == nil && len(w.Data) > 0 {
		raw = w.Data[0]
	}
	return json.Unmarshal(raw, out)
}

func (g *instagram) Exchange(ctx context.Context, redirect, code, _ string) ([]Linked, error) {
	var raw json.RawMessage
	form := url.Values{"client_id": {g.id}, "client_secret": {g.secret}, "grant_type": {"authorization_code"},
		"redirect_uri": {redirect}, "code": {code}}
	if _, err := httpx.Call(ctx, "POST", "https://api.instagram.com/oauth/access_token", nil, form, &raw); err != nil {
		return nil, err
	}
	var short struct {
		AccessToken string `json:"access_token"`
	}
	if err := unwrapData(raw, &short); err != nil || short.AccessToken == "" {
		return nil, errors.New("instagram: no access token in code exchange")
	}
	var long igToken
	q := url.Values{"grant_type": {"ig_exchange_token"}, "client_secret": {g.secret}, "access_token": {short.AccessToken}}
	if _, err := httpx.Call(ctx, "GET", "https://graph.instagram.com/access_token?"+q.Encode(), nil, nil, &long); err != nil {
		return nil, err
	}
	var meRaw json.RawMessage
	if _, err := httpx.Call(ctx, "GET", igGraph+"/me?fields=user_id,username&access_token="+url.QueryEscape(long.AccessToken), nil, nil, &meRaw); err != nil {
		return nil, err
	}
	var me struct {
		UserID   httpx.FlexID `json:"user_id"` // the professional account id used for publishing
		Username string       `json:"username"`
	}
	if err := unwrapData(meRaw, &me); err != nil || me.UserID == "" {
		return nil, errors.New("instagram: could not read the account id")
	}
	return []Linked{{ExternalID: string(me.UserID), Handle: me.Username, Token: long.token()}}, nil
}

type igToken struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int64  `json:"expires_in"`
}

func (t igToken) token() *oauth2.Token {
	return &oauth2.Token{AccessToken: t.AccessToken, Expiry: time.Now().Add(time.Duration(t.ExpiresIn) * time.Second)}
}

// Refresh renews the 60-day token during its last week.
func (g *instagram) Refresh(ctx context.Context, t *oauth2.Token) (*oauth2.Token, error) {
	if time.Until(t.Expiry) > 7*24*time.Hour {
		return t, nil
	}
	var nt igToken
	q := url.Values{"grant_type": {"ig_refresh_token"}, "access_token": {t.AccessToken}}
	if _, err := httpx.Call(ctx, "GET", "https://graph.instagram.com/refresh_access_token?"+q.Encode(), nil, nil, &nt); err != nil {
		return nil, err
	}
	return nt.token(), nil
}

func (g *instagram) Publish(ctx context.Context, tok string, c store.Connection, clip store.Clip, v Video) (string, string, error) {
	var ctr struct{ ID string }
	form := url.Values{"media_type": {"REELS"}, "video_url": {v.URL}, "caption": {clip.Text(2200)},
		"share_to_feed": {"true"}, "is_ai_generated": {"true"}, "access_token": {tok}}
	if _, err := httpx.Call(ctx, "POST", igGraph+"/"+c.ExternalID+"/media", nil, form, &ctr); err != nil {
		return "", "", err
	}
	err := httpx.Poll(ctx, 15*time.Second, 20, func() (bool, error) {
		var s struct {
			StatusCode string `json:"status_code"`
			Status     string `json:"status"`
		}
		u := igGraph + "/" + ctr.ID + "?fields=status_code,status&access_token=" + url.QueryEscape(tok)
		if _, err := httpx.Call(ctx, "GET", u, nil, nil, &s); err != nil {
			return false, err
		}
		switch s.StatusCode {
		case "FINISHED":
			return true, nil
		case "ERROR", "EXPIRED":
			return false, errors.New("instagram: container " + s.StatusCode + " " + s.Status)
		}
		return false, nil
	})
	if err != nil {
		return "", "", err
	}
	var media struct{ ID string }
	if _, err := httpx.Call(ctx, "POST", igGraph+"/"+c.ExternalID+"/media_publish", nil,
		url.Values{"creation_id": {ctr.ID}, "access_token": {tok}}, &media); err != nil {
		return "", "", err
	}
	var link struct{ Permalink string }
	httpx.Call(ctx, "GET", igGraph+"/"+media.ID+"?fields=permalink&access_token="+url.QueryEscape(tok), nil, nil, &link) // best effort
	return media.ID, link.Permalink, nil
}

func (g *instagram) Comments(ctx context.Context, tok string, _ store.Connection, postID string) ([]store.Comment, error) {
	var r struct {
		Data []struct {
			ID, Text, Username string
			From               struct{ ID, Username string }
		}
	}
	u := igGraph + "/" + postID + "/comments?fields=id,text,username,from&access_token=" + url.QueryEscape(tok)
	if _, err := httpx.Call(ctx, "GET", u, nil, nil, &r); err != nil {
		return nil, err
	}
	var out []store.Comment
	for _, d := range r.Data {
		author := d.Username
		if author == "" {
			author = d.From.Username
		}
		out = append(out, store.Comment{ExternalID: d.ID, Author: author, AuthorID: d.From.ID, Text: d.Text})
	}
	return out, nil
}

func (g *instagram) Reply(ctx context.Context, tok string, _ store.Connection, commentID, text string) error {
	_, err := httpx.Call(ctx, "POST", igGraph+"/"+commentID+"/replies", nil, url.Values{"message": {text}, "access_token": {tok}}, nil)
	return err
}

// Stats reads likes and comments; views need the extra insights permission, so they're left out.
func (g *instagram) Stats(ctx context.Context, tok string, _ store.Connection, postID string) (store.Stats, error) {
	var r struct {
		Likes    int64 `json:"like_count"`
		Comments int64 `json:"comments_count"`
	}
	u := igGraph + "/" + postID + "?fields=like_count,comments_count&access_token=" + url.QueryEscape(tok)
	_, err := httpx.Call(ctx, "GET", u, nil, nil, &r)
	return store.Stats{Likes: r.Likes, Replies: r.Comments}, err
}
