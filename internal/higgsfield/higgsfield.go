// Package higgsfield is the queue-based video API (docs.higgsfield.ai): estimate, submit, poll the
// status, then download video.url.
package higgsfield

import (
	"context"
	"errors"
	"strconv"

	"github.com/alexcolls/the-social-factory/internal/httpx"
)

type Client struct{ URL, Key, Secret string }

func (c *Client) hdr() map[string]string {
	return map[string]string{"Authorization": "Key " + c.Key + ":" + c.Secret}
}

// VideoBody is the text-to-video request. Kling 3.0 takes these fields;
// ponytail: other models may name them differently, add a per-model body if one is chosen that does.
func VideoBody(prompt string, seconds int) map[string]any {
	return map[string]any{"prompt": prompt, "aspect_ratio": "9:16", "duration": seconds}
}

// Estimate returns the USD cost of a request before running it.
func (c *Client) Estimate(ctx context.Context, model string, body any) (float64, error) {
	var r struct{ USD string }
	if _, err := httpx.Call(ctx, "POST", c.URL+"/estimate/"+model, c.hdr(), body, &r); err != nil {
		return 0, err
	}
	return strconv.ParseFloat(r.USD, 64)
}

// Submit queues a request and returns its id; idempotencyKey is sent as the Idempotency-Key header.
func (c *Client) Submit(ctx context.Context, model string, body any, idempotencyKey string) (string, error) {
	hdr := c.hdr()
	hdr["Idempotency-Key"] = idempotencyKey
	var r struct {
		RequestID string `json:"request_id"`
	}
	if _, err := httpx.Call(ctx, "POST", c.URL+"/"+model, hdr, body, &r); err != nil {
		return "", err
	}
	if r.RequestID == "" {
		return "", errors.New("higgsfield: no request_id")
	}
	return r.RequestID, nil
}

type RequestStatus struct {
	Status string  `json:"status"` // queued, in_progress, completed, failed, nsfw, canceled
	Error  *string `json:"error"`
	Video  *struct {
		URL string `json:"url"`
	} `json:"video"`
}

func (c *Client) Status(ctx context.Context, id string) (RequestStatus, error) {
	var s RequestStatus
	_, err := httpx.Call(ctx, "GET", c.URL+"/requests/"+id+"/status", c.hdr(), nil, &s)
	return s, err
}
