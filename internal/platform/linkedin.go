package platform

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"
	"unicode"

	"golang.org/x/oauth2"

	"github.com/alexcolls/the-social-factory/internal/httpx"
	"github.com/alexcolls/the-social-factory/internal/store"
)

// LinkedIn member posts via the Videos and Posts APIs ("Share on LinkedIn" product, w_member_social).
// Reading comments needs the restricted Community Management API, so the inbox skips LinkedIn.
type linkedin struct{ std }

const liAPI = "https://api.linkedin.com/rest"

// liVersion is the monthly API version header; LinkedIn retires versions after about a year, so bump it then.
const liVersion = "202611"

func newLinkedIn(id, secret string) Platform {
	return &linkedin{std{
		name: "linkedin",
		cfg: oauth2.Config{
			ClientID: id, ClientSecret: secret,
			Endpoint: oauth2.Endpoint{AuthURL: "https://www.linkedin.com/oauth/v2/authorization",
				TokenURL: "https://www.linkedin.com/oauth/v2/accessToken", AuthStyle: oauth2.AuthStyleInParams},
			Scopes: []string{"openid", "profile", "w_member_social"},
		},
	}}
}

func (l *linkedin) Exchange(ctx context.Context, redirect, code, verifier string) ([]Linked, error) {
	tok, err := l.exchange(ctx, redirect, code, verifier)
	if err != nil {
		return nil, err
	}
	var me struct{ Sub, Name string }
	if _, err := httpx.Call(ctx, "GET", "https://api.linkedin.com/v2/userinfo", httpx.Bearer(tok.AccessToken), nil, &me); err != nil {
		return nil, err
	}
	return []Linked{{ExternalID: me.Sub, Handle: me.Name, Token: tok}}, nil
}

func liHdr(tok string) map[string]string {
	h := httpx.Bearer(tok)
	h["LinkedIn-Version"] = liVersion
	h["X-Restli-Protocol-Version"] = "2.0.0"
	return h
}

func (l *linkedin) Publish(ctx context.Context, tok string, c store.Connection, clip store.Clip, v Video) (string, string, error) {
	video := v.Data
	owner := "urn:li:person:" + c.ExternalID
	var init struct {
		Value struct {
			Video              string `json:"video"`
			UploadToken        string `json:"uploadToken"`
			UploadInstructions []struct {
				UploadURL string `json:"uploadUrl"`
				FirstByte int    `json:"firstByte"`
				LastByte  int    `json:"lastByte"`
			} `json:"uploadInstructions"`
		} `json:"value"`
	}
	body := map[string]any{"initializeUploadRequest": map[string]any{
		"owner": owner, "fileSizeBytes": len(video), "uploadCaptions": false, "uploadThumbnail": false}}
	if _, err := httpx.Call(ctx, "POST", liAPI+"/videos?action=initializeUpload", liHdr(tok), body, &init); err != nil {
		return "", "", err
	}
	var etags []string
	for _, in := range init.Value.UploadInstructions {
		if in.FirstByte < 0 || in.LastByte >= len(video) || in.FirstByte > in.LastByte {
			return "", "", errors.New("linkedin: bad upload byte range")
		}
		h, err := httpx.Call(ctx, "PUT", in.UploadURL, map[string]string{"Content-Type": "application/octet-stream"},
			video[in.FirstByte:in.LastByte+1], nil)
		if err != nil {
			return "", "", err
		}
		etags = append(etags, h.Get("ETag"))
	}
	fin := map[string]any{"finalizeUploadRequest": map[string]any{
		"video": init.Value.Video, "uploadToken": init.Value.UploadToken, "uploadedPartIds": etags}}
	if _, err := httpx.Call(ctx, "POST", liAPI+"/videos?action=finalizeUpload", liHdr(tok), fin, nil); err != nil {
		return "", "", err
	}
	err := httpx.Poll(ctx, 5*time.Second, 60, func() (bool, error) {
		var v struct{ Status string }
		if _, err := httpx.Call(ctx, "GET", liAPI+"/videos/"+url.PathEscape(init.Value.Video), liHdr(tok), nil, &v); err != nil {
			return false, err
		}
		if v.Status == "PROCESSING_FAILED" {
			return false, errors.New("linkedin: video processing failed")
		}
		return v.Status == "AVAILABLE", nil
	})
	if err != nil {
		return "", "", err
	}
	post := map[string]any{
		"author":     owner,
		"commentary": liText(clip),
		"visibility": "PUBLIC",
		"distribution": map[string]any{
			"feedDistribution": "MAIN_FEED", "targetEntities": []any{}, "thirdPartyDistributionChannels": []any{}},
		"content":                   map[string]any{"media": map[string]any{"title": httpx.Trunc(clip.Hook, 200), "id": init.Value.Video}},
		"lifecycleState":            "PUBLISHED",
		"isReshareDisabledByAuthor": false,
	}
	h, err := httpx.Call(ctx, "POST", liAPI+"/posts", liHdr(tok), post, nil)
	if err != nil {
		return "", "", err
	}
	id := h.Get("x-restli-id")
	return id, "https://www.linkedin.com/feed/update/" + id, nil
}

// liText escapes the caption for LinkedIn's "little" text format, where characters like # ( ) @ are markup,
// then appends the hashtags unescaped (reduced to letters and digits) so they stay hashtags.
func liText(c store.Clip) string {
	var b strings.Builder
	for _, r := range httpx.Trunc(c.Caption, 2700) {
		if strings.ContainsRune(`|{}@[]()<>#\*_~`, r) {
			b.WriteRune('\\')
		}
		b.WriteRune(r)
	}
	var tags []string
	for _, t := range strings.Fields(c.Hashtags) {
		t = strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return r
			}
			return -1
		}, t)
		if t != "" {
			tags = append(tags, "#"+t)
		}
	}
	if len(tags) > 0 {
		b.WriteString("\n\n" + strings.Join(tags, " "))
	}
	return b.String()
}

func (l *linkedin) Comments(context.Context, string, store.Connection, string) ([]store.Comment, error) {
	return nil, ErrUnsupported
}

func (l *linkedin) Reply(context.Context, string, store.Connection, string, string) error {
	return ErrUnsupported
}

// Stats: member post analytics need a restricted LinkedIn product.
func (l *linkedin) Stats(context.Context, string, store.Connection, string) (store.Stats, error) {
	return store.Stats{}, ErrUnsupported
}
