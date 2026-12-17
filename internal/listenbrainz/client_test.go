package listenbrainz

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/syakter/go-chuu/internal/cache"
	"github.com/syakter/go-chuu/internal/config"
	apperrors "github.com/syakter/go-chuu/internal/errors"
	"github.com/syakter/go-chuu/internal/types"
)

var testNow = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

// fakeLB is a stand-in ListenBrainz server. Routes map a URL path to a handler; requests for
// unknown users get a 404 like the real API.
type fakeLB struct {
	mu       sync.Mutex
	routes   map[string]http.HandlerFunc
	requests []*http.Request
}

func (f *fakeLB) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r)
	h, ok := f.routes[r.URL.Path]
	f.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"code":404,"error":"Cannot find user"}`)
		return
	}
	h(w, r)
}

func (f *fakeLB) requestsTo(path string) []*http.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*http.Request
	for _, r := range f.requests {
		if r.URL.Path == path {
			out = append(out, r)
		}
	}
	return out
}

func jsonHandler(v any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
}

func listen(artist, track, release string, at time.Time) map[string]any {
	return map[string]any{
		"listened_at": at.Unix(),
		"track_metadata": map[string]any{
			"artist_name": artist, "track_name": track, "release_name": release,
		},
	}
}

func listensPayload(listens ...map[string]any) map[string]any {
	if listens == nil {
		listens = []map[string]any{}
	}
	return map[string]any{"payload": map[string]any{"count": len(listens), "listens": listens}}
}

func artistStats(rows ...[2]any) map[string]any {
	artists := []map[string]any{}
	for _, r := range rows {
		artists = append(artists, map[string]any{"artist_name": r[0], "listen_count": r[1]})
	}
	return map[string]any{"payload": map[string]any{"artists": artists}}
}

type sleepLog struct {
	mu    sync.Mutex
	waits []time.Duration
}

func newTestClient(t *testing.T, users []string, routes map[string]http.HandlerFunc) (*Client, *fakeLB, *sleepLog) {
	t.Helper()
	fake := &fakeLB{routes: routes}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)

	cfg := &config.Config{Users: users, MaxConcurrentRequests: 4, CacheTTL: time.Minute}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	c := NewClient(cfg, cache.NewInMemoryCache(100), logger)
	c.api.baseURL = srv.URL
	c.now = func() time.Time { return testNow }

	sleeps := &sleepLog{}
	c.api.sleep = func(ctx context.Context, d time.Duration) error {
		if d > 0 {
			sleeps.mu.Lock()
			sleeps.waits = append(sleeps.waits, d)
			sleeps.mu.Unlock()
		}
		return nil
	}
	return c, fake, sleeps
}

func TestParsePeriod(t *testing.T) {
	tests := []struct {
		in   string
		want period
	}{
		{"24h", period{rolling: 24 * time.Hour}},
		{"7d", period{rolling: 7 * 24 * time.Hour}},
		{"1w", period{rolling: 7 * 24 * time.Hour}},
		{"1m", period{statsRange: "month"}},
		{"3m", period{statsRange: "quarter"}},
		{"6m", period{statsRange: "half_yearly"}},
		{"1y", period{statsRange: "year"}},
		{"overall", period{statsRange: "all_time"}},
		{"", period{statsRange: "all_time"}},
	}
	for _, tt := range tests {
		if got := parsePeriod(tt.in); got != tt.want {
			t.Errorf("parsePeriod(%q) = %+v, want %+v", tt.in, got, tt.want)
		}
	}
}

func TestGetUserRecentTracks(t *testing.T) {
	c, fake, _ := newTestClient(t, []string{"alice"}, map[string]http.HandlerFunc{
		"/1/user/alice/listens": jsonHandler(listensPayload(
			listen("Radiohead", "Creep", "Pablo Honey", testNow.Add(-time.Minute)),
			listen("Björk", "Joga", "Homogenic", testNow.Add(-time.Hour)),
		)),
	})

	got, err := c.GetUserRecentTracks(context.Background(), "alice", 5)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Radiohead - Creep", "Björk - Joga"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if q := fake.requestsTo("/1/user/alice/listens")[0].URL.Query().Get("count"); q != "5" {
		t.Errorf("count = %q, want 5", q)
	}
}

func TestGetUserRecentTracks_UnknownUser(t *testing.T) {
	c, _, _ := newTestClient(t, []string{"ghost"}, map[string]http.HandlerFunc{})

	_, err := c.GetUserRecentTracks(context.Background(), "ghost", 5)
	if !apperrors.IsType(err, apperrors.ErrorTypeNotFound) {
		t.Fatalf("want a not-found error, got %v", err)
	}
}

func TestGetNowPlaying(t *testing.T) {
	c, _, _ := newTestClient(t, []string{"alice", "bob", "ghost"}, map[string]http.HandlerFunc{
		"/1/user/alice/playing-now": jsonHandler(map[string]any{"payload": map[string]any{
			"playing_now": true,
			"listens":     []any{listen("Mastodon", "Blood and Thunder", "", testNow)},
		}}),
		"/1/user/bob/playing-now": jsonHandler(map[string]any{"payload": map[string]any{
			"playing_now": true, "listens": []any{},
		}}),
	})

	got, err := c.GetNowPlaying(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"alice": "Mastodon - Blood and Thunder"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestGetLastPlayed_MostRecentFirst(t *testing.T) {
	c, _, _ := newTestClient(t, []string{"alice", "bob", "carol"}, map[string]http.HandlerFunc{
		"/1/user/alice/listens": jsonHandler(listensPayload(listen("Mastodon", "Oblivion", "", testNow.Add(-2*time.Hour)))),
		"/1/user/bob/listens":   jsonHandler(listensPayload(listen("Björk", "Jóga", "", testNow.Add(-35*time.Minute)))),
		"/1/user/carol/listens": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) },
	})
	got, err := c.GetLastPlayed(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []types.LastPlayed{
		{Username: "bob", Track: "Björk - Jóga", At: time.Unix(testNow.Add(-35*time.Minute).Unix(), 0)},
		{Username: "alice", Track: "Mastodon - Oblivion", At: time.Unix(testNow.Add(-2*time.Hour).Unix(), 0)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestTopAlbums_CalendarPeriodUsesStatsRange(t *testing.T) {
	c, fake, _ := newTestClient(t, []string{"alice"}, map[string]http.HandlerFunc{
		"/1/stats/user/alice/releases": jsonHandler(map[string]any{"payload": map[string]any{
			"releases": []map[string]any{
				{"artist_name": "Westside Gunn", "release_name": "FLYGOD", "listen_count": 40},
				{"artist_name": "Mastodon", "release_name": "Leviathan", "listen_count": 30},
				{"artist_name": "Björk", "release_name": "Homogenic", "listen_count": 20},
			},
		}}),
	})

	got, err := c.GetUserTopAlbums(context.Background(), "alice", "1m", 2)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Westside Gunn - FLYGOD", "Mastodon - Leviathan"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}

	q := fake.requestsTo("/1/stats/user/alice/releases")[0].URL.Query()
	if q.Get("range") != "month" || q.Get("count") != "1000" {
		t.Errorf("query = %v, want range=month count=1000", q)
	}

	// A second call with a different limit is served from the same cache entry.
	if _, err := c.GetUserTopAlbums(context.Background(), "alice", "1m", 3); err != nil {
		t.Fatal(err)
	}
	if n := len(fake.requestsTo("/1/stats/user/alice/releases")); n != 1 {
		t.Errorf("stats requested %d times, want 1", n)
	}
}

func TestTopArtists_NoStatsYetIsEmpty(t *testing.T) {
	c, _, _ := newTestClient(t, []string{"alice"}, map[string]http.HandlerFunc{
		"/1/stats/user/alice/artists": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		},
	})

	got, err := c.GetUserTopArtists(context.Background(), "alice", "1y", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("got %v, want no artists", got)
	}
}

func TestTopTracks_RollingWindowPagesThroughListens(t *testing.T) {
	// Page 1 is a full page inside the window; page 2 straddles the 7-day cutoff.
	page1 := make([]map[string]any, 0, MaxListensCount)
	for i := 0; i < MaxListensCount; i++ {
		page1 = append(page1, listen("Slayer", "Raining Blood", "Reign in Blood", testNow.Add(-time.Duration(i+1)*time.Minute)))
	}
	page2 := []map[string]any{
		listen("Killing Joke", "Eighties", "Night Time", testNow.Add(-6*24*time.Hour)),
		listen("Killing Joke", "Eighties", "Night Time", testNow.Add(-6*24*time.Hour-time.Hour)),
		listen("Prong", "Snap Your Fingers", "", testNow.Add(-8*24*time.Hour)), // outside the window
	}

	var maxTsSeen []string
	c, _, _ := newTestClient(t, []string{"alice"}, map[string]http.HandlerFunc{
		"/1/user/alice/listens": func(w http.ResponseWriter, r *http.Request) {
			maxTs := r.URL.Query().Get("max_ts")
			maxTsSeen = append(maxTsSeen, maxTs)
			if maxTs == "" {
				jsonHandler(listensPayload(page1...))(w, r)
				return
			}
			jsonHandler(listensPayload(page2...))(w, r)
		},
	})

	got, err := c.GetUserTopTracks(context.Background(), "alice", "7d", 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Slayer - Raining Blood", "Killing Joke - Eighties"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	oldestOnPage1 := fmt.Sprint(testNow.Add(-time.Duration(MaxListensCount) * time.Minute).Unix())
	if len(maxTsSeen) != 2 || maxTsSeen[1] != oldestOnPage1 {
		t.Errorf("max_ts sequence = %v, want [\"\" %s]", maxTsSeen, oldestOnPage1)
	}

	albums, err := c.GetUserTopAlbums(context.Background(), "alice", "7d", 10)
	if err != nil {
		t.Fatal(err)
	}
	// Listens without a release name don't count towards albums; cached listens are reused.
	if want := []string{"Slayer - Reign in Blood", "Killing Joke - Night Time"}; !reflect.DeepEqual(albums, want) {
		t.Errorf("albums = %v, want %v", albums, want)
	}
	if len(maxTsSeen) != 2 {
		t.Errorf("listens refetched: %d requests, want 2", len(maxTsSeen))
	}
}

func TestGetArtistScrobbles(t *testing.T) {
	c, _, _ := newTestClient(t, []string{"alice", "bob", "ghost"}, map[string]http.HandlerFunc{
		"/1/stats/user/alice/artists": jsonHandler(artistStats([2]any{"Radiohead", 50}, [2]any{"Björk", 3})),
		"/1/stats/user/bob/artists":   jsonHandler(artistStats([2]any{"Hall & Oates", 7}, [2]any{"Radiohead", 5})),
	})

	got, err := c.GetArtistScrobbles(context.Background(), "radiohead")
	if err != nil {
		t.Fatal(err)
	}
	want := []types.UserCount{{Username: "alice", Playcount: 50}, {Username: "bob", Playcount: 5}, {Username: "ghost", Playcount: 0}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}

	// Slack escapes "&" as "&amp;"
	got, err = c.GetArtistScrobbles(context.Background(), "Hall &amp; Oates")
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Username != "bob" || got[0].Playcount != 7 {
		t.Errorf("Hall & Oates: got %v, want bob with 7", got)
	}
}

func TestRateLimitedRequestIsRetried(t *testing.T) {
	calls := 0
	c, _, sleeps := newTestClient(t, []string{"alice"}, map[string]http.HandlerFunc{
		"/1/user/alice/listens": func(w http.ResponseWriter, r *http.Request) {
			calls++
			if calls == 1 {
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset-In", "3")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			jsonHandler(listensPayload(listen("Radiohead", "Creep", "", testNow)))(w, r)
		},
	})

	got, err := c.GetUserRecentTracks(context.Background(), "alice", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || calls != 2 {
		t.Fatalf("got %v after %d calls, want 1 track after 2 calls", got, calls)
	}
	if len(sleeps.waits) == 0 || sleeps.waits[0] < 3*time.Second {
		t.Errorf("waits = %v, want a wait of at least 3s before retrying", sleeps.waits)
	}
}

func TestTemporaryServerErrorIsRetried(t *testing.T) {
	calls := 0
	c, _, _ := newTestClient(t, []string{"alice"}, map[string]http.HandlerFunc{
		"/1/user/alice/listens": func(w http.ResponseWriter, r *http.Request) {
			calls++
			if calls == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			jsonHandler(listensPayload(listen("Radiohead", "Creep", "", testNow)))(w, r)
		},
	})

	got, err := c.GetUserRecentTracks(context.Background(), "alice", 1)
	if err != nil || len(got) != 1 || calls != 2 {
		t.Fatalf("got %v, err %v after %d calls; want 1 track after 2 calls", got, err, calls)
	}
}

func TestRateLimitGivesUpAfterRetries(t *testing.T) {
	c, _, _ := newTestClient(t, []string{"alice"}, map[string]http.HandlerFunc{
		"/1/user/alice/listens": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
		},
	})

	if _, err := c.GetUserRecentTracks(context.Background(), "alice", 1); err == nil {
		t.Fatal("want an error after repeated 429s")
	}
}

func TestGetUserTopGenres(t *testing.T) {
	c, fake, _ := newTestClient(t, []string{"alice"}, map[string]http.HandlerFunc{
		"/1/stats/user/alice/artists": jsonHandler(map[string]any{"payload": map[string]any{"artists": []map[string]any{
			{"artist_name": "Soundgarden", "artist_mbid": "sg", "listen_count": 10},
			{"artist_name": "Mastodon", "artist_mbid": "ms", "listen_count": 4},
			{"artist_name": "Unmapped", "listen_count": 99},
		}}}),
		"/1/metadata/artist/": jsonHandler([]map[string]any{
			{"artist_mbid": "sg", "tag": map[string]any{"artist": []map[string]any{
				{"tag": "Grunge", "count": 21, "genre_mbid": "g1"},
				{"tag": "heavy metal", "count": 3, "genre_mbid": "g2"},
				{"tag": "seen live", "count": 9}, // not a genre
			}}},
			{"artist_mbid": "ms", "tag": map[string]any{"artist": []map[string]any{
				{"tag": "heavy metal", "count": 6, "genre_mbid": "g2"},
			}}},
		}),
	})

	got, err := c.GetUserTopGenres(context.Background(), "alice", "overall", 5)
	if err != nil {
		t.Fatal(err)
	}
	want := []types.GenreCount{{Name: "heavy metal", Score: 14}, {Name: "grunge", Score: 10}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	mbids := fake.requestsTo("/1/metadata/artist/")[0].URL.Query().Get("artist_mbids")
	if mbids != "sg,ms" {
		t.Errorf("artist_mbids = %q, want \"sg,ms\"", mbids)
	}
}

func TestGetWeeklyLeaderboard(t *testing.T) {
	recent := func(n int) http.HandlerFunc {
		var ls []map[string]any
		for i := 0; i < n; i++ {
			ls = append(ls, listen("A", "T", "", testNow.Add(-time.Duration(i+1)*time.Hour)))
		}
		ls = append(ls, listen("A", "Old", "", testNow.Add(-30*24*time.Hour)))
		return jsonHandler(listensPayload(ls...))
	}
	c, _, _ := newTestClient(t, []string{"alice", "bob"}, map[string]http.HandlerFunc{
		"/1/user/alice/listens": recent(3),
		"/1/user/bob/listens":   recent(5),
	})

	got, err := c.GetWeeklyLeaderboard(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Username != "bob" || got[0].Scrobbles != 5 || got[0].Rank != 1 ||
		got[1].Username != "alice" || got[1].Scrobbles != 3 || got[1].Rank != 2 {
		t.Errorf("got %+v", got)
	}
}

func TestGetUserTopAlbumsByArtist(t *testing.T) {
	c, _, _ := newTestClient(t, []string{"alice"}, map[string]http.HandlerFunc{
		"/1/stats/user/alice/releases": jsonHandler(map[string]any{"payload": map[string]any{
			"releases": []map[string]any{
				{"artist_name": "Mastodon", "release_name": "Leviathan", "listen_count": 30},
				{"artist_name": "Björk", "release_name": "Homogenic", "listen_count": 20},
				{"artist_name": "mastodon", "release_name": "Crack the Skye", "listen_count": 10},
			},
		}}),
	})

	got, err := c.GetUserTopAlbumsByArtist(context.Background(), "alice", "Mastodon", 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Mastodon - Leviathan", "mastodon - Crack the Skye"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestGetAffinity_RejectsDayPeriod(t *testing.T) {
	c, _, _ := newTestClient(t, []string{"alice"}, map[string]http.HandlerFunc{})
	_, err := c.GetAffinity(context.Background(), "alice", "24h")
	if !apperrors.IsType(err, apperrors.ErrorTypeValidation) {
		t.Fatalf("want a validation error, got %v", err)
	}
}

func TestGetAffinity_RanksSimilarUsers(t *testing.T) {
	shared := [][2]any{{"A", 50}, {"B", 40}, {"C", 30}, {"D", 20}, {"E", 10}}
	other := [][2]any{{"V", 50}, {"W", 40}, {"X", 30}, {"Y", 20}, {"Z", 10}}
	c, _, _ := newTestClient(t, []string{"alice", "twin", "stranger"}, map[string]http.HandlerFunc{
		"/1/stats/user/alice/artists":    jsonHandler(artistStats(shared...)),
		"/1/stats/user/twin/artists":     jsonHandler(artistStats(shared...)),
		"/1/stats/user/stranger/artists": jsonHandler(artistStats(other...)),
	})

	got, err := c.GetAffinity(context.Background(), "alice", "overall")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Username != "twin" || got[0].Score < 0.99 || got[1].Score != 0 {
		t.Errorf("got %+v, want twin ~1.0 then stranger 0", got)
	}
}

func TestGetGroupRecommendations(t *testing.T) {
	c, _, _ := newTestClient(t, []string{"alice", "bob", "carol"}, map[string]http.HandlerFunc{
		// alice's all-time list shows she has played Shared a little after all
		"/1/stats/user/alice/artists": jsonHandler(artistStats([2]any{"Mine", 100}, [2]any{"Shared", 2})),
		"/1/stats/user/bob/artists":   jsonHandler(artistStats([2]any{"Shared", 30}, [2]any{"OnlyBob", 99})),
		"/1/stats/user/carol/artists": jsonHandler(artistStats([2]any{"Shared", 20})),
	})

	got, err := c.GetGroupRecommendations(context.Background(), "alice", "overall")
	if err != nil {
		t.Fatal(err)
	}
	// OnlyBob has a single other listener, so it isn't recommended.
	if len(got) != 1 || got[0].Name != "Shared" || got[0].GroupTotal != 50 || got[0].UserPlaycount != 2 {
		t.Errorf("got %+v", got)
	}
}

func TestGetHiddenGem(t *testing.T) {
	c, _, _ := newTestClient(t, []string{"alice", "bob"}, map[string]http.HandlerFunc{
		"/1/stats/user/alice/artists": jsonHandler(artistStats([2]any{"Popular", 80}, [2]any{"Gem", 40})),
		"/1/stats/user/bob/artists":   jsonHandler(artistStats([2]any{"Popular", 500})),
	})

	got, err := c.GetHiddenGem(context.Background(), "alice", "overall")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "Gem" || got[0].OthersCount != 0 || got[1].OthersTotal != 500 {
		t.Errorf("got %+v", got)
	}
}

func TestGetTopAlbumsAcrossUsers(t *testing.T) {
	releases := func(rows ...[3]any) http.HandlerFunc {
		var rs []map[string]any
		for _, r := range rows {
			rs = append(rs, map[string]any{"artist_name": r[0], "release_name": r[1], "listen_count": r[2]})
		}
		return jsonHandler(map[string]any{"payload": map[string]any{"releases": rs}})
	}
	c, _, _ := newTestClient(t, []string{"alice", "bob"}, map[string]http.HandlerFunc{
		"/1/stats/user/alice/releases": releases([3]any{"Mastodon", "Leviathan", 10}, [3]any{"Björk", "Vespertine", 4}),
		"/1/stats/user/bob/releases":   releases([3]any{"mastodon", "leviathan", 5}),
	})

	got, err := c.GetTopAlbumsAcrossUsers(context.Background(), "overall", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Playcount != 15 || got[0].UserCount != 2 || !strings.EqualFold(got[0].AlbumName, "Mastodon - Leviathan") {
		t.Errorf("got %+v", got)
	}
}

func TestChartAlbums_CoversFromStats(t *testing.T) {
	c, _, _ := newTestClient(t, []string{"alice"}, map[string]http.HandlerFunc{
		"/1/stats/user/alice/releases": jsonHandler(map[string]any{"payload": map[string]any{
			"releases": []map[string]any{
				{"artist_name": "Björk", "release_name": "Homogenic", "listen_count": 20,
					"caa_release_mbid": "rel-1", "caa_id": 123},
				{"artist_name": "Mastodon", "release_name": "Leviathan", "listen_count": 10},
			},
		}}),
	})

	got, err := c.ChartAlbums(context.Background(), "alice", "1m", 4)
	if err != nil {
		t.Fatal(err)
	}
	want := []types.Album{
		{Artist: "Björk", Name: "Homogenic", Image: "https://coverartarchive.org/release/rel-1/123-500.jpg"},
		{Artist: "Mastodon", Name: "Leviathan"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestChartAlbums_RollingWindowTakesCoverFromAnyMappedListen(t *testing.T) {
	mapped := listen("Twentythree", "Turn Up", "Turn Up", testNow.Add(-2*time.Hour))
	mapped["track_metadata"].(map[string]any)["mbid_mapping"] = map[string]any{
		"caa_release_mbid": "rel-2", "caa_id": 456,
	}
	c, _, _ := newTestClient(t, []string{"alice"}, map[string]http.HandlerFunc{
		"/1/user/alice/listens": jsonHandler(listensPayload(
			// The newest listen isn't mapped to MusicBrainz yet; an older one of the same album is.
			listen("twentythree", "Turn Up", "Turn Up", testNow.Add(-time.Hour)),
			mapped,
			listen("The Weeknd", "Out of Time", "Dawn FM", testNow.Add(-3*time.Hour)),
		)),
	})

	got, err := c.ChartAlbums(context.Background(), "alice", "24h", 9)
	if err != nil {
		t.Fatal(err)
	}
	want := []types.Album{
		{Artist: "twentythree", Name: "Turn Up", Image: "https://coverartarchive.org/release/rel-2/456-500.jpg"},
		{Artist: "The Weeknd", Name: "Dawn FM"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// credited returns a Spotify-style listen whose credit lists several artists.
func credited(credit string, artists []string, track, release string, at time.Time) map[string]any {
	l := listen(credit, track, release, at)
	l["track_metadata"].(map[string]any)["additional_info"] = map[string]any{"artist_names": artists}
	return l
}

func TestFans_FallBackToListensWithoutStats(t *testing.T) {
	noStats := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }
	c, _, _ := newTestClient(t, []string{"alice", "bob"}, map[string]http.HandlerFunc{
		"/1/stats/user/alice/artists":    noStats,
		"/1/stats/user/alice/recordings": noStats,
		"/1/user/alice/listens": jsonHandler(listensPayload(
			listen("1100 Himself", "Big Steppa", "Steppa", testNow.Add(-time.Hour)),
			listen("1100 Himself", "Big Steppa", "Steppa", testNow.Add(-2*time.Hour)),
			credited("1100 Himself, PayQtheloot", []string{"1100 Himself", "PayQtheloot"}, "Joint", "Joint", testNow.Add(-3*time.Hour)),
			listen("Future", "Mask Off", "FUTURE", testNow.Add(-400*24*time.Hour)), // old listens count too
		)),
		"/1/stats/user/bob/artists": jsonHandler(artistStats([2]any{"Future", 9})),
	})

	got, err := c.GetArtistScrobbles(context.Background(), "1100 himself")
	if err != nil {
		t.Fatal(err)
	}
	want := []types.UserCount{{Username: "alice", Playcount: 3}, {Username: "bob", Playcount: 0}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("artist: got %v, want %v", got, want)
	}

	// Only the main artist's count includes a co-credited listen.
	got, err = c.GetArtistScrobbles(context.Background(), "PayQtheloot")
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Playcount != 0 || got[1].Playcount != 0 {
		t.Errorf("featured artist: got %v, want 0 for everyone", got)
	}

	// A co-credited track is found under either artist.
	got, err = c.GetTrackScrobbles(context.Background(), "PayQtheloot", "Joint")
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Username != "alice" || got[0].Playcount != 1 {
		t.Errorf("track: got %v, want alice with 1", got)
	}

	got, err = c.GetArtistScrobbles(context.Background(), "Future")
	if err != nil {
		t.Fatal(err)
	}
	want = []types.UserCount{{Username: "bob", Playcount: 9}, {Username: "alice", Playcount: 1}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Future: got %v, want %v", got, want)
	}
}

func TestBrowserCheckIsRetried(t *testing.T) {
	calls := 0
	c, _, sleeps := newTestClient(t, []string{"alice"}, map[string]http.HandlerFunc{
		"/1/user/alice/listens": func(w http.ResponseWriter, r *http.Request) {
			calls++
			if calls <= 2 {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				io.WriteString(w, "<!DOCTYPE html><html><head><title>Verifying your browser</title>")
				return
			}
			jsonHandler(listensPayload(listen("Björk", "Jóga", "Homogenic", testNow.Add(-time.Minute))))(w, r)
		},
	})

	got, err := c.GetUserRecentTracks(context.Background(), "alice", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || calls != 3 {
		t.Errorf("got %v after %d calls, want 1 track after 3 calls", got, calls)
	}
	if len(sleeps.waits) != 2 {
		t.Errorf("paused %d times, want 2", len(sleeps.waits))
	}
}

func TestBrowserCheckGivesUp(t *testing.T) {
	c, _, _ := newTestClient(t, []string{"alice"}, map[string]http.HandlerFunc{
		"/1/user/alice/listens": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, "<html>Verifying your browser</html>")
		},
	})
	if _, err := c.GetUserRecentTracks(context.Background(), "alice", 5); err == nil {
		t.Fatal("expected an error when the browser check never clears")
	}
}

func TestFans_BlockedSaysSoInsteadOfZero(t *testing.T) {
	blocked := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<html>Verifying your browser</html>")
	}
	c, _, _ := newTestClient(t, []string{"alice", "bob"}, map[string]http.HandlerFunc{
		"/1/stats/user/alice/artists": jsonHandler(artistStats([2]any{"Radiohead", 50})),
		"/1/stats/user/bob/artists":   blocked,
	})

	_, err := c.GetArtistScrobbles(context.Background(), "Radiohead")
	if err == nil {
		t.Fatal("expected an error when a user's requests are blocked")
	}
	if !apperrors.IsType(err, apperrors.ErrorTypeBlocked) {
		t.Fatalf("got %v, want a blocked error", err)
	}
	if msg := apperrors.GetUserFriendlyMessage(err); !strings.Contains(msg, "blocking") {
		t.Errorf("user message = %q, want it to say ListenBrainz is blocking", msg)
	}
}

func TestFans_CurlyApostropheMatchesStraight(t *testing.T) {
	c, _, _ := newTestClient(t, []string{"alice"}, map[string]http.HandlerFunc{
		"/1/stats/user/alice/artists": jsonHandler(artistStats([2]any{"pz'", 11})),
	})

	got, err := c.GetArtistScrobbles(context.Background(), "pz’")
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Playcount != 11 {
		t.Errorf("got %v, want alice with 11", got)
	}
}
