package listenbrainz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/syakter/go-chuu/internal/cache"
	"github.com/syakter/go-chuu/internal/config"
	apperrors "github.com/syakter/go-chuu/internal/errors"
	"github.com/syakter/go-chuu/internal/music"
	"github.com/syakter/go-chuu/internal/types"
)

const (
	// statsTTL caches per-user statistics. ListenBrainz recomputes them about once a day, so
	// refetching more often only costs rate limit.
	statsTTL = time.Hour

	// recentTTL caches !rp results, matching the Last.fm client.
	recentTTL = 2 * time.Minute

	// maxListenPages bounds how many 1,000-listen pages a rolling period may read per user.
	maxListenPages = 10

	// historyPages is how many 1,000-listen pages stand in for all-time statistics until
	// ListenBrainz computes them. Fan lookups read this for every user in one request, so it is
	// kept small enough to finish within the request timeout.
	historyPages = 5

	// Per-user list sizes used by the group commands, matching the Last.fm client.
	groupTopItems = 50
	recArtists    = 100
	recRecheck    = 20
	recResults    = 7
	gemCandidates = 15
	gemResults    = 5
	recapArtists  = 8
	genreArtists  = 20
)

var _ music.Provider = (*Client)(nil)

// Client implements music.Provider on top of ListenBrainz.
type Client struct {
	api       *API
	cache     cache.Cache
	config    *config.Config
	logger    *slog.Logger
	semaphore chan struct{}
	now       func() time.Time
	index     *Index // nil until StartIndex; holds full listen histories
}

// NewClient creates a ListenBrainz-backed provider for the configured users.
func NewClient(cfg *config.Config, c cache.Cache, logger *slog.Logger) *Client {
	return &Client{
		api:       NewAPI(cfg.ListenBrainzToken, logger),
		cache:     c,
		config:    cfg,
		logger:    logger,
		semaphore: make(chan struct{}, cfg.MaxConcurrentRequests),
		now:       time.Now,
	}
}

// entry is one ranked artist, album or track with a user's listen count.
type entry struct {
	Artist string `json:"a"`
	Name   string `json:"n,omitempty"` // album or track title; empty for artists
	MBID   string `json:"m,omitempty"` // artist MBID, for artist entries
	Cover  string `json:"i,omitempty"` // cover image URL, for release entries
	// Credits lists each artist of a multi-artist credit ("A, B"), for album/track entries, so
	// lookups by one of them still match.
	Credits []string `json:"cr,omitempty"`
	Count   int      `json:"c"`
}

// byArtist reports whether the entry is credited to the (normalized) artist.
func (e entry) byArtist(artist string) bool {
	if normalize(e.Artist) == artist {
		return true
	}
	for _, c := range e.Credits {
		if normalize(c) == artist {
			return true
		}
	}
	return false
}

// label formats an entry the way the bot prints it: "Artist" or "Artist - Title".
func (e entry) label() string {
	if e.Name == "" {
		return e.Artist
	}
	return e.Artist + " - " + e.Name
}

type entryList []entry

func (l entryList) MarshalJSON() ([]byte, error) { return json.Marshal([]entry(l)) }

func (l entryList) labels(limit int) []string {
	out := make([]string, 0, min(len(l), limit))
	for i, e := range l {
		if limit > 0 && i >= limit {
			break
		}
		out = append(out, e.label())
	}
	return out
}

// find returns the listen count for artist (and title, for albums/tracks), or 0. Albums and
// tracks the artist is co-credited on count too.
func (l entryList) find(artist, name string) int {
	a, n := normalize(artist), normalize(name)
	total := 0
	for _, e := range l {
		if normalize(e.Name) == n && e.byArtist(a) {
			total += e.Count
		}
	}
	return total
}

func creditNames(credits []ArtistCredit) []string {
	if len(credits) < 2 {
		return nil // a single artist is already in entry.Artist
	}
	out := make([]string, 0, len(credits))
	for _, c := range credits {
		out = append(out, c.ArtistCreditName)
	}
	return out
}

// listenRec is the part of a listen the aggregations need; it is what gets cached.
type listenRec struct {
	Artist     string         `json:"a"`
	Track      string         `json:"t"`
	Release    string         `json:"r,omitempty"`
	ArtistMBID string         `json:"m,omitempty"`
	Cover      string         `json:"i,omitempty"`
	Credits    []ArtistCredit `json:"cr,omitempty"`
}

// newListenRec keeps the parts of a listen that the aggregations need.
func newListenRec(l Listen) listenRec {
	md := l.TrackMetadata
	return listenRec{
		Artist:     md.ArtistName,
		Track:      md.TrackName,
		Release:    md.ReleaseName,
		ArtistMBID: md.ArtistMBID(),
		Cover:      md.CoverURL(),
		Credits:    md.Credits(),
	}
}

type listenRecs []listenRec

func (l listenRecs) MarshalJSON() ([]byte, error) { return json.Marshal([]listenRec(l)) }

// smartQuotes maps the curly quotes that phones and Slack substitute while typing ("pz’") to
// the straight ones music metadata usually uses ("pz'").
var smartQuotes = strings.NewReplacer("\u2019", "'", "\u2018", "'", "\u201C", `"`, "\u201D", `"`)

// normalize makes names comparable: Slack sends "&" as "&amp;" and may curl quotes, and users
// don't match case.
func normalize(s string) string {
	return strings.ToLower(strings.TrimSpace(smartQuotes.Replace(html.UnescapeString(s))))
}

// blockedMessage is what the user sees when ListenBrainz's browser check won't clear, instead
// of a list where every blocked user shows 0.
const blockedMessage = "ListenBrainz is temporarily blocking my requests, so I can't get the scrobbles right now. Please try again in a minute."

// userError turns an API failure for one user into the bot's error types.
func userError(action, user string, err error) error {
	switch {
	case errors.Is(err, ErrBlocked):
		return apperrors.NewBlockedError(blockedMessage, err)
	case IsNotFound(err):
		return apperrors.NewNotFoundError(fmt.Sprintf("ListenBrainz user %s not found", user))
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return apperrors.NewTimeoutError("request cancelled", err)
	default:
		return apperrors.NewAPIError(fmt.Sprintf("failed to %s for %s", action, user), err)
	}
}

// eachUser runs fn for every configured user except skip, with at most MaxConcurrentRequests in
// flight. A failing user is logged and left out, matching the Last.fm client's resilience; it
// only returns an error when the context ends or ListenBrainz blocked a user's requests.
func (c *Client) eachUser(ctx context.Context, skip, op string, fn func(user string) error) error {
	var wg sync.WaitGroup
	var mu sync.Mutex
	failed, total := 0, 0
	blocked := false

	for _, user := range c.config.Users {
		if skip != "" && strings.EqualFold(user, skip) {
			continue
		}
		total++
		wg.Add(1)
		go func(user string) {
			defer wg.Done()
			select {
			case c.semaphore <- struct{}{}:
				defer func() { <-c.semaphore }()
			case <-ctx.Done():
				return
			}
			if err := fn(user); err != nil {
				c.logger.Warn("ListenBrainz request failed", "op", op, "user", user, "error", err)
				mu.Lock()
				failed++
				if errors.Is(err, ErrBlocked) {
					blocked = true
				}
				mu.Unlock()
			}
		}(user)
	}
	wg.Wait()

	if ctx.Err() != nil {
		return apperrors.NewTimeoutError("request cancelled", ctx.Err())
	}
	// Leaving blocked users out would make the results wrong (everyone at 0), so say so instead.
	if blocked {
		return apperrors.NewBlockedError(blockedMessage, ErrBlocked)
	}
	if total > 0 && failed == total {
		c.logger.Warn("All users failed", "op", op, "errors", failed)
	}
	return nil
}

// listensSince returns a user's listens from the last window, newest first. It pages back
// through the listens API until it passes the window start (or maxListenPages).
func (c *Client) listensSince(ctx context.Context, user string, window time.Duration) (listenRecs, error) {
	return c.listensWithin(ctx, user, window, maxListenPages, c.config.CacheTTL)
}

// listensWithin is listensSince with a page limit and cache TTL; window 0 means no start limit.
func (c *Client) listensWithin(ctx context.Context, user string, window time.Duration, pages int, ttl time.Duration) (listenRecs, error) {
	period := window.String()
	if window == 0 {
		period = "history"
	}
	key := types.CacheKey{Type: "lb_listens", User: user, Period: period}
	return cache.GetOrSet(c.cache, key, ttl, func() (listenRecs, error) {
		var since int64
		if window > 0 {
			since = c.now().Add(-window).Unix()
		}
		var out listenRecs
		var maxTs int64

		for page := 0; page < pages; page++ {
			p, err := c.api.Listens(ctx, user, MaxListensCount, maxTs)
			if errors.Is(err, ErrNoData) {
				return out, nil
			}
			if err != nil {
				return nil, err
			}
			for _, l := range p.Listens {
				if l.ListenedAt < since {
					return out, nil
				}
				out = append(out, newListenRec(l))
			}
			if len(p.Listens) < MaxListensCount {
				return out, nil
			}
			maxTs = p.Listens[len(p.Listens)-1].ListenedAt
		}

		if window > 0 {
			c.logger.Warn("Listen history truncated", "user", user, "window", window, "listens", len(out))
		}
		return out, nil
	})
}

// aggregate counts listens per artist, release or recording, most-played first.
func aggregate(listens listenRecs, entity string) entryList {
	t := newTally(nil)
	for _, l := range listens {
		t.addListen(l, entity)
	}
	sortEntries(t.list)
	return t.list
}

// tally counts listens per artist, release or recording as they are added.
type tally struct {
	index map[string]int // entry key -> position in list
	list  entryList
}

// newTally starts a tally, optionally from previously counted entries.
func newTally(list entryList) *tally {
	t := &tally{index: make(map[string]int, len(list)), list: list}
	for i, e := range list {
		t.index[e.key()] = i
	}
	return t
}

func (e entry) key() string { return normalize(e.Artist) + "\x00" + normalize(e.Name) }

func (t *tally) add(e entry) {
	if i, ok := t.index[e.key()]; ok {
		t.list[i].Count++
		if t.list[i].MBID == "" {
			t.list[i].MBID = e.MBID
		}
		if t.list[i].Cover == "" {
			t.list[i].Cover = e.Cover
		}
		return
	}
	e.Count = 1
	t.index[e.key()] = len(t.list)
	t.list = append(t.list, e)
}

// addListen counts one listen towards the entity's entries.
func (t *tally) addListen(l listenRec, entity string) {
	if entity == EntityArtists {
		// Only the main (first-credited) artist gets the listen, as on Last.fm, so features
		// ("Big Bank (feat. T.I.)") don't count towards the featured artist.
		main := ArtistCredit{ArtistCreditName: l.Artist, ArtistMBID: l.ArtistMBID}
		if len(l.Credits) > 0 && l.Credits[0].ArtistCreditName != "" {
			main = l.Credits[0]
		}
		if main.ArtistCreditName != "" {
			t.add(entry{Artist: main.ArtistCreditName, MBID: main.ArtistMBID})
		}
		return
	}

	e := entry{Artist: l.Artist, Credits: creditNames(l.Credits)}
	switch entity {
	case EntityReleases:
		if l.Release == "" {
			return
		}
		e.Name = l.Release
		e.Cover = l.Cover
	case EntityRecordings:
		e.Name = l.Track
	}
	if e.Artist == "" {
		return
	}
	t.add(e)
}

// sorted returns a most-played-first copy of the entries.
func (t *tally) sorted() entryList {
	out := make(entryList, len(t.list))
	copy(out, t.list)
	sortEntries(out)
	return out
}

func sortEntries(l entryList) {
	sort.SliceStable(l, func(i, j int) bool {
		if l[i].Count != l[j].Count {
			return l[i].Count > l[j].Count
		}
		return normalize(l[i].label()) < normalize(l[j].label())
	})
}

// topEntries returns a user's most-played artists, releases or recordings for a period.
// limit <= 0 means everything available (up to MaxStatsCount for calendar periods).
func (c *Client) topEntries(ctx context.Context, user, entity, periodStr string, limit int) (entryList, error) {
	p := parsePeriod(periodStr)

	// The local index is exact and up to date, so it beats ListenBrainz's all-time statistics.
	if p.statsRange == "all_time" && c.index != nil {
		if list, complete, _ := c.index.Entries(user, entity); complete {
			if limit > 0 && len(list) > limit {
				list = list[:limit]
			}
			return list, nil
		}
	}

	var list entryList
	if p.rolling > 0 {
		listens, err := c.listensSince(ctx, user, p.rolling)
		if err != nil {
			return nil, err
		}
		list = aggregate(listens, entity)
	} else {
		// Always fetch the maximum so every limit (and the fan lookups) share one cache entry.
		key := types.CacheKey{Type: "lb_stats_" + entity, User: user, Period: p.statsRange}
		var err error
		list, err = cache.GetOrSet(c.cache, key, statsTTL, func() (entryList, error) {
			payload, err := c.api.UserStats(ctx, user, entity, p.statsRange, MaxStatsCount)
			if errors.Is(err, ErrNoData) {
				return entryList{}, nil
			}
			if err != nil {
				return nil, err
			}
			return statsEntries(payload, entity), nil
		})
		if err != nil {
			return nil, err
		}
	}

	if limit > 0 && len(list) > limit {
		list = list[:limit]
	}
	return list, nil
}

func statsEntries(p *StatsPayload, entity string) entryList {
	var out entryList
	switch entity {
	case EntityArtists:
		for _, a := range p.Artists {
			out = append(out, entry{Artist: a.ArtistName, MBID: a.ArtistMBID, Count: a.ListenCount})
		}
	case EntityReleases:
		for _, r := range p.Releases {
			out = append(out, entry{
				Artist:  r.ArtistName,
				Name:    r.ReleaseName,
				Cover:   CoverURL(r.CAAReleaseMBID, r.CAAID),
				Credits: creditNames(r.Artists),
				Count:   r.ListenCount,
			})
		}
	case EntityRecordings:
		for _, r := range p.Recordings {
			out = append(out, entry{
				Artist:  r.ArtistName,
				Name:    r.TrackName,
				Credits: creditNames(r.Artists),
				Count:   r.ListenCount,
			})
		}
	}
	return out
}

// allTime returns a user's all-time top artists/releases/recordings (up to MaxStatsCount).
// Fan lookups search these, so a play outside someone's top 1,000 counts as zero.
//
// Users whose full history the index has read get exact counts from it (see topEntries). New
// accounts have no statistics until ListenBrainz computes them, which can take days; until then
// this counts the user's most recent listens instead (from the index, or up to historyPages
// pages fetched now).
func (c *Client) allTime(ctx context.Context, user, entity string) (entryList, error) {
	list, err := c.topEntries(ctx, user, entity, "overall", 0)
	if err != nil || len(list) > 0 {
		return list, err
	}
	// While the index is still reading a user's history, it already holds at least as many of
	// their latest listens as a fresh fetch would.
	if c.index != nil {
		if list, _, listens := c.index.Entries(user, entity); listens >= historyPages*MaxListensCount {
			return list, nil
		}
	}
	listens, err := c.listenHistory(ctx, user)
	if err != nil {
		return nil, err
	}
	return aggregate(listens, entity), nil
}

// listenHistory returns a user's most recent listens, as many as historyPages pages hold.
// It is the stand-in for all-time statistics, cached as long as those are.
func (c *Client) listenHistory(ctx context.Context, user string) (listenRecs, error) {
	return c.listensWithin(ctx, user, 0, historyPages, statsTTL)
}

// GetNowPlaying returns "Artist - Track" for every user who is playing something.
func (c *Client) GetNowPlaying(ctx context.Context) (map[string]string, error) {
	nowPlaying := make(map[string]string)
	var mu sync.Mutex

	err := c.eachUser(ctx, "", "now playing", func(user string) error {
		p, err := c.api.PlayingNow(ctx, user)
		if err != nil {
			return err
		}
		if len(p.Listens) == 0 {
			return nil
		}
		md := p.Listens[0].TrackMetadata
		mu.Lock()
		nowPlaying[user] = md.ArtistName + " - " + md.TrackName
		mu.Unlock()
		return nil
	})
	if err != nil {
		return nil, err
	}
	return nowPlaying, nil
}

// GetLastPlayed returns every user's most recent listen, most recent first.
func (c *Client) GetLastPlayed(ctx context.Context) ([]types.LastPlayed, error) {
	var out []types.LastPlayed
	var mu sync.Mutex
	err := c.eachUser(ctx, "", "last played", func(user string) error {
		p, err := c.api.Listens(ctx, user, 1, 0)
		if errors.Is(err, ErrNoData) {
			return nil
		}
		if err != nil {
			return err
		}
		if len(p.Listens) == 0 {
			return nil
		}
		l := p.Listens[0]
		mu.Lock()
		out = append(out, types.LastPlayed{
			Username: user,
			Track:    l.TrackMetadata.ArtistName + " - " + l.TrackMetadata.TrackName,
			At:       time.Unix(l.ListenedAt, 0),
		})
		mu.Unlock()
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	return out, nil
}

// GetUserRecentTracks returns a user's last limit listens as "Artist - Track".
func (c *Client) GetUserRecentTracks(ctx context.Context, username string, limit int) ([]string, error) {
	limit = max(1, min(limit, MaxListensCount))
	key := types.CacheKey{Type: "lb_recent", User: username, Limit: limit}

	result, err := cache.GetOrSet(c.cache, key, recentTTL, func() (types.StringSlice, error) {
		p, err := c.api.Listens(ctx, username, limit, 0)
		if errors.Is(err, ErrNoData) {
			return types.StringSlice{}, nil
		}
		if err != nil {
			return nil, err
		}
		tracks := make(types.StringSlice, 0, len(p.Listens))
		for _, l := range p.Listens {
			tracks = append(tracks, l.TrackMetadata.ArtistName+" - "+l.TrackMetadata.TrackName)
		}
		return tracks, nil
	})
	if err != nil {
		return nil, userError("get recent tracks", username, err)
	}
	return []string(result), nil
}

func (c *Client) topLabels(ctx context.Context, username, entity, period string, limit int) ([]string, error) {
	list, err := c.topEntries(ctx, username, entity, period, limit)
	if err != nil {
		return nil, userError("get top "+entity, username, err)
	}
	return list.labels(limit), nil
}

// ChartAlbums returns a user's most-played albums for a period, with Cover Art Archive images
// where ListenBrainz has mapped the album to MusicBrainz. It feeds the !chart grid.
func (c *Client) ChartAlbums(ctx context.Context, username, period string, limit int) ([]types.Album, error) {
	list, err := c.topEntries(ctx, username, EntityReleases, period, limit)
	if err != nil {
		return nil, userError("get top albums", username, err)
	}
	albums := make([]types.Album, 0, len(list))
	for _, e := range list {
		albums = append(albums, types.Album{Name: e.Name, Artist: e.Artist, Image: e.Cover})
	}
	return albums, nil
}

// GetUserTopTracks returns a user's top tracks as "Artist - Track".
func (c *Client) GetUserTopTracks(ctx context.Context, username, period string, limit int) ([]string, error) {
	return c.topLabels(ctx, username, EntityRecordings, period, limit)
}

// GetUserTopAlbums returns a user's top albums as "Artist - Album".
func (c *Client) GetUserTopAlbums(ctx context.Context, username, period string, limit int) ([]string, error) {
	return c.topLabels(ctx, username, EntityReleases, period, limit)
}

// GetUserTopArtists returns a user's top artist names.
func (c *Client) GetUserTopArtists(ctx context.Context, username, period string, limit int) ([]string, error) {
	return c.topLabels(ctx, username, EntityArtists, period, limit)
}

// GetUserTopArtistsWithPlaycounts returns a user's top artists with listen counts.
func (c *Client) GetUserTopArtistsWithPlaycounts(ctx context.Context, username, period string, limit int) ([]types.ArtistPlay, error) {
	list, err := c.topEntries(ctx, username, EntityArtists, period, limit)
	if err != nil {
		return nil, userError("get top artists", username, err)
	}
	plays := make([]types.ArtistPlay, 0, len(list))
	for _, e := range list {
		plays = append(plays, types.ArtistPlay{Name: e.Artist, Playcount: e.Count})
	}
	return plays, nil
}

// GetUserTopGenres weights the MusicBrainz genres of a user's top artists by listen count.
// Only tags MusicBrainz recognises as genres count, which filters out free-form tags.
func (c *Client) GetUserTopGenres(ctx context.Context, username, period string, limit int) ([]types.GenreCount, error) {
	key := types.CacheKey{Type: "lb_genres", User: username, Period: period, Limit: limit}

	result, err := cache.GetOrSet(c.cache, key, c.config.CacheTTL, func() (types.GenreCounts, error) {
		artists, err := c.topEntries(ctx, username, EntityArtists, period, genreArtists)
		if err != nil {
			return nil, err
		}

		plays := make(map[string]int) // artist MBID -> listens
		var mbids []string
		for _, a := range artists {
			if a.MBID == "" {
				continue
			}
			if _, seen := plays[a.MBID]; !seen {
				mbids = append(mbids, a.MBID)
			}
			plays[a.MBID] += a.Count
		}

		meta, err := c.api.ArtistMetadata(ctx, mbids)
		if err != nil {
			return nil, err
		}

		scores := make(map[string]int)
		for _, m := range meta {
			for _, t := range m.Tag.Artist {
				if t.GenreMBID != "" {
					scores[strings.ToLower(t.Tag)] += plays[m.ArtistMBID]
				}
			}
		}

		genres := make(types.GenreCounts, 0, len(scores))
		for name, score := range scores {
			genres = append(genres, types.GenreCount{Name: name, Score: score})
		}
		sort.Slice(genres, func(i, j int) bool {
			if genres[i].Score != genres[j].Score {
				return genres[i].Score > genres[j].Score
			}
			return genres[i].Name < genres[j].Name
		})
		if limit > 0 && len(genres) > limit {
			genres = genres[:limit]
		}
		return genres, nil
	})
	if err != nil {
		return nil, userError("get top genres", username, err)
	}
	return []types.GenreCount(result), nil
}

func (c *Client) byArtist(ctx context.Context, username, entity, artistName string, limit int) ([]string, error) {
	list, err := c.allTime(ctx, username, entity)
	if err != nil {
		return nil, userError("get "+entity+" by "+artistName, username, err)
	}
	want := normalize(artistName)
	var out []string
	for _, e := range list {
		if e.byArtist(want) {
			out = append(out, e.label())
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

// GetUserTopAlbumsByArtist returns a user's most-played albums by one artist (all time).
func (c *Client) GetUserTopAlbumsByArtist(ctx context.Context, username, artistName string, limit int) ([]string, error) {
	return c.byArtist(ctx, username, EntityReleases, artistName, limit)
}

// GetUserTopTracksByArtist returns a user's most-played tracks by one artist (all time).
func (c *Client) GetUserTopTracksByArtist(ctx context.Context, username, artistName string, limit int) ([]string, error) {
	return c.byArtist(ctx, username, EntityRecordings, artistName, limit)
}

// fans returns every user's all-time listen count for one artist, album or track. Users whose
// data can't be fetched are listed with 0, like the Last.fm client.
func (c *Client) fans(ctx context.Context, entity, artist, name string) ([]types.UserCount, error) {
	counts := make(map[string]int, len(c.config.Users))
	var mu sync.Mutex
	for _, u := range c.config.Users {
		counts[u] = 0
	}

	err := c.eachUser(ctx, "", "fans of "+artist, func(user string) error {
		list, err := c.allTime(ctx, user, entity)
		if err != nil {
			return err
		}
		mu.Lock()
		counts[user] = list.find(artist, name)
		mu.Unlock()
		return nil
	})
	if err != nil {
		return nil, err
	}

	out := make([]types.UserCount, 0, len(counts))
	for user, n := range counts {
		out = append(out, types.UserCount{Username: user, Playcount: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Playcount != out[j].Playcount {
			return out[i].Playcount > out[j].Playcount
		}
		return strings.ToLower(out[i].Username) < strings.ToLower(out[j].Username)
	})
	return out, nil
}

// GetArtistScrobbles returns each user's all-time listens of an artist.
func (c *Client) GetArtistScrobbles(ctx context.Context, artistName string) ([]types.UserCount, error) {
	return c.fans(ctx, EntityArtists, artistName, "")
}

// GetAlbumScrobbles returns each user's all-time listens of an album.
func (c *Client) GetAlbumScrobbles(ctx context.Context, artistName, albumName string) ([]types.UserCount, error) {
	return c.fans(ctx, EntityReleases, artistName, albumName)
}

// GetTrackScrobbles returns each user's all-time listens of a track.
func (c *Client) GetTrackScrobbles(ctx context.Context, artistName, trackName string) ([]types.UserCount, error) {
	return c.fans(ctx, EntityRecordings, artistName, trackName)
}

// GetWeeklyLeaderboard ranks users by listens over the last 7 days (rolling, live).
func (c *Client) GetWeeklyLeaderboard(ctx context.Context) ([]types.LeaderboardEntry, error) {
	// Same window as the "7d" period, so the leaderboard and !top 7d share cached listens.
	window := parsePeriod("7d").rolling
	to := c.now()
	from := to.Add(-window)
	counts := make(map[string]int)
	var mu sync.Mutex

	err := c.eachUser(ctx, "", "weekly leaderboard", func(user string) error {
		listens, err := c.listensSince(ctx, user, window)
		if err != nil {
			return err
		}
		mu.Lock()
		counts[user] = len(listens)
		mu.Unlock()
		return nil
	})
	if err != nil {
		return nil, err
	}

	entries := make([]types.LeaderboardEntry, 0, len(counts))
	for user, n := range counts {
		entries = append(entries, types.LeaderboardEntry{Username: user, Scrobbles: n, PeriodFrom: from, PeriodTo: to})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Scrobbles != entries[j].Scrobbles {
			return entries[i].Scrobbles > entries[j].Scrobbles
		}
		return strings.ToLower(entries[i].Username) < strings.ToLower(entries[j].Username)
	})
	for i := range entries {
		entries[i].Rank = i + 1
	}
	return entries, nil
}

// groupTotal is an item's combined listens across users.
type groupTotal struct {
	label string
	plays int
	users int
}

// acrossUsers sums every user's top groupTopItems entries for a period.
func (c *Client) acrossUsers(ctx context.Context, entity, period string, limit int) ([]groupTotal, error) {
	totals := make(map[string]*groupTotal)
	var mu sync.Mutex

	err := c.eachUser(ctx, "", "group top "+entity, func(user string) error {
		list, err := c.topEntries(ctx, user, entity, period, groupTopItems)
		if err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		for _, e := range list {
			key := normalize(e.label())
			if t, ok := totals[key]; ok {
				t.plays += e.Count
				t.users++
			} else {
				totals[key] = &groupTotal{label: e.label(), plays: e.Count, users: 1}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	out := make([]groupTotal, 0, len(totals))
	for _, t := range totals {
		out = append(out, *t)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].plays != out[j].plays {
			return out[i].plays > out[j].plays
		}
		return normalize(out[i].label) < normalize(out[j].label)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// GetTopAlbumsAcrossUsers returns the group's most-played albums for a period.
func (c *Client) GetTopAlbumsAcrossUsers(ctx context.Context, period string, limit int) ([]types.AlbumCount, error) {
	totals, err := c.acrossUsers(ctx, EntityReleases, period, limit)
	if err != nil {
		return nil, err
	}
	out := make([]types.AlbumCount, 0, len(totals))
	for _, t := range totals {
		out = append(out, types.AlbumCount{AlbumName: t.label, Playcount: t.plays, UserCount: t.users})
	}
	return out, nil
}

// GetTopTracksAcrossUsers returns the group's most-played tracks for a period.
func (c *Client) GetTopTracksAcrossUsers(ctx context.Context, period string, limit int) ([]types.TrackCount, error) {
	totals, err := c.acrossUsers(ctx, EntityRecordings, period, limit)
	if err != nil {
		return nil, err
	}
	out := make([]types.TrackCount, 0, len(totals))
	for _, t := range totals {
		out = append(out, types.TrackCount{TrackName: t.label, Playcount: t.plays, UserCount: t.users})
	}
	return out, nil
}
