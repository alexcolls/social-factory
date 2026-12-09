package platform

import (
	"context"
	"errors"
	"net/url"
	"strconv"

	"golang.org/x/oauth2"

	"github.com/alexcolls/the-social-factory/internal/httpx"
	"github.com/alexcolls/the-social-factory/internal/store"
)

// Facebook Page Reels via the Graph API. One Facebook login links every Page the user manages;
// Page tokens made from a long-lived user token don't expire.
type facebook struct{ id, secret string }

// graphVersion is shared with Instagram; Meta supports each version for about two years.
const graphVersion = "v27.0"
const fbGraph = "https://graph.facebook.com/" + graphVersion

func newFacebook(id, secret string) Platform { return &facebook{id, secret} }

func (f *facebook) Name() string { return "facebook" }

func (f *facebook) AuthURL(redirect, state, _ string) string {
	return "https://www.facebook.com/" + graphVersion + "/dialog/oauth?" + url.Values{
		"client_id": {f.id}, "redirect_uri": {redirect}, "state": {state}, "response_type": {"code"},
		"scope": {"pages_show_list,pages_read_engagement,pages_manage_posts,pages_read_user_content,pages_manage_engagement"},
	}.Encode()
}

func (f *facebook) Exchange(ctx context.Context, redirect, code, _ string) ([]Linked, error) {
	var short, long struct {
		AccessToken string `json:"access_token"`
	}
	q := url.Values{"client_id": {f.id}, "client_secret": {f.secret}, "redirect_uri": {redirect}, "code": {code}}
	if _, err := httpx.Call(ctx, "GET", fbGraph+"/oauth/access_token?"+q.Encode(), nil, nil, &short); err != nil {
		return nil, err
	}
	q = url.Values{"grant_type": {"fb_exchange_token"}, "client_id": {f.id}, "client_secret": {f.secret}, "fb_exchange_token": {short.AccessToken}}
	if _, err := httpx.Call(ctx, "GET", fbGraph+"/oauth/access_token?"+q.Encode(), nil, nil, &long); err != nil {
		return nil, err
	}
	var pages struct {
		Data []struct {
			ID, Name    string
			AccessToken string `json:"access_token"`
		}
	}
	// ponytail: first page of results (25 Pages); follow paging.next if someone manages more.
	if _, err := httpx.Call(ctx, "GET", fbGraph+"/me/accounts?fields=id,name,access_token&access_token="+url.QueryEscape(long.AccessToken), nil, nil, &pages); err != nil {
		return nil, err
	}
	if len(pages.Data) == 0 {
		return nil, errors.New("facebook: this login manages no Pages")
	}
	var out []Linked
	for _, p := range pages.Data {
		out = append(out, Linked{ExternalID: p.ID, Handle: p.Name, Token: &oauth2.Token{AccessToken: p.AccessToken}})
	}
	return out, nil
}

func (f *facebook) Refresh(_ context.Context, t *oauth2.Token) (*oauth2.Token, error) { return t, nil }

func (f *facebook) Publish(ctx context.Context, tok string, c store.Connection, clip store.Clip, v Video) (string, string, error) {
	var start struct {
		VideoID   string `json:"video_id"`
		UploadURL string `json:"upload_url"`
	}
	if _, err := httpx.Call(ctx, "POST", fbGraph+"/"+c.ExternalID+"/video_reels", nil,
		url.Values{"upload_phase": {"start"}, "access_token": {tok}}, &start); err != nil {
		return "", "", err
	}
	if start.UploadURL == "" {
		start.UploadURL = "https://rupload.facebook.com/video-upload/" + graphVersion + "/" + start.VideoID
	}
	hdr := map[string]string{"Authorization": "OAuth " + tok, "offset": "0", "file_size": strconv.Itoa(len(v.Data)),
		"Content-Type": "application/octet-stream"}
	if _, err := httpx.Call(ctx, "POST", start.UploadURL, hdr, v.Data, nil); err != nil {
		return "", "", err
	}
	var fin struct {
		Success bool   `json:"success"`
		PostID  string `json:"post_id"`
	}
	form := url.Values{"upload_phase": {"finish"}, "video_id": {start.VideoID}, "video_state": {"PUBLISHED"},
		"description": {clip.Text(0)}, "title": {httpx.Trunc(clip.Hook, 100)}, "is_ai_generated": {"true"}, "access_token": {tok}}
	if _, err := httpx.Call(ctx, "POST", fbGraph+"/"+c.ExternalID+"/video_reels", nil, form, &fin); err != nil {
		return "", "", err
	}
	if !fin.Success {
		return "", "", errors.New("facebook: publish not accepted")
	}
	// Comments read most reliably from the Page post id; fall back to the video id when it isn't returned.
	id := fin.PostID
	if id == "" {
		id = start.VideoID
	}
	return id, "https://www.facebook.com/reel/" + start.VideoID, nil
}

func (f *facebook) Comments(ctx context.Context, tok string, _ store.Connection, postID string) ([]store.Comment, error) {
	var r struct {
		Data []struct {
			ID, Message string
			From        struct{ ID, Name string }
		}
	}
	u := fbGraph + "/" + postID + "/comments?filter=toplevel&fields=id,message,from&access_token=" + url.QueryEscape(tok)
	if _, err := httpx.Call(ctx, "GET", u, nil, nil, &r); err != nil {
		return nil, err
	}
	var out []store.Comment
	for _, d := range r.Data {
		out = append(out, store.Comment{ExternalID: d.ID, Author: d.From.Name, AuthorID: d.From.ID, Text: d.Message})
	}
	return out, nil
}

func (f *facebook) Reply(ctx context.Context, tok string, _ store.Connection, commentID, text string) error {
	_, err := httpx.Call(ctx, "POST", fbGraph+"/"+commentID+"/comments", nil, url.Values{"message": {text}, "access_token": {tok}}, nil)
	return err
}

// Stats: Meta doesn't document engagement counts for Page reels, so they aren't read.
func (f *facebook) Stats(context.Context, string, store.Connection, string) (store.Stats, error) {
	return store.Stats{}, ErrUnsupported
}
