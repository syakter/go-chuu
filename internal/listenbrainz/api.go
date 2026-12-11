// Package listenbrainz is a music.Provider backed by the ListenBrainz API
// (https://listenbrainz.readthedocs.io). Artist tags come from MusicBrainz through
// ListenBrainz's metadata endpoints, so no separate MusicBrainz client is needed.
package listenbrainz

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultBaseURL  = "https://api.listenbrainz.org"
	coverArtBaseURL = "https://coverartarchive.org"

	// maxRetries is how many times a rate-limited (429) or temporarily failing (502-504)
	// request is retried before giving up.
	maxRetries = 3

	// MetaBrainz's gateway sometimes answers a burst of requests with an HTML "Verifying your
	// browser" page instead of JSON, with or without a token. It clears after about 4 seconds,
	// so all requests pause for challengeWait and retry, up to maxChallengeRetries times.
	challengeWait       = 5 * time.Second
	maxChallengeRetries = 5

	// serverErrorWait is the pause before retrying a 502/503/504.
	serverErrorWait = time.Second

	// defaultResetWait is used when a 429 arrives without a usable X-RateLimit-Reset-In header.
	defaultResetWait = 2 * time.Second

	// maxResetWait caps how long one request will wait on the rate limiter, so a bad header
	// can't stall a command past the bot's request timeout.
	maxResetWait = 15 * time.Second

	// MaxStatsCount and MaxListensCount are the largest page sizes the API accepts.
	MaxStatsCount   = 1000
	MaxListensCount = 1000
)

// ErrNoData is returned when ListenBrainz answers 204 No Content: the user exists but has no
// statistics for that range yet (stats are computed about once a day).
var ErrNoData = errors.New("listenbrainz: no data for this range yet")

// ErrBlocked is returned when ListenBrainz's gateway keeps answering with its browser check.
var ErrBlocked = errors.New("listenbrainz: requests blocked by the browser check")

// APIError is a non-success HTTP response from ListenBrainz.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("ListenBrainz API error %d: %s", e.Status, e.Message)
}

// IsNotFound reports whether err means the user (or other resource) does not exist.
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound
}

// API is a thin, rate-limit-aware client for the ListenBrainz endpoints the bot uses.
type API struct {
	baseURL string
	token   string
	client  *http.Client
	logger  *slog.Logger

	// sleep waits for d or until ctx ends; replaced in tests so they don't really wait.
	sleep func(ctx context.Context, d time.Duration) error

	mu        sync.Mutex
	notBefore time.Time // no request may start before this; set when the rate limit runs out
}

// NewAPI creates a ListenBrainz API client. token is optional: reads work without one, but a
// user token identifies the bot to ListenBrainz.
func NewAPI(token string, logger *slog.Logger) *API {
	return &API{
		baseURL: defaultBaseURL,
		token:   token,
		client:  &http.Client{Timeout: 30 * time.Second},
		logger:  logger,
		sleep:   sleepCtx,
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// waitTurn blocks until the shared rate-limit window allows another request.
func (a *API) waitTurn(ctx context.Context) error {
	a.mu.Lock()
	wait := time.Until(a.notBefore)
	a.mu.Unlock()
	return a.sleep(ctx, wait)
}

// pauseFor stops all requests from starting for d (never shortening an existing pause).
func (a *API) pauseFor(d time.Duration) {
	if d > maxResetWait {
		d = maxResetWait
	}
	until := time.Now().Add(d)
	a.mu.Lock()
	if until.After(a.notBefore) {
		a.notBefore = until
	}
	a.mu.Unlock()
}

// resetIn reads X-RateLimit-Reset-In (seconds until the window resets).
func resetIn(h http.Header) time.Duration {
	if s, err := strconv.Atoi(h.Get("X-RateLimit-Reset-In")); err == nil && s >= 0 {
		// +1s because the header is rounded down to whole seconds
		return time.Duration(s+1) * time.Second
	}
	return defaultResetWait
}

// get fetches path?query and decodes the JSON body into out.
func (a *API) get(ctx context.Context, path string, query url.Values, out any) error {
	u := a.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}

	challenges := 0
	for attempt := 0; ; attempt++ {
		if err := a.waitTurn(ctx); err != nil {
			return err
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", "go-chuu (https://github.com/syakter/go-chuu)")
		if a.token != "" {
			req.Header.Set("Authorization", "Token "+a.token)
		}

		resp, err := a.client.Do(req)
		if err != nil {
			return err
		}
		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()

		if resp.Header.Get("X-RateLimit-Remaining") == "0" {
			a.pauseFor(resetIn(resp.Header))
		}

		switch {
		case resp.StatusCode == http.StatusTooManyRequests:
			a.pauseFor(resetIn(resp.Header))
			if attempt >= maxRetries {
				return &APIError{Status: resp.StatusCode, Message: "rate limit exceeded"}
			}
			a.logger.Debug("ListenBrainz rate limited, retrying", "path", path, "attempt", attempt+1)
			continue
		case isTemporary(resp.StatusCode):
			if attempt >= maxRetries {
				return &APIError{Status: resp.StatusCode, Message: errorMessage(body)}
			}
			a.logger.Debug("ListenBrainz temporarily unavailable, retrying", "path", path, "status", resp.StatusCode, "attempt", attempt+1)
			if err := a.sleep(ctx, serverErrorWait); err != nil {
				return err
			}
			continue
		case resp.StatusCode == http.StatusNoContent:
			return ErrNoData
		case resp.StatusCode != http.StatusOK:
			return &APIError{Status: resp.StatusCode, Message: errorMessage(body)}
		}

		if readErr != nil {
			return readErr
		}
		if isChallenge(resp.Header, body) {
			challenges++
			if challenges > maxChallengeRetries {
				return ErrBlocked
			}
			a.logger.Debug("ListenBrainz browser check, pausing", "path", path, "attempt", challenges)
			a.pauseFor(challengeWait)
			attempt-- // doesn't use up the rate-limit/server-error retries
			continue
		}
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("listenbrainz: invalid JSON from %s: %w", path, err)
		}
		return nil
	}
}

// isChallenge reports whether a 200 response is the gateway's HTML bot check, not API JSON.
func isChallenge(h http.Header, body []byte) bool {
	if strings.HasPrefix(h.Get("Content-Type"), "text/html") {
		return true
	}
	trimmed := bytes.TrimSpace(body)
	return len(trimmed) > 0 && trimmed[0] == '<'
}

// isTemporary reports whether a status is a gateway/overload error worth retrying.
func isTemporary(status int) bool {
	return status == http.StatusBadGateway || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
}

// errorMessage pulls the "error" field out of a ListenBrainz error body.
func errorMessage(body []byte) string {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil && e.Error != "" {
		return e.Error
	}
	s := strings.TrimSpace(string(body))
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// ArtistCredit is one artist of a (possibly multi-artist) credit.
type ArtistCredit struct {
	ArtistCreditName string `json:"artist_credit_name"`
	ArtistMBID       string `json:"artist_mbid"`
}

// MBIDMapping is ListenBrainz's link from a listen to MusicBrainz entities.
type MBIDMapping struct {
	ArtistMBIDs    []string       `json:"artist_mbids"`
	Artists        []ArtistCredit `json:"artists"`
	RecordingMBID  string         `json:"recording_mbid"`
	ReleaseMBID    string         `json:"release_mbid"`
	CAAReleaseMBID string         `json:"caa_release_mbid"`
	CAAID          int64          `json:"caa_id"`
}

// TrackMetadata is the track part of a listen.
type TrackMetadata struct {
	ArtistName  string       `json:"artist_name"`
	TrackName   string       `json:"track_name"`
	ReleaseName string       `json:"release_name"`
	MBIDMapping *MBIDMapping `json:"mbid_mapping"`
	// AdditionalInfo carries what the submitting client knew; Spotify listens list each
	// credited artist in artist_names.
	AdditionalInfo struct {
		ArtistNames []string `json:"artist_names"`
	} `json:"additional_info"`
}

// Credits returns each credited artist of the listen, so "A, B" counts towards A and B. It
// prefers the MusicBrainz mapping, then the client's artist list, then the credit string.
func (t TrackMetadata) Credits() []ArtistCredit {
	if t.MBIDMapping != nil && len(t.MBIDMapping.Artists) > 0 {
		return t.MBIDMapping.Artists
	}
	if names := t.AdditionalInfo.ArtistNames; len(names) > 0 {
		out := make([]ArtistCredit, 0, len(names))
		for _, n := range names {
			out = append(out, ArtistCredit{ArtistCreditName: n})
		}
		return out
	}
	if t.ArtistName == "" {
		return nil
	}
	return []ArtistCredit{{ArtistCreditName: t.ArtistName, ArtistMBID: t.ArtistMBID()}}
}

// ArtistMBID returns the first mapped artist MBID, or "".
func (t TrackMetadata) ArtistMBID() string {
	if t.MBIDMapping != nil && len(t.MBIDMapping.ArtistMBIDs) > 0 {
		return t.MBIDMapping.ArtistMBIDs[0]
	}
	return ""
}

// CoverURL returns the listen's release cover from the Cover Art Archive, or "" when the
// listen isn't mapped to a release that has cover art.
func (t TrackMetadata) CoverURL() string {
	if t.MBIDMapping == nil {
		return ""
	}
	return CoverURL(t.MBIDMapping.CAAReleaseMBID, t.MBIDMapping.CAAID)
}

// CoverURL builds a 500px Cover Art Archive image URL, or "" when either part is missing.
func CoverURL(caaReleaseMBID string, caaID int64) string {
	if caaReleaseMBID == "" || caaID == 0 {
		return ""
	}
	return fmt.Sprintf("%s/release/%s/%d-500.jpg", coverArtBaseURL, url.PathEscape(caaReleaseMBID), caaID)
}

// Listen is one play.
type Listen struct {
	ListenedAt    int64         `json:"listened_at"`
	RecordingMSID string        `json:"recording_msid"`
	TrackMetadata TrackMetadata `json:"track_metadata"`
}

// ListensPayload is the payload of /1/user/{user}/listens and /playing-now.
type ListensPayload struct {
	Count      int      `json:"count"`
	Listens    []Listen `json:"listens"`
	PlayingNow bool     `json:"playing_now"`
	UserID     string   `json:"user_id"`
}

// Listens returns up to count of a user's listens, newest first, all strictly older than maxTs
// when maxTs > 0.
func (a *API) Listens(ctx context.Context, user string, count int, maxTs int64) (*ListensPayload, error) {
	q := url.Values{"count": {strconv.Itoa(count)}}
	if maxTs > 0 {
		q.Set("max_ts", strconv.FormatInt(maxTs, 10))
	}
	var r struct {
		Payload ListensPayload `json:"payload"`
	}
	if err := a.get(ctx, "/1/user/"+url.PathEscape(user)+"/listens", q, &r); err != nil {
		return nil, err
	}
	return &r.Payload, nil
}

// ListensAfter returns up to count of the user's listens made strictly after minTs: the ones
// immediately following it, sorted newest first. Paging forward means passing the newest
// listened_at of the previous page as minTs.
func (a *API) ListensAfter(ctx context.Context, user string, count int, minTs int64) (*ListensPayload, error) {
	q := url.Values{"count": {strconv.Itoa(count)}, "min_ts": {strconv.FormatInt(minTs, 10)}}
	var r struct {
		Payload ListensPayload `json:"payload"`
	}
	if err := a.get(ctx, "/1/user/"+url.PathEscape(user)+"/listens", q, &r); err != nil {
		return nil, err
	}
	return &r.Payload, nil
}

// PlayingNow returns what the user is playing right now; Listens is empty when nothing is.
func (a *API) PlayingNow(ctx context.Context, user string) (*ListensPayload, error) {
	var r struct {
		Payload ListensPayload `json:"payload"`
	}
	if err := a.get(ctx, "/1/user/"+url.PathEscape(user)+"/playing-now", nil, &r); err != nil {
		return nil, err
	}
	return &r.Payload, nil
}

// StatArtist, StatRelease and StatRecording are rows of the per-user statistics endpoints.
type StatArtist struct {
	ArtistName  string `json:"artist_name"`
	ArtistMBID  string `json:"artist_mbid"`
	ListenCount int    `json:"listen_count"`
}

type StatRelease struct {
	ReleaseName    string         `json:"release_name"`
	ArtistName     string         `json:"artist_name"`
	ReleaseMBID    string         `json:"release_mbid"`
	CAAReleaseMBID string         `json:"caa_release_mbid"`
	CAAID          int64          `json:"caa_id"`
	Artists        []ArtistCredit `json:"artists"`
	ListenCount    int            `json:"listen_count"`
}

type StatRecording struct {
	TrackName     string         `json:"track_name"`
	ArtistName    string         `json:"artist_name"`
	ReleaseName   string         `json:"release_name"`
	RecordingMBID string         `json:"recording_mbid"`
	Artists       []ArtistCredit `json:"artists"`
	ListenCount   int            `json:"listen_count"`
}

// StatsPayload is the payload of /1/stats/user/{user}/{artists|releases|recordings}. Only the
// slice matching the requested entity is filled.
type StatsPayload struct {
	Range      string          `json:"range"`
	FromTs     int64           `json:"from_ts"`
	ToTs       int64           `json:"to_ts"`
	Artists    []StatArtist    `json:"artists"`
	Releases   []StatRelease   `json:"releases"`
	Recordings []StatRecording `json:"recordings"`
}

// Entity names accepted by UserStats.
const (
	EntityArtists    = "artists"
	EntityReleases   = "releases"
	EntityRecordings = "recordings"
)

// UserStats returns a user's top entities for a stats range (this_week, week, month, quarter,
// half_yearly, year, all_time, ...). It returns ErrNoData when stats aren't computed yet.
func (a *API) UserStats(ctx context.Context, user, entity, statsRange string, count int) (*StatsPayload, error) {
	q := url.Values{"range": {statsRange}, "count": {strconv.Itoa(count)}}
	var r struct {
		Payload StatsPayload `json:"payload"`
	}
	if err := a.get(ctx, "/1/stats/user/"+url.PathEscape(user)+"/"+entity, q, &r); err != nil {
		return nil, err
	}
	return &r.Payload, nil
}

// ArtistTag is a MusicBrainz tag on an artist. GenreMBID is set only for tags MusicBrainz
// recognises as genres.
type ArtistTag struct {
	Tag       string `json:"tag"`
	Count     int    `json:"count"`
	GenreMBID string `json:"genre_mbid"`
}

// ArtistMetadata is MusicBrainz data for one artist.
type ArtistMetadata struct {
	ArtistMBID string `json:"artist_mbid"`
	Name       string `json:"name"`
	Tag        struct {
		Artist []ArtistTag `json:"artist"`
	} `json:"tag"`
}

// ArtistMetadata looks up MusicBrainz metadata (with tags) for several artists in one request.
func (a *API) ArtistMetadata(ctx context.Context, mbids []string) ([]ArtistMetadata, error) {
	if len(mbids) == 0 {
		return nil, nil
	}
	q := url.Values{"artist_mbids": {strings.Join(mbids, ",")}, "inc": {"tag"}}
	var r []ArtistMetadata
	if err := a.get(ctx, "/1/metadata/artist/", q, &r); err != nil {
		return nil, err
	}
	return r, nil
}
