package platform

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"time"

	"golang.org/x/oauth2"

	"github.com/alexcolls/the-social-factory/internal/httpx"
	"github.com/alexcolls/the-social-factory/internal/store"
)

// TikTok Content Posting API (direct post). Until TikTok audits the app, posts are private (SELF_ONLY).
// TikTok's OAuth uses client_key instead of client_id, so it doesn't fit x/oauth2.
type tiktok struct{ key, secret string }

const ttAPI = "https://open.tiktokapis.com/v2"

func newTikTok(id, secret string) Platform { return &tiktok{id, secret} }

func (t *tiktok) Name() string { return "tiktok" }

func (t *tiktok) AuthURL(redirect, state, _ string) string {
	return "https://www.tiktok.com/v2/auth/authorize/?" + url.Values{
		"client_key": {t.key}, "response_type": {"code"}, "scope": {"user.info.basic,video.publish,video.list"},
		"redirect_uri": {redirect}, "state": {state},
	}.Encode()
}

type ttToken struct {
	AccessToken      string `json:"access_token"`
	ExpiresIn        int    `json:"expires_in"`
	RefreshToken     string `json:"refresh_token"`
	OpenID           string `json:"open_id"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

func (t *tiktok) token(ctx context.Context, form url.Values) (*oauth2.Token, string, error) {
	form.Set("client_key", t.key)
	form.Set("client_secret", t.secret)
	var r ttToken
	if _, err := httpx.Call(ctx, "POST", ttAPI+"/oauth/token/", nil, form, &r); err != nil {
		return nil, "", err
	}
	if r.Error != "" || r.AccessToken == "" {
		return nil, "", fmt.Errorf("tiktok token: %s %s", r.Error, r.ErrorDescription)
	}
	return &oauth2.Token{AccessToken: r.AccessToken, RefreshToken: r.RefreshToken,
		Expiry: time.Now().Add(time.Duration(r.ExpiresIn) * time.Second)}, r.OpenID, nil
}

func (t *tiktok) Exchange(ctx context.Context, redirect, code, _ string) ([]Linked, error) {
	tok, openID, err := t.token(ctx, url.Values{"code": {code}, "grant_type": {"authorization_code"}, "redirect_uri": {redirect}})
	if err != nil {
		return nil, err
	}
	var r struct {
		Data struct {
			User struct {
				DisplayName string `json:"display_name"`
				Username    string `json:"username"`
			} `json:"user"`
		} `json:"data"`
	}
	if _, err := httpx.Call(ctx, "GET", ttAPI+"/user/info/?fields=open_id,display_name", httpx.Bearer(tok.AccessToken), nil, &r); err != nil {
		return nil, err
	}
	return []Linked{{ExternalID: openID, Handle: r.Data.User.DisplayName, Token: tok}}, nil
}

func (t *tiktok) Refresh(ctx context.Context, tok *oauth2.Token) (*oauth2.Token, error) {
	if time.Until(tok.Expiry) > 5*time.Minute {
		return tok, nil
	}
	nt, _, err := t.token(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok.RefreshToken}})
	return nt, err
}

type ttErr struct {
	Error struct{ Code, Message string } `json:"error"`
}

func (e ttErr) err() error {
	if e.Error.Code != "" && e.Error.Code != "ok" {
		return fmt.Errorf("tiktok: %s: %s", e.Error.Code, e.Error.Message)
	}
	return nil
}

func (t *tiktok) Publish(ctx context.Context, tok string, _ store.Connection, clip store.Clip, v Video) (string, string, error) {
	video := v.Data
	hdr := httpx.Bearer(tok)
	hdr["Content-Type"] = "application/json; charset=UTF-8"

	var info struct {
		ttErr
		Data struct {
			Username            string   `json:"creator_username"`
			PrivacyLevelOptions []string `json:"privacy_level_options"`
		} `json:"data"`
	}
	if _, err := httpx.Call(ctx, "POST", ttAPI+"/post/publish/creator_info/query/", hdr, nil, &info); err != nil {
		return "", "", err
	}
	if err := info.err(); err != nil {
		return "", "", err
	}
	privacy := "SELF_ONLY"
	if slices.Contains(info.Data.PrivacyLevelOptions, "PUBLIC_TO_EVERYONE") {
		privacy = "PUBLIC_TO_EVERYONE"
	}

	// ponytail: one chunk; TikTok caps a single chunk at 64 MB, chunk the upload if clips get that big.
	n := len(video)
	if n > 64<<20 {
		return "", "", errors.New("tiktok: clip over 64 MB needs a chunked upload")
	}
	var init struct {
		ttErr
		Data struct {
			PublishID string `json:"publish_id"`
			UploadURL string `json:"upload_url"`
		} `json:"data"`
	}
	body := map[string]any{
		"post_info": map[string]any{
			"title": clip.Text(2200), "privacy_level": privacy,
			"disable_comment": false, "disable_duet": false, "disable_stitch": false,
			"brand_content_toggle": false, "brand_organic_toggle": false,
			"is_aigc": true, // AI-generated content label
		},
		"source_info": map[string]any{"source": "FILE_UPLOAD", "video_size": n, "chunk_size": n, "total_chunk_count": 1},
	}
	if _, err := httpx.Call(ctx, "POST", ttAPI+"/post/publish/video/init/", hdr, body, &init); err != nil {
		return "", "", err
	}
	if err := init.err(); err != nil {
		return "", "", err
	}
	up := map[string]string{"Content-Type": "video/mp4", "Content-Range": fmt.Sprintf("bytes 0-%d/%d", n-1, n)}
	if _, err := httpx.Call(ctx, "PUT", init.Data.UploadURL, up, video, nil); err != nil {
		return "", "", err
	}

	var postID string
	err := httpx.Poll(ctx, 5*time.Second, 60, func() (bool, error) {
		var s struct {
			ttErr
			Data struct {
				Status     string         `json:"status"`
				FailReason string         `json:"fail_reason"`
				PostIDs    []httpx.FlexID `json:"publicaly_available_post_id"` // sic, TikTok's spelling
			} `json:"data"`
		}
		if _, err := httpx.Call(ctx, "POST", ttAPI+"/post/publish/status/fetch/", hdr, map[string]string{"publish_id": init.Data.PublishID}, &s); err != nil {
			return false, err
		}
		if err := s.err(); err != nil {
			return false, err
		}
		switch s.Data.Status {
		case "PUBLISH_COMPLETE":
			if len(s.Data.PostIDs) > 0 {
				postID = string(s.Data.PostIDs[0])
			}
			return true, nil
		case "FAILED":
			return false, errors.New("tiktok: " + s.Data.FailReason)
		}
		return false, nil
	})
	if err != nil {
		return "", "", err
	}
	if postID == "" { // private posts have no public id
		return init.Data.PublishID, "", nil
	}
	return postID, "https://www.tiktok.com/@" + url.PathEscape(info.Data.Username) + "/video/" + postID, nil
}

func (t *tiktok) Comments(context.Context, string, store.Connection, string) ([]store.Comment, error) {
	return nil, ErrUnsupported
}

func (t *tiktok) Reply(context.Context, string, store.Connection, string, string) error {
	return ErrUnsupported
}

// Stats reads public posts (video.list scope). Private posts only have a publish id, so they have no stats.
func (t *tiktok) Stats(ctx context.Context, tok string, _ store.Connection, postID string) (store.Stats, error) {
	if _, err := strconv.ParseInt(postID, 10, 64); err != nil {
		return store.Stats{}, ErrUnsupported
	}
	var r struct {
		ttErr
		Data struct {
			Videos []struct {
				Views    int64 `json:"view_count"`
				Likes    int64 `json:"like_count"`
				Comments int64 `json:"comment_count"`
			} `json:"videos"`
		} `json:"data"`
	}
	hdr := httpx.Bearer(tok)
	hdr["Content-Type"] = "application/json; charset=UTF-8"
	body := map[string]any{"filters": map[string]any{"video_ids": []string{postID}}}
	if _, err := httpx.Call(ctx, "POST", ttAPI+"/video/query/?fields=id,view_count,like_count,comment_count", hdr, body, &r); err != nil {
		return store.Stats{}, err
	}
	if err := r.err(); err != nil {
		return store.Stats{}, err
	}
	if len(r.Data.Videos) == 0 {
		return store.Stats{}, errors.New("tiktok: video not found")
	}
	v := r.Data.Videos[0]
	return store.Stats{Views: v.Views, Likes: v.Likes, Replies: v.Comments}, nil
}
