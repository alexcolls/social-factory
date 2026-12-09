// Package httpx is the HTTP client every outbound API call goes through: a JSON, form or raw body
// in, JSON out, and errors that never carry a URL's query string, which is where some APIs take tokens.
package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

var client = &http.Client{Timeout: 5 * time.Minute}

// Call sends one API request and decodes a JSON response into out (if non-nil).
// body: nil, url.Values (form), []byte (raw), or anything else (JSON).
// Errors never include the query string, so tokens passed as ?access_token= stay out of logs and the DB.
func Call(ctx context.Context, method, u string, hdr map[string]string, body, out any) (http.Header, error) {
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
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, safeURL(u), unwrapURLErr(err))
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if resp.StatusCode >= 300 {
		return resp.Header, &Error{resp.StatusCode, fmt.Sprintf("%s %s: %s: %s", method, safeURL(u), resp.Status, Trunc(string(data), 500))}
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.Header, fmt.Errorf("%s %s: decode: %w", method, safeURL(u), err)
		}
	}
	return resp.Header, nil
}

// Error is an API's non-2xx answer; Status lets callers tell a rejected login (401) from other failures.
type Error struct {
	Status int
	msg    string
}

func (e *Error) Error() string { return e.msg }

// Download saves url to path via a temp file, so a half-written file never shows up at path.
func Download(ctx context.Context, url, path string) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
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

func safeURL(u string) string { return strings.SplitN(u, "?", 2)[0] }

// unwrapURLErr drops *url.Error's copy of the full URL (with its query string).
func unwrapURLErr(err error) error {
	if ue, ok := err.(*url.Error); ok {
		return ue.Err
	}
	return err
}

// Trunc cuts s to n runes, ending in "…" when it had to cut.
func Trunc(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// Bearer is the Authorization header for an OAuth access token.
func Bearer(tok string) map[string]string { return map[string]string{"Authorization": "Bearer " + tok} }

// Poll calls f every interval until it reports done, errors, or tries run out.
func Poll(ctx context.Context, every time.Duration, tries int, f func() (bool, error)) error {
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

// FlexID decodes an id that an API may send as either a JSON string or a number.
type FlexID string

func (f *FlexID) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*f = ""
		return nil
	}
	*f = FlexID(strings.Trim(string(b), `"`))
	return nil
}
