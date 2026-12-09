package main

import (
	"context"
	"errors"
	"net/url"
	"strconv"

	"golang.org/x/oauth2"
)

// YouTube Shorts via Data API v3. Shorts are ordinary uploads: vertical and short.
// Default quota: 100 uploads/day per Google Cloud project.
type youtube struct{ std }

const ytAPI = "https://www.googleapis.com/youtube/v3"

func newYouTube(id, secret string) Platform {
	return &youtube{std{
		name: "youtube",
		cfg: oauth2.Config{
			ClientID: id, ClientSecret: secret,
			Endpoint: oauth2.Endpoint{AuthURL: "https://accounts.google.com/o/oauth2/v2/auth",
				TokenURL: "https://oauth2.googleapis.com/token", AuthStyle: oauth2.AuthStyleInParams},
			// force-ssl covers uploading, reading and replying to comments.
			Scopes: []string{"https://www.googleapis.com/auth/youtube.force-ssl"},
		},
		pkce: true,
		opts: []oauth2.AuthCodeOption{oauth2.AccessTypeOffline, oauth2.SetAuthURLParam("prompt", "consent")},
	}}
}

func (y *youtube) Exchange(ctx context.Context, redirect, code, verifier string) ([]Linked, error) {
	tok, err := y.exchange(ctx, redirect, code, verifier)
	if err != nil {
		return nil, err
	}
	var r struct {
		Items []struct {
			ID      string
			Snippet struct{ Title, CustomURL string }
		}
	}
	if _, err := call(ctx, "GET", ytAPI+"/channels?part=snippet&mine=true", bearer(tok.AccessToken), nil, &r); err != nil {
		return nil, err
	}
	if len(r.Items) == 0 {
		return nil, errors.New("this Google account has no YouTube channel")
	}
	ch := r.Items[0]
	handle := ch.Snippet.CustomURL
	if handle == "" {
		handle = ch.Snippet.Title
	}
	return []Linked{{ExternalID: ch.ID, Handle: handle, Token: tok}}, nil
}

func (y *youtube) Publish(ctx context.Context, tok string, _ Connection, clip Clip, v Video) (string, string, error) {
	video := v.Data
	title := clip.Hook
	if title == "" {
		title = clip.Caption
	}
	meta := map[string]any{
		"snippet": map[string]any{
			"title":       trunc(title, 95),
			"description": clip.Text(4900) + "\n#Shorts",
			"categoryId":  "22",
		},
		"status": map[string]any{
			"privacyStatus":           "public",
			"selfDeclaredMadeForKids": false,
			"containsSyntheticMedia":  true, // AI-generated disclosure
		},
		// Omitting this no longer means "no paid placement" (Nov 2026), so say it.
		"paidProductPlacementDetails": map[string]any{"hasPaidProductPlacement": false},
	}
	hdr := bearer(tok)
	hdr["X-Upload-Content-Type"] = "video/mp4"
	hdr["X-Upload-Content-Length"] = strconv.Itoa(len(video))
	h, err := call(ctx, "POST", "https://www.googleapis.com/upload/youtube/v3/videos?uploadType=resumable&part=snippet,status,paidProductPlacementDetails", hdr, meta, nil)
	if err != nil {
		return "", "", err
	}
	loc := h.Get("Location")
	if loc == "" {
		return "", "", errors.New("youtube: no upload session URL")
	}
	up := bearer(tok)
	up["Content-Type"] = "video/mp4"
	var res struct{ ID string }
	if _, err := call(ctx, "PUT", loc, up, video, &res); err != nil {
		return "", "", err
	}
	return res.ID, "https://youtube.com/shorts/" + res.ID, nil
}

func (y *youtube) Comments(ctx context.Context, tok string, _ Connection, postID string) ([]Comment, error) {
	var r struct {
		Items []struct {
			ID      string
			Snippet struct {
				TopLevelComment struct {
					Snippet struct {
						TextOriginal, AuthorDisplayName string
						AuthorChannelID                 struct{ Value string } `json:"authorChannelId"`
					}
				}
			}
		}
	}
	u := ytAPI + "/commentThreads?part=snippet&maxResults=50&order=time&videoId=" + url.QueryEscape(postID)
	if _, err := call(ctx, "GET", u, bearer(tok), nil, &r); err != nil {
		return nil, err
	}
	var out []Comment
	for _, it := range r.Items {
		s := it.Snippet.TopLevelComment.Snippet
		out = append(out, Comment{ExternalID: it.ID, Author: s.AuthorDisplayName, AuthorID: s.AuthorChannelID.Value, Text: s.TextOriginal})
	}
	return out, nil
}

// Reply answers a top-level comment; commentID is the thread id from Comments.
func (y *youtube) Reply(ctx context.Context, tok string, _ Connection, commentID, text string) error {
	body := map[string]any{"snippet": map[string]any{"parentId": commentID, "textOriginal": text}}
	_, err := call(ctx, "POST", ytAPI+"/comments?part=snippet", bearer(tok), body, nil)
	return err
}

func (y *youtube) Stats(ctx context.Context, tok string, _ Connection, postID string) (Stats, error) {
	var r struct {
		Items []struct {
			Statistics struct {
				Views    int64 `json:"viewCount,string"`
				Likes    int64 `json:"likeCount,string"`
				Comments int64 `json:"commentCount,string"`
			}
		}
	}
	if _, err := call(ctx, "GET", ytAPI+"/videos?part=statistics&id="+url.QueryEscape(postID), bearer(tok), nil, &r); err != nil {
		return Stats{}, err
	}
	if len(r.Items) == 0 {
		return Stats{}, errors.New("youtube: video not found")
	}
	s := r.Items[0].Statistics
	return Stats{Views: s.Views, Likes: s.Likes, Replies: s.Comments}, nil
}
