package listenbrainz

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"
)

// history is a fake user's listens, served like ListenBrainz does: max_ts pages backwards,
// min_ts returns the listens just after it, both newest first.
type history struct {
	mu      sync.Mutex
	listens []map[string]any // any order
	pageMax int
}

func (h *history) add(artist, track, release string, at time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	l := listen(artist, track, release, at)
	l["recording_msid"] = fmt.Sprintf("msid-%d-%s", at.Unix(), track)
	h.listens = append(h.listens, l)
}

func (h *history) handler(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	all := append([]map[string]any(nil), h.listens...)
	h.mu.Unlock()
	ts := func(l map[string]any) int64 { return l["listened_at"].(int64) }
	sort.Slice(all, func(i, j int) bool { return ts(all[i]) > ts(all[j]) })

	q := r.URL.Query()
	count, _ := strconv.Atoi(q.Get("count"))
	count = min(count, h.pageMax)
	var page []map[string]any
	if v := q.Get("min_ts"); v != "" {
		minTs, _ := strconv.ParseInt(v, 10, 64)
		var after []map[string]any
		for _, l := range all {
			if ts(l) > minTs {
				after = append(after, l)
			}
		}
		if len(after) > count {
			after = after[len(after)-count:] // the ones immediately after min_ts
		}
		page = after
	} else {
		maxTs, _ := strconv.ParseInt(q.Get("max_ts"), 10, 64)
		for _, l := range all {
			if (maxTs == 0 || ts(l) < maxTs) && len(page) < count {
				page = append(page, l)
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(listensPayload(page...))
}

func newTestIndex(t *testing.T, c *Client, path string) *Index {
	t.Helper()
	x := NewIndex(c.api, path, c.logger)
	x.now = func() time.Time { return testNow }
	x.sleep = func(ctx context.Context, d time.Duration) error { return nil }
	x.SetUsers(c.config.Users)
	return x
}

// drain runs index jobs until nothing is due.
func drain(t *testing.T, x *Index) {
	t.Helper()
	for i := 0; i < 100; i++ {
		u, backfill := x.next()
		if u == nil {
			return
		}
		var err error
		if backfill {
			err = x.backfillPage(context.Background(), u)
		} else {
			err = x.update(context.Background(), u)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal("index never settled")
}

func countOf(t *testing.T, x *Index, user, entity, artist, name string) int {
	t.Helper()
	list, _, _ := x.Entries(user, entity)
	return list.find(artist, name)
}

func TestIndex_BackfillsWholeHistoryThenUpdates(t *testing.T) {
	h := &history{pageMax: 2} // small pages so paging is exercised
	for i := 0; i < 5; i++ {
		h.add("pz'", fmt.Sprintf("Song %d", i), "Tape", testNow.Add(-time.Duration(400+i)*24*time.Hour))
	}
	h.add("Björk", "Jóga", "Homogenic", testNow.Add(-time.Hour))

	c, _, _ := newTestClient(t, []string{"alice"}, map[string]http.HandlerFunc{
		"/1/user/alice/listens": h.handler,
	})
	x := newTestIndex(t, c, "")
	drain(t, x)

	_, complete, listens := x.Entries("alice", EntityArtists)
	if !complete || listens != 6 {
		t.Fatalf("complete=%v listens=%d, want complete with 6", complete, listens)
	}
	if n := countOf(t, x, "alice", EntityArtists, "pz’", ""); n != 5 {
		t.Errorf("pz' = %d, want 5", n)
	}

	// New listens, one arriving late with a timestamp two days back, and a re-read of the
	// overlap window must not double count.
	h.add("Björk", "Hunter", "Homogenic", testNow.Add(10*time.Minute))
	h.add("Björk", "Bachelorette", "Homogenic", testNow.Add(-48*time.Hour))
	h.pageMax = 1000 // updates treat a short page as the last, like a real 1,000-listen page
	x.now = func() time.Time { return testNow.Add(time.Hour) }
	drain(t, x)

	if n := countOf(t, x, "alice", EntityArtists, "Björk", ""); n != 3 {
		t.Errorf("Björk = %d, want 3", n)
	}
	if n := countOf(t, x, "alice", EntityReleases, "Björk", "Homogenic"); n != 3 {
		t.Errorf("Homogenic = %d, want 3", n)
	}
}

func TestIndex_SaveAndLoadResumes(t *testing.T) {
	h := &history{pageMax: 2}
	for i := 0; i < 4; i++ {
		h.add("Slayer", "Raining Blood", "Reign in Blood", testNow.Add(-time.Duration(i+1)*time.Hour))
	}
	c, _, _ := newTestClient(t, []string{"alice"}, map[string]http.HandlerFunc{
		"/1/user/alice/listens": h.handler,
	})
	path := filepath.Join(t.TempDir(), "index.json.gz")

	x := newTestIndex(t, c, path)
	u, _ := x.next()
	if err := x.backfillPage(context.Background(), u); err != nil { // reads 2 of 4
		t.Fatal(err)
	}
	if err := x.Save(); err != nil {
		t.Fatal(err)
	}

	y := newTestIndex(t, c, path)
	if err := y.Load(); err != nil {
		t.Fatal(err)
	}
	y.SetUsers([]string{"Alice"}) // same user, different case
	if _, complete, listens := y.Entries("alice", EntityRecordings); complete || listens != 2 {
		t.Fatalf("after load: complete=%v listens=%d, want 2 and incomplete", complete, listens)
	}
	drain(t, y)
	if n := countOf(t, y, "alice", EntityRecordings, "Slayer", "Raining Blood"); n != 4 {
		t.Errorf("Raining Blood = %d, want 4 (no double counting after resume)", n)
	}
}

func TestClient_UsesCompleteIndexForAllTime(t *testing.T) {
	h := &history{pageMax: 1000}
	h.add("1100 Himself", "Big Steppa", "Steppa", testNow.Add(-500*24*time.Hour))
	c, fake, _ := newTestClient(t, []string{"alice"}, map[string]http.HandlerFunc{
		"/1/user/alice/listens":       h.handler,
		"/1/stats/user/alice/artists": jsonHandler(artistStats([2]any{"Future", 9})),
	})
	c.index = newTestIndex(t, c, "")
	drain(t, c.index)
	before := len(fake.requestsTo("/1/stats/user/alice/artists"))

	got, err := c.GetArtistScrobbles(context.Background(), "1100 Himself")
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Playcount != 1 {
		t.Errorf("got %v, want alice with 1 from the index", got)
	}
	if after := len(fake.requestsTo("/1/stats/user/alice/artists")); after != before {
		t.Errorf("stats were requested although the index is complete")
	}
}
