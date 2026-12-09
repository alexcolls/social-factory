package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
)

// Higgsfield is the queue-based video API (docs.higgsfield.ai): submit, poll status, download video.url.
type Higgsfield struct{ URL, Key, Secret string }

func (h *Higgsfield) hdr() map[string]string {
	return map[string]string{"Authorization": "Key " + h.Key + ":" + h.Secret}
}

// videoBody is the text-to-video request. Kling 3.0 takes these fields;
// ponytail: other models may name them differently, add a per-model body if one is chosen that does.
func videoBody(prompt string, seconds int) map[string]any {
	return map[string]any{"prompt": prompt, "aspect_ratio": "9:16", "duration": seconds}
}

// Estimate returns the USD cost of a request before running it.
func (h *Higgsfield) Estimate(ctx context.Context, model string, body any) (float64, error) {
	var r struct{ USD string }
	if _, err := call(ctx, "POST", h.URL+"/estimate/"+model, h.hdr(), body, &r); err != nil {
		return 0, err
	}
	return strconv.ParseFloat(r.USD, 64)
}

func (h *Higgsfield) Submit(ctx context.Context, model string, body any, idempotencyKey string) (string, error) {
	hdr := h.hdr()
	hdr["Idempotency-Key"] = idempotencyKey
	var r struct {
		RequestID string `json:"request_id"`
	}
	if _, err := call(ctx, "POST", h.URL+"/"+model, hdr, body, &r); err != nil {
		return "", err
	}
	if r.RequestID == "" {
		return "", errors.New("higgsfield: no request_id")
	}
	return r.RequestID, nil
}

type hfStatus struct {
	Status string  `json:"status"` // queued, in_progress, completed, failed, nsfw, canceled
	Error  *string `json:"error"`
	Video  *struct {
		URL string `json:"url"`
	} `json:"video"`
}

func (h *Higgsfield) Status(ctx context.Context, id string) (hfStatus, error) {
	var s hfStatus
	_, err := call(ctx, "GET", h.URL+"/requests/"+id+"/status", h.hdr(), nil, &s)
	return s, err
}

// Download saves url to path via a temp file, so a half-written clip never shows up in the queue.
func download(ctx context.Context, url, path string) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return unwrapURLErr(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("download: %s", resp.Status)
	}
	tmp := path + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
