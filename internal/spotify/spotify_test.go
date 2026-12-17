package spotify

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSpotify serves the token and currently-playing endpoints.
type fakeSpotify struct {
	mu        sync.Mutex
	refreshes int
	playing   map[string]string // access token -> JSON body ("" = 204)
}

func (f *fakeSpotify) handler(t *testing.T) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/token", func(w http.ResponseWriter, r *http.Request) {
		if id, secret, ok := r.BasicAuth(); !ok || id != "cid" || secret != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(map[string]string{"error": "invalid_client"})
			return
		}
		r.ParseForm()
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			if r.Form.Get("code") != "good-code" || r.Form.Get("redirect_uri") != "http://127.0.0.1:8888/callback" {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"access_token": "access-1", "refresh_token": "refresh-1", "expires_in": 3600})
		case "refresh_token":
			f.mu.Lock()
			f.refreshes++
			f.mu.Unlock()
			json.NewEncoder(w).Encode(map[string]any{"access_token": "access-2", "refresh_token": "refresh-2", "expires_in": 3600})
		}
	})
	mux.HandleFunc("/v1/me/player/currently-playing", func(w http.ResponseWriter, r *http.Request) {
		body, ok := f.playing[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if body == "" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		io.WriteString(w, body)
	})
	return mux
}

func newTestClient(t *testing.T, f *fakeSpotify, path string) (*Client, *time.Time) {
	t.Helper()
	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	c := New("cid", "secret", "http://127.0.0.1:8888/callback", path, slog.New(slog.NewTextHandler(io.Discard, nil)))
	c.authBase, c.apiBase = srv.URL, srv.URL
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	return c, &now
}

// link runs the sign-in flow for user, pasting the redirect the way Slack delivers it.
func link(t *testing.T, c *Client, user string) {
	t.Helper()
	auth, err := c.AuthURL(user)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(auth)
	if got := u.Query().Get("scope"); got != scope {
		t.Fatalf("scope = %q", got)
	}
	pasted := "<http://127.0.0.1:8888/callback?code=good-code&amp;state=" + u.Query().Get("state") + ">"
	got, err := c.CompleteLink(context.Background(), pasted)
	if err != nil {
		t.Fatal(err)
	}
	if got != user {
		t.Fatalf("linked %q, want %q", got, user)
	}
}

const track = `{"is_playing":true,"item":{"type":"track","name":"TAUBA","artists":[{"name":"Shibu"},{"name":"Guest"}]}}`

func TestLinkThenNowPlaying(t *testing.T) {
	f := &fakeSpotify{playing: map[string]string{"access-1": track, "access-2": track}}
	path := filepath.Join(t.TempDir(), "spotify-tokens.json")
	c, now := newTestClient(t, f, path)
	link(t, c, "odesmut")

	got := c.NowPlaying(context.Background(), []string{"Odesmut", "Homiealmaya"})
	if len(got) != 1 || got["Odesmut"] != "Shibu, Guest - TAUBA" {
		t.Fatalf("got %v", got)
	}
	if f.refreshes != 0 {
		t.Errorf("refreshed %d times with a fresh access token", f.refreshes)
	}

	// After the access token expires it is refreshed, and a rotated refresh token is saved.
	*now = now.Add(2 * time.Hour)
	if got := c.NowPlaying(context.Background(), []string{"odesmut"}); got["odesmut"] == "" {
		t.Fatalf("after refresh got %v", got)
	}
	if f.refreshes != 1 {
		t.Errorf("refreshes = %d, want 1", f.refreshes)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "refresh-2") {
		t.Errorf("saved file doesn't have the rotated token: %s", data)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("token file mode = %v, want 0600", fi.Mode().Perm())
	}

	// A restart loads the saved token.
	d, _ := newTestClient(t, f, path)
	if err := d.Load(); err != nil {
		t.Fatal(err)
	}
	if linked := d.Linked(); len(linked) != 1 || linked[0] != "odesmut" {
		t.Errorf("after load linked = %v", linked)
	}
}

func TestNowPlaying_PausedOrNothingIsEmpty(t *testing.T) {
	for name, body := range map[string]string{
		"nothing": "",
		"paused":  `{"is_playing":false,"item":{"type":"track","name":"TAUBA","artists":[{"name":"Shibu"}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeSpotify{playing: map[string]string{"access-1": body}}
			c, _ := newTestClient(t, f, "")
			link(t, c, "odesmut")
			if got := c.NowPlaying(context.Background(), []string{"odesmut"}); len(got) != 0 {
				t.Errorf("got %v, want nothing", got)
			}
		})
	}
}

func TestNowPlaying_Episode(t *testing.T) {
	f := &fakeSpotify{playing: map[string]string{"access-1": `{"is_playing":true,"item":{"type":"episode","name":"Ep 1","show":{"name":"Pod"}}}`}}
	c, _ := newTestClient(t, f, "")
	link(t, c, "odesmut")
	if got := c.NowPlaying(context.Background(), []string{"odesmut"}); got["odesmut"] != "Pod - Ep 1" {
		t.Errorf("got %v", got)
	}
}

func TestCompleteLink_Rejects(t *testing.T) {
	f := &fakeSpotify{}
	c, now := newTestClient(t, f, "")
	auth, _ := c.AuthURL("odesmut")
	u, _ := url.Parse(auth)
	state := u.Query().Get("state")

	cases := map[string]string{
		"no code":       "http://127.0.0.1:8888/callback?state=" + state,
		"unknown state": "http://127.0.0.1:8888/callback?code=good-code&state=nope",
		"denied":        "http://127.0.0.1:8888/callback?error=access_denied&state=" + state,
	}
	for name, pasted := range cases {
		if _, err := c.CompleteLink(context.Background(), pasted); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}

	*now = now.Add(20 * time.Minute)
	if _, err := c.CompleteLink(context.Background(), "http://127.0.0.1:8888/callback?code=good-code&state="+state); err == nil {
		t.Error("expired link: want an error")
	}
	if len(c.Linked()) != 0 {
		t.Errorf("linked %v after failures", c.Linked())
	}
}

func TestUnlink(t *testing.T) {
	f := &fakeSpotify{playing: map[string]string{"access-1": track}}
	c, _ := newTestClient(t, f, "")
	link(t, c, "odesmut")
	if ok, _ := c.Unlink("ODESMUT"); !ok {
		t.Fatal("unlink reported nothing linked")
	}
	if got := c.NowPlaying(context.Background(), []string{"odesmut"}); len(got) != 0 {
		t.Errorf("after unlink got %v", got)
	}
}
