package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var httpc = &http.Client{Timeout: 5 * time.Minute}

// call sends one API request and decodes a JSON response into out (if non-nil).
// body: nil, url.Values (form), []byte (raw), or anything else (JSON).
// Errors never include the query string, so tokens passed as ?access_token= stay out of logs and the DB.
func call(ctx context.Context, method, u string, hdr map[string]string, body, out any) (http.Header, error) {
	var r io.Reader
	ct := ""
	switch b := body.(type) {
	case nil:
	case url.Values:
		r, ct = strings.NewReader(b.Encode()), "application/x-www-form-urlencoded"
	case []byte:
		r = bytes.NewReader(b)
	default:
		j, err := json.Marshal(b)
		if err != nil {
			return nil, err
		}
		r, ct = bytes.NewReader(j), "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, method, u, r)
	if err != nil {
		return nil, err
	}
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, safeURL(u), unwrapURLErr(err))
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if resp.StatusCode >= 300 {
		return resp.Header, fmt.Errorf("%s %s: %s: %s", method, safeURL(u), resp.Status, trunc(string(data), 500))
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.Header, fmt.Errorf("%s %s: decode: %w", method, safeURL(u), err)
		}
	}
	return resp.Header, nil
}

func safeURL(u string) string { return strings.SplitN(u, "?", 2)[0] }

// unwrapURLErr drops *url.Error's copy of the full URL (with its query string).
func unwrapURLErr(err error) error {
	if ue, ok := err.(*url.Error); ok {
		return ue.Err
	}
	return err
}

func trunc(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func bearer(tok string) map[string]string { return map[string]string{"Authorization": "Bearer " + tok} }

// poll calls f every interval until it reports done, errors, or tries run out.
func poll(ctx context.Context, every time.Duration, tries int, f func() (bool, error)) error {
	for range tries {
		done, err := f()
		if err != nil || done {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(every):
		}
	}
	return fmt.Errorf("still processing after %s", every*time.Duration(tries))
}

// flexID decodes an id that an API may send as either a JSON string or a number.
type flexID string

func (f *flexID) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*f = ""
		return nil
	}
	*f = flexID(strings.Trim(string(b), `"`))
	return nil
}
