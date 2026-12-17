// Package spotify reads what linked users are playing right now from the Spotify Web API, which
// is live, unlike ListenBrainz's "playing now", which waits for its Spotify import.
//
// Users link their account once: !spotify link <user> gives them a sign-in link; after they
// approve, Spotify redirects their browser to a loopback address that doesn't load, and they paste
// that address back with !spotify <address>. The bot exchanges the code for a refresh token and
// keeps it in a file next to the binary.
package spotify

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	scope      = "user-read-currently-playing"
	linkExpiry = 15 * time.Minute
)

// Client links users' Spotify accounts and reads what they're playing.
type Client struct {
	clientID, clientSecret, redirectURI string

	authBase string // https://accounts.spotify.com
	apiBase  string // https://api.spotify.com
	http     *http.Client
	logger   *slog.Logger
	path     string // token file; "" keeps tokens in memory only
	now      func() time.Time

	mu      sync.Mutex
	tokens  map[string]*token  // by lower-case username
	pending map[string]pending // by OAuth state
}

type token struct {
	User         string    `json:"user"`
	RefreshToken string    `json:"refresh_token"`
	accessToken  string    // not saved
	expiry       time.Time // not saved
}

type pending struct {
	user    string
	expires time.Time
}

// New creates a client. path is the file that keeps users' refresh tokens ("" for memory only).
func New(clientID, clientSecret, redirectURI, path string, logger *slog.Logger) *Client {
	return &Client{
		clientID:     clientID,
		clientSecret: clientSecret,
		redirectURI:  redirectURI,
		authBase:     "https://accounts.spotify.com",
		apiBase:      "https://api.spotify.com",
		http:         &http.Client{Timeout: 10 * time.Second},
		logger:       logger,
		path:         path,
		now:          time.Now,
		tokens:       make(map[string]*token),
		pending:      make(map[string]pending),
	}
}

// AuthURL starts linking user's Spotify account and returns the sign-in link to send them.
func (c *Client) AuthURL(user string) (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	state := base64.RawURLEncoding.EncodeToString(b)

	c.mu.Lock()
	now := c.now()
	for s, p := range c.pending {
		if now.After(p.expires) {
			delete(c.pending, s)
		}
	}
	c.pending[state] = pending{user: user, expires: now.Add(linkExpiry)}
	c.mu.Unlock()

	q := url.Values{
		"client_id":     {c.clientID},
		"response_type": {"code"},
		"redirect_uri":  {c.redirectURI},
		"scope":         {scope},
		"state":         {state},
		"show_dialog":   {"true"},
	}
	return c.authBase + "/authorize?" + q.Encode(), nil
}

// ErrBadLink is returned when a pasted address isn't a usable Spotify redirect.
var ErrBadLink = errors.New("spotify: not a valid sign-in redirect")

// CompleteLink finishes linking from the address the user's browser was redirected to, and
// returns the user it was for.
func (c *Client) CompleteLink(ctx context.Context, pasted string) (string, error) {
	// Slack wraps links in <...>, may add a "|label", and escapes & as &amp;.
	pasted = strings.TrimSpace(html.UnescapeString(pasted))
	pasted = strings.TrimSuffix(strings.TrimPrefix(pasted, "<"), ">")
	if i := strings.IndexByte(pasted, '|'); i >= 0 {
		pasted = pasted[:i]
	}
	u, err := url.Parse(pasted)
	if err != nil {
		return "", ErrBadLink
	}
	q := u.Query()
	if e := q.Get("error"); e != "" {
		return "", fmt.Errorf("spotify sign-in was not approved (%s)", e)
	}
	code, state := q.Get("code"), q.Get("state")
	if code == "" || state == "" {
		return "", ErrBadLink
	}

	c.mu.Lock()
	p, ok := c.pending[state]
	delete(c.pending, state)
	c.mu.Unlock()
	if !ok || c.now().After(p.expires) {
		return "", errors.New("that sign-in link has expired or was already used; run !spotify link again")
	}

	tr, err := c.tokenRequest(ctx, url.Values{
		"grant_type":   {"authorization_code"},
		"code":         {code},
		"redirect_uri": {c.redirectURI},
	})
	if err != nil {
		return "", err
	}
	if tr.RefreshToken == "" {
		return "", errors.New("spotify returned no refresh token")
	}

	c.mu.Lock()
	c.tokens[strings.ToLower(p.user)] = &token{
		User:         p.user,
		RefreshToken: tr.RefreshToken,
		accessToken:  tr.AccessToken,
		expiry:       c.now().Add(time.Duration(tr.ExpiresIn) * time.Second),
	}
	c.mu.Unlock()
	return p.user, c.save()
}

// Unlink forgets user's Spotify account. It reports whether one was linked.
func (c *Client) Unlink(user string) (bool, error) {
	c.mu.Lock()
	_, ok := c.tokens[strings.ToLower(user)]
	delete(c.tokens, strings.ToLower(user))
	c.mu.Unlock()
	if !ok {
		return false, nil
	}
	return true, c.save()
}

// Linked returns the users with a linked Spotify account, sorted.
func (c *Client) Linked() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, 0, len(c.tokens))
	for _, t := range c.tokens {
		out = append(out, t.User)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i]) < strings.ToLower(out[j]) })
	return out
}

// NowPlaying asks Spotify what each linked user among users is playing. The result maps the
// username (as given in users) to "Artist - Track" for those playing something; users whose
// lookup failed are left out, and the failures are logged.
func (c *Client) NowPlaying(ctx context.Context, users []string) map[string]string {
	out := make(map[string]string)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, user := range users {
		c.mu.Lock()
		_, linked := c.tokens[strings.ToLower(user)]
		c.mu.Unlock()
		if !linked {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			track, err := c.currentlyPlaying(ctx, user)
			if err != nil {
				c.logger.Warn("Spotify now playing failed", "user", user, "error", err)
				return
			}
			if track != "" {
				mu.Lock()
				out[user] = track
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return out
}

type playing struct {
	IsPlaying bool `json:"is_playing"`
	Item      *struct {
		Type    string `json:"type"`
		Name    string `json:"name"`
		Artists []struct {
			Name string `json:"name"`
		} `json:"artists"`
		Show *struct {
			Name string `json:"name"`
		} `json:"show"`
	} `json:"item"`
}

// currentlyPlaying returns "Artist - Track" for what user is playing, or "" when nothing is
// playing (including paused).
func (c *Client) currentlyPlaying(ctx context.Context, user string) (string, error) {
	access, err := c.accessToken(ctx, user)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.apiBase+"/v1/me/player/currently-playing?additional_types=track,episode", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+access)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	switch {
	case resp.StatusCode == http.StatusNoContent:
		return "", nil
	case resp.StatusCode == http.StatusForbidden:
		return "", fmt.Errorf("spotify refused (403): the user may need adding under User Management in the Spotify app's dashboard")
	case resp.StatusCode != http.StatusOK:
		return "", fmt.Errorf("spotify returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var p playing
	if err := json.Unmarshal(body, &p); err != nil {
		return "", err
	}
	if !p.IsPlaying || p.Item == nil || p.Item.Name == "" {
		return "", nil
	}
	var by string
	if p.Item.Show != nil {
		by = p.Item.Show.Name // podcast episode
	} else {
		names := make([]string, 0, len(p.Item.Artists))
		for _, a := range p.Item.Artists {
			names = append(names, a.Name)
		}
		by = strings.Join(names, ", ")
	}
	if by == "" {
		return p.Item.Name, nil
	}
	return by + " - " + p.Item.Name, nil
}

// accessToken returns a valid access token for user, refreshing it when needed.
func (c *Client) accessToken(ctx context.Context, user string) (string, error) {
	c.mu.Lock()
	t := c.tokens[strings.ToLower(user)]
	if t == nil {
		c.mu.Unlock()
		return "", fmt.Errorf("%s has not linked Spotify", user)
	}
	if t.accessToken != "" && c.now().Before(t.expiry.Add(-time.Minute)) {
		access := t.accessToken
		c.mu.Unlock()
		return access, nil
	}
	refresh := t.RefreshToken
	c.mu.Unlock()

	tr, err := c.tokenRequest(ctx, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refresh},
	})
	if err != nil {
		return "", err
	}

	c.mu.Lock()
	t.accessToken = tr.AccessToken
	t.expiry = c.now().Add(time.Duration(tr.ExpiresIn) * time.Second)
	rotated := tr.RefreshToken != "" && tr.RefreshToken != t.RefreshToken
	if rotated {
		t.RefreshToken = tr.RefreshToken
	}
	c.mu.Unlock()
	if rotated {
		if err := c.save(); err != nil {
			c.logger.Warn("Couldn't save Spotify tokens", "error", err)
		}
	}
	return tr.AccessToken, nil
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Error        string `json:"error"`
	Description  string `json:"error_description"`
}

func (c *Client) tokenRequest(ctx context.Context, form url.Values) (*tokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.authBase+"/api/token", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(c.clientID, c.clientSecret)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var tr tokenResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tr); err != nil {
		return nil, fmt.Errorf("spotify token request: status %d: %w", resp.StatusCode, err)
	}
	if resp.StatusCode != http.StatusOK || tr.AccessToken == "" {
		return nil, fmt.Errorf("spotify token request failed (%d): %s %s", resp.StatusCode, tr.Error, tr.Description)
	}
	return &tr, nil
}

// Load reads saved tokens. A missing file is not an error.
func (c *Client) Load() error {
	if c.path == "" {
		return nil
	}
	data, err := os.ReadFile(c.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var saved []*token
	if err := json.Unmarshal(data, &saved); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range saved {
		if t.User != "" && t.RefreshToken != "" {
			c.tokens[strings.ToLower(t.User)] = t
		}
	}
	return nil
}

// save writes the tokens to disk atomically, readable only by the bot's user.
func (c *Client) save() error {
	if c.path == "" {
		return nil
	}
	c.mu.Lock()
	saved := make([]*token, 0, len(c.tokens))
	for _, t := range c.tokens {
		saved = append(saved, &token{User: t.User, RefreshToken: t.RefreshToken})
	}
	c.mu.Unlock()
	sort.Slice(saved, func(i, j int) bool { return saved[i].User < saved[j].User })
	data, err := json.MarshalIndent(saved, "", "  ")
	if err != nil {
		return err
	}

	tmp, err := os.CreateTemp(filepath.Dir(c.path), ".spotify-tokens-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), c.path)
}
