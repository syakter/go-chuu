package listenbrainz

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Index keeps every configured user's complete listen history, counted per artist, release
// and recording, so all-time lookups are exact even before ListenBrainz has computed a user's
// statistics, and include artists outside their top 1,000.
//
// It reads each history once, oldest pages last, then fetches only new listens. Progress is
// saved to disk, so a restart resumes instead of starting over.
type Index struct {
	api    *API
	logger *slog.Logger
	path   string // gzipped JSON; "" keeps the index in memory only
	now    func() time.Time
	sleep  func(ctx context.Context, d time.Duration) error

	pace        time.Duration // pause between requests, to stay clear of the browser check
	updateEvery time.Duration // how often to fetch new listens for each user
	overlap     time.Duration // how far back each update re-reads, for listens that arrive late
	retryAfter  time.Duration // pause after a failed request
	saveEvery   time.Duration

	mu       sync.Mutex
	users    map[string]*userIndex // by lower-case username
	order    []string              // lower-case usernames in configured order
	dirty    bool
	lastSave time.Time
}

// userIndex is one user's counted history. Exported fields are what gets saved.
type userIndex struct {
	User     string `json:"user"`
	Complete bool   `json:"complete"`  // the whole history has been read
	OldestTs int64  `json:"oldest_ts"` // backfill cursor: listens before this are still unread
	NewestTs int64  `json:"newest_ts"` // newest listen counted
	Listens  int    `json:"listens"`   // listens counted

	// Recent holds the ids of counted listens from the overlap window before NewestTs, so
	// re-reading that window doesn't count them twice.
	Recent map[string]int64 `json:"recent"`

	Artists    entryList `json:"artists"`
	Releases   entryList `json:"releases"`
	Recordings entryList `json:"recordings"`

	tallies map[string]*tally
	sorted  map[string]entryList // cache of tallies[entity].sorted(), dropped on change
	updated time.Time            // last time new listens were fetched (not saved)
}

var indexEntities = []string{EntityArtists, EntityReleases, EntityRecordings}

// NewIndex creates an index that saves to path ("" for memory only).
func NewIndex(api *API, path string, logger *slog.Logger) *Index {
	return &Index{
		api:         api,
		logger:      logger,
		path:        path,
		now:         time.Now,
		sleep:       sleepCtx,
		pace:        3 * time.Second,
		updateEvery: 10 * time.Minute,
		overlap:     4 * 24 * time.Hour,
		retryAfter:  30 * time.Second,
		saveEvery:   time.Minute,
		users:       make(map[string]*userIndex),
	}
}

// StartIndex loads the index saved at path and keeps it up to date in the background until ctx
// ends. All-time lookups use it for users whose history it has finished reading.
func (c *Client) StartIndex(ctx context.Context, path string) {
	idx := NewIndex(c.api, path, c.logger)
	if err := idx.Load(); err != nil {
		c.logger.Warn("Couldn't load the listen index; rebuilding it", "path", path, "error", err)
	}
	idx.SetUsers(c.config.Users)
	c.index = idx
	go idx.Run(ctx)
}

// Entries returns the user's counted entries for an entity, most-played first, whether the
// whole history has been read, and how many listens are counted so far.
func (x *Index) Entries(user, entity string) (list entryList, complete bool, listens int) {
	x.mu.Lock()
	defer x.mu.Unlock()
	u := x.users[strings.ToLower(user)]
	if u == nil {
		return nil, false, 0
	}
	list, ok := u.sorted[entity]
	if !ok {
		list = u.tallies[entity].sorted()
		u.sorted[entity] = list
	}
	// Callers may slice the result, but must not modify it.
	return list, u.Complete, u.Listens
}

// SetUsers makes the index track exactly these users, dropping others.
func (x *Index) SetUsers(users []string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	keep := make(map[string]*userIndex, len(users))
	x.order = x.order[:0]
	for _, name := range users {
		k := strings.ToLower(name)
		if _, dup := keep[k]; dup {
			continue
		}
		u := x.users[k]
		if u == nil {
			u = &userIndex{User: name}
			u.init()
		}
		keep[k] = u
		x.order = append(x.order, k)
	}
	if len(keep) != len(x.users) {
		x.dirty = true
	}
	x.users = keep
}

func (u *userIndex) init() {
	if u.Recent == nil {
		u.Recent = make(map[string]int64)
	}
	u.tallies = map[string]*tally{
		EntityArtists:    newTally(u.Artists),
		EntityReleases:   newTally(u.Releases),
		EntityRecordings: newTally(u.Recordings),
	}
	u.sorted = make(map[string]entryList)
}

// listenID identifies a listen for de-duplication across overlapping reads.
func listenID(l Listen) string {
	if l.RecordingMSID != "" {
		return fmt.Sprintf("%d/%s", l.ListenedAt, l.RecordingMSID)
	}
	md := l.TrackMetadata
	return fmt.Sprintf("%d/%s/%s", l.ListenedAt, md.ArtistName, md.TrackName)
}

// count adds a listen unless it was already counted. It holds x.mu.
func (x *Index) count(u *userIndex, l Listen) {
	windowStart := u.NewestTs - int64(x.overlap/time.Second)
	if l.ListenedAt >= windowStart {
		id := listenID(l)
		if _, seen := u.Recent[id]; seen {
			return
		}
		u.Recent[id] = l.ListenedAt
	}
	rec := newListenRec(l)
	for _, entity := range indexEntities {
		u.tallies[entity].addListen(rec, entity)
	}
	u.Listens++
	if l.ListenedAt > u.NewestTs {
		u.NewestTs = l.ListenedAt
	}
	clear(u.sorted)
	x.dirty = true
}

// pruneRecent forgets ids that have left the overlap window. It holds x.mu.
func (x *Index) pruneRecent(u *userIndex) {
	windowStart := u.NewestTs - int64(x.overlap/time.Second)
	for id, ts := range u.Recent {
		if ts < windowStart {
			delete(u.Recent, id)
		}
	}
}

// backfillPage reads the next older page of a user's history.
func (x *Index) backfillPage(ctx context.Context, u *userIndex) error {
	x.mu.Lock()
	user, maxTs := u.User, u.OldestTs
	x.mu.Unlock()

	p, err := x.api.Listens(ctx, user, MaxListensCount, maxTs)
	if err != nil && !errors.Is(err, ErrNoData) {
		return err
	}

	x.mu.Lock()
	defer x.mu.Unlock()
	if err != nil || len(p.Listens) == 0 {
		u.Complete = true
		x.dirty = true
		x.logger.Info("Listen index complete", "user", user, "listens", u.Listens)
		return nil
	}
	if u.NewestTs == 0 {
		// The first page is the newest; record it first so its listens land in Recent.
		u.NewestTs = p.Listens[0].ListenedAt
	}
	for _, l := range p.Listens {
		x.count(u, l)
	}
	u.OldestTs = p.Listens[len(p.Listens)-1].ListenedAt
	if u.Listens%(20*MaxListensCount) < len(p.Listens) {
		x.logger.Info("Reading listen history", "user", user, "listens", u.Listens)
	}
	return nil
}

// update fetches listens newer than the user's newest, re-reading the overlap window.
func (x *Index) update(ctx context.Context, u *userIndex) error {
	x.mu.Lock()
	user := u.User
	minTs := max(u.NewestTs-int64(x.overlap/time.Second), 0)
	x.mu.Unlock()

	for page := 0; page < maxListenPages; page++ {
		p, err := x.api.ListensAfter(ctx, user, MaxListensCount, minTs)
		if errors.Is(err, ErrNoData) {
			break
		}
		if err != nil {
			return err
		}
		x.mu.Lock()
		for _, l := range p.Listens {
			x.count(u, l)
		}
		x.mu.Unlock()
		if len(p.Listens) < MaxListensCount {
			break
		}
		minTs = p.Listens[0].ListenedAt // newest of this page
		if err := x.sleep(ctx, x.pace); err != nil {
			return err
		}
	}

	x.mu.Lock()
	x.pruneRecent(u)
	u.updated = x.now()
	x.mu.Unlock()
	return nil
}

// next picks the next job: an update that is due, else a page of an unfinished history.
func (x *Index) next() (u *userIndex, backfill bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	now := x.now()
	for _, k := range x.order {
		u := x.users[k]
		if u.NewestTs > 0 && now.Sub(u.updated) >= x.updateEvery {
			return u, false
		}
	}
	for _, k := range x.order {
		if u := x.users[k]; !u.Complete {
			return u, true
		}
	}
	return nil, false
}

// Run keeps the index up to date until ctx ends, then saves it.
func (x *Index) Run(ctx context.Context) {
	defer x.saveIfDirty(true)
	for ctx.Err() == nil {
		u, backfill := x.next()
		wait := x.pace
		if u == nil {
			wait = time.Minute // nothing due; check again later
		} else {
			var err error
			if backfill {
				err = x.backfillPage(ctx, u)
			} else {
				err = x.update(ctx, u)
			}
			if err != nil && ctx.Err() == nil {
				x.logger.Debug("Listen index request failed; retrying later", "user", u.User, "error", err)
				wait = x.retryAfter
			}
		}
		x.saveIfDirty(false)
		if x.sleep(ctx, wait) != nil {
			return
		}
	}
}

func (x *Index) saveIfDirty(force bool) {
	x.mu.Lock()
	due := x.dirty && (force || x.now().Sub(x.lastSave) >= x.saveEvery)
	x.mu.Unlock()
	if !due {
		return
	}
	if err := x.Save(); err != nil {
		x.logger.Warn("Couldn't save the listen index", "path", x.path, "error", err)
	}
}

type indexFile struct {
	Version int          `json:"version"`
	Users   []*userIndex `json:"users"`
}

// indexVersion changes whenever counting changes; an older file is discarded and rebuilt.
// 2: artists count only the main artist, not features.
const indexVersion = 2

// Save writes the index to its path atomically.
func (x *Index) Save() error {
	if x.path == "" {
		return nil
	}
	x.mu.Lock()
	f := indexFile{Version: indexVersion}
	for _, k := range x.order {
		u := x.users[k]
		u.Artists = u.tallies[EntityArtists].list
		u.Releases = u.tallies[EntityReleases].list
		u.Recordings = u.tallies[EntityRecordings].list
		f.Users = append(f.Users, u)
	}
	// Encode while holding the lock: the lists are shared with the tallies.
	tmp, err := os.CreateTemp(filepath.Dir(x.path), ".listenbrainz-index-*")
	if err != nil {
		x.mu.Unlock()
		return err
	}
	zw := gzip.NewWriter(tmp)
	err = json.NewEncoder(zw).Encode(f)
	if err == nil {
		x.dirty = false
		x.lastSave = x.now()
	}
	x.mu.Unlock()

	if err == nil {
		err = zw.Close()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), x.path)
	}
	if err != nil {
		os.Remove(tmp.Name())
		x.mu.Lock()
		x.dirty = true
		x.mu.Unlock()
	}
	return err
}

// Load reads a saved index. A missing file is not an error.
func (x *Index) Load() error {
	if x.path == "" {
		return nil
	}
	file, err := os.Open(x.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	zr, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	var f indexFile
	if err := json.NewDecoder(zr).Decode(&f); err != nil {
		return err
	}
	if f.Version != indexVersion {
		return fmt.Errorf("unsupported index version %d", f.Version)
	}

	x.mu.Lock()
	defer x.mu.Unlock()
	x.users = make(map[string]*userIndex, len(f.Users))
	x.order = x.order[:0]
	for _, u := range f.Users {
		u.init()
		k := strings.ToLower(u.User)
		x.users[k] = u
		x.order = append(x.order, k)
	}
	x.lastSave = x.now()
	return nil
}
