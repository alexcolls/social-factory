package platform

import (
	"bytes"
	"context"
	"errors"
	"mime/multipart"
	"net/url"
	"strconv"
	"time"

	"golang.org/x/oauth2"

	"github.com/alexcolls/the-social-factory/internal/httpx"
	"github.com/alexcolls/the-social-factory/internal/store"
)

// X (Twitter) API v2: chunked media upload, then a post. Needs paid API credits.
// Since Feb 2026, self-serve apps may only reply when "summoned", so inbox replies can be refused with a 403.
type xPlatform struct{ std }

const xAPI = "https://api.x.com/2"

func newX(id, secret string) Platform {
	return &xPlatform{std{
		name: "x",
		cfg: oauth2.Config{
			ClientID: id, ClientSecret: secret,
			Endpoint: oauth2.Endpoint{AuthURL: "https://x.com/i/oauth2/authorize",
				TokenURL: xAPI + "/oauth2/token", AuthStyle: oauth2.AuthStyleInHeader},
			Scopes: []string{"tweet.read", "tweet.write", "users.read", "media", "offline.access"},
		},
		pkce: true,
	}}
}

func (x *xPlatform) Exchange(ctx context.Context, redirect, code, verifier string) ([]Linked, error) {
	tok, err := x.exchange(ctx, redirect, code, verifier)
	if err != nil {
		return nil, err
	}
	var me struct{ Data struct{ ID, Username string } }
	if _, err := httpx.Call(ctx, "GET", xAPI+"/users/me", httpx.Bearer(tok.AccessToken), nil, &me); err != nil {
		return nil, err
	}
	return []Linked{{ExternalID: me.Data.ID, Handle: me.Data.Username, Token: tok}}, nil
}

type xProcessing struct {
	State          string `json:"state"` // pending, in_progress, succeeded, failed
	CheckAfterSecs int    `json:"check_after_secs"`
}

func (x *xPlatform) Publish(ctx context.Context, tok string, c store.Connection, clip store.Clip, v Video) (string, string, error) {
	var init struct{ Data struct{ ID string } }
	body := map[string]any{"media_type": "video/mp4", "total_bytes": len(v.Data), "media_category": "tweet_video"}
	if _, err := httpx.Call(ctx, "POST", xAPI+"/media/upload/initialize", httpx.Bearer(tok), body, &init); err != nil {
		return "", "", err
	}
	id := init.Data.ID
	const chunk = 4 << 20
	for i := 0; i*chunk < len(v.Data); i++ {
		part := v.Data[i*chunk : min((i+1)*chunk, len(v.Data))]
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		mw.WriteField("segment_index", strconv.Itoa(i))
		fw, _ := mw.CreateFormFile("media", "clip.mp4")
		fw.Write(part)
		mw.Close()
		hdr := httpx.Bearer(tok)
		hdr["Content-Type"] = mw.FormDataContentType()
		if _, err := httpx.Call(ctx, "POST", xAPI+"/media/upload/"+id+"/append", hdr, buf.Bytes(), nil); err != nil {
			return "", "", err
		}
	}
	var fin struct {
		Data struct {
			ProcessingInfo *xProcessing `json:"processing_info"`
		}
	}
	if _, err := httpx.Call(ctx, "POST", xAPI+"/media/upload/"+id+"/finalize", httpx.Bearer(tok), nil, &fin); err != nil {
		return "", "", err
	}
	if fin.Data.ProcessingInfo != nil { // absent means ready
		err := httpx.Poll(ctx, 5*time.Second, 60, func() (bool, error) {
			var s struct {
				Data struct {
					ProcessingInfo xProcessing `json:"processing_info"`
				}
			}
			if _, err := httpx.Call(ctx, "GET", xAPI+"/media/upload?command=STATUS&media_id="+url.QueryEscape(id), httpx.Bearer(tok), nil, &s); err != nil {
				return false, err
			}
			if s.Data.ProcessingInfo.State == "failed" {
				return false, errors.New("x: video processing failed")
			}
			return s.Data.ProcessingInfo.State == "succeeded", nil
		})
		if err != nil {
			return "", "", err
		}
	}
	var post struct{ Data struct{ ID string } }
	req := map[string]any{"text": clip.Text(280), "media": map[string]any{"media_ids": []string{id}}, "made_with_ai": true}
	if _, err := httpx.Call(ctx, "POST", xAPI+"/tweets", httpx.Bearer(tok), req, &post); err != nil {
		return "", "", err
	}
	return post.Data.ID, "https://x.com/" + url.PathEscape(c.Handle) + "/status/" + post.Data.ID, nil
}

// Comments reads replies from the last 7 days (recent search), billed per post read.
func (x *xPlatform) Comments(ctx context.Context, tok string, _ store.Connection, postID string) ([]store.Comment, error) {
	var r struct {
		Data []struct {
			ID     string `json:"id"`
			Text   string `json:"text"`
			Author string `json:"author_id"`
		}
		Includes struct {
			Users []struct{ ID, Username string }
		}
	}
	q := url.Values{"query": {"conversation_id:" + postID}, "tweet.fields": {"author_id"},
		"expansions": {"author_id"}, "user.fields": {"username"}, "max_results": {"100"}}
	if _, err := httpx.Call(ctx, "GET", xAPI+"/tweets/search/recent?"+q.Encode(), httpx.Bearer(tok), nil, &r); err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, u := range r.Includes.Users {
		names[u.ID] = u.Username
	}
	var out []store.Comment
	for _, d := range r.Data {
		out = append(out, store.Comment{ExternalID: d.ID, Author: names[d.Author], AuthorID: d.Author, Text: d.Text})
	}
	return out, nil
}

func (x *xPlatform) Reply(ctx context.Context, tok string, _ store.Connection, commentID, text string) error {
	body := map[string]any{"text": httpx.Trunc(text, 280), "reply": map[string]any{"in_reply_to_tweet_id": commentID}}
	_, err := httpx.Call(ctx, "POST", xAPI+"/tweets", httpx.Bearer(tok), body, nil)
	return err
}

// Stats reads public_metrics; each call is billed as one post read.
func (x *xPlatform) Stats(ctx context.Context, tok string, _ store.Connection, postID string) (store.Stats, error) {
	var r struct {
		Data struct {
			M struct {
				Impressions int64 `json:"impression_count"`
				Likes       int64 `json:"like_count"`
				Replies     int64 `json:"reply_count"`
			} `json:"public_metrics"`
		}
	}
	u := xAPI + "/tweets/" + url.PathEscape(postID) + "?tweet.fields=public_metrics"
	_, err := httpx.Call(ctx, "GET", u, httpx.Bearer(tok), nil, &r)
	return store.Stats{Views: r.Data.M.Impressions, Likes: r.Data.M.Likes, Replies: r.Data.M.Replies}, err
}
