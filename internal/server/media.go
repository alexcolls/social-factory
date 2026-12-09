package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// mediaURL is an expiring public link to a clip, for APIs (Instagram) that download the video themselves.
func (a *App) mediaURL(clipID int64, exp time.Time) string {
	return fmt.Sprintf("%s/media/%d-%d-%s.mp4", a.cfg.BaseURL, clipID, exp.Unix(), a.mediaSig(clipID, exp.Unix()))
}

func (a *App) mediaSig(clipID, exp int64) string {
	k := sha256.Sum256(append([]byte("media-url:"), a.cfg.Key...)) // separate key from token encryption
	m := hmac.New(sha256.New, k[:])
	fmt.Fprintf(m, "%d.%d", clipID, exp)
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// media serves an approved clip to whoever holds an unexpired, correctly signed link.
func (a *App) media(w http.ResponseWriter, r *http.Request) {
	parts := strings.SplitN(strings.TrimSuffix(r.PathValue("file"), ".mp4"), "-", 3)
	if len(parts) != 3 {
		http.NotFound(w, r)
		return
	}
	id, err1 := strconv.ParseInt(parts[0], 10, 64)
	exp, err2 := strconv.ParseInt(parts[1], 10, 64)
	if err1 != nil || err2 != nil || time.Now().Unix() > exp ||
		!hmac.Equal([]byte(parts[2]), []byte(a.mediaSig(id, exp))) {
		http.NotFound(w, r)
		return
	}
	var path string
	if a.db.QueryRow(`SELECT video_path FROM clips WHERE id=? AND status='approved'`, id).Scan(&path) != nil || path == "" {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, path)
}
