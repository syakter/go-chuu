package listenbrainz

import (
	"context"
	"sort"
	"strings"
	"sync"

	apperrors "github.com/syakter/go-chuu/internal/errors"
	"github.com/syakter/go-chuu/internal/music"
	"github.com/syakter/go-chuu/internal/types"
)

// artistTally is one artist's listens across the group.
type artistTally struct {
	name    string
	total   int
	perUser map[string]int // lowercased username -> listens
}

// GetGroupRecommendations returns artists the rest of the group plays a lot that username
// barely plays. Same scoring as the Last.fm client: group listens / (user listens + 1), only for
// artists at least two other members have in their top 100.
func (c *Client) GetGroupRecommendations(ctx context.Context, username, period string) ([]types.RecommendedArtist, error) {
	tallies := make(map[string]*artistTally)
	var mu sync.Mutex

	err := c.eachUser(ctx, "", "recommendations", func(user string) error {
		list, err := c.topEntries(ctx, user, EntityArtists, period, recArtists)
		if err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		for _, e := range list {
			key := normalize(e.Artist)
			t, ok := tallies[key]
			if !ok {
				t = &artistTally{name: e.Artist, perUser: make(map[string]int)}
				tallies[key] = t
			}
			t.total += e.Count
			t.perUser[strings.ToLower(user)] = e.Count
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	target := strings.ToLower(username)
	var recs []types.RecommendedArtist
	for _, t := range tallies {
		userPlays, hasUser := t.perUser[target]
		others := len(t.perUser)
		if hasUser {
			others--
		}
		if others < 2 {
			continue
		}
		groupPlays := t.total - userPlays
		recs = append(recs, types.RecommendedArtist{
			Name:          t.name,
			GroupTotal:    groupPlays,
			UserPlaycount: userPlays,
			Score:         float64(groupPlays) / float64(userPlays+1),
		})
	}
	sortRecs(recs)

	// The period's top 100 misses artists the user plays only a little, which would show as 0.
	// Recheck the best candidates against the user's all-time top artists.
	if len(recs) > recRecheck {
		recs = recs[:recRecheck]
	}
	if allTime, err := c.allTime(ctx, username, EntityArtists); err == nil {
		for i := range recs {
			if n := allTime.find(recs[i].Name, ""); n > recs[i].UserPlaycount {
				recs[i].UserPlaycount = n
				recs[i].Score = float64(recs[i].GroupTotal) / float64(n+1)
			}
		}
		sortRecs(recs)
	} else {
		c.logger.Warn("Could not recheck recommendations", "user", username, "error", err)
	}

	if len(recs) > recResults {
		recs = recs[:recResults]
	}
	return recs, nil
}

func sortRecs(recs []types.RecommendedArtist) {
	sort.Slice(recs, func(i, j int) bool {
		if recs[i].Score != recs[j].Score {
			return recs[i].Score > recs[j].Score
		}
		return normalize(recs[i].Name) < normalize(recs[j].Name)
	})
}

// GetHiddenGem returns artists username plays a lot that the rest of the group doesn't.
func (c *Client) GetHiddenGem(ctx context.Context, username, period string) ([]types.HiddenGemArtist, error) {
	mine, err := c.topEntries(ctx, username, EntityArtists, period, recArtists)
	if err != nil {
		return nil, userError("get top artists", username, err)
	}
	if len(mine) == 0 {
		return nil, nil
	}

	gems := make([]types.HiddenGemArtist, 0, len(mine))
	for _, e := range mine {
		gems = append(gems, types.HiddenGemArtist{Name: e.Artist, UserPlaycount: e.Count})
	}

	// Count everyone else's listens to each of the user's artists. Using all-time lists (rather
	// than the period's top 100) mirrors the Last.fm client's recheck, so an artist someone else
	// plays a little isn't mistaken for a gem.
	var mu sync.Mutex
	err = c.eachUser(ctx, username, "hidden gems", func(user string) error {
		list, err := c.allTime(ctx, user, EntityArtists)
		if err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		for i := range gems {
			if n := list.find(gems[i].Name, ""); n > 0 {
				gems[i].OthersTotal += n
				gems[i].OthersCount++
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	for i := range gems {
		gems[i].Score = float64(gems[i].UserPlaycount) / float64(gems[i].OthersTotal+1)
	}
	sort.Slice(gems, func(i, j int) bool {
		if gems[i].Score != gems[j].Score {
			return gems[i].Score > gems[j].Score
		}
		return normalize(gems[i].Name) < normalize(gems[j].Name)
	})
	if len(gems) > gemResults {
		gems = gems[:gemResults]
	}
	return gems, nil
}

// GetAffinity ranks every other user by how similar their top artists are to username's.
func (c *Client) GetAffinity(ctx context.Context, username, period string) ([]types.AffinityScore, error) {
	// Same rule as the Last.fm client: a day of listening is too little for a meaningful score.
	if is24HourPeriod(period) {
		return nil, apperrors.NewValidationError("affinity needs at least a week of listening data — try 7d")
	}

	vectors := make(map[string]map[string]int)
	canonical := make(map[string]string)
	display := make(map[string]string)
	var mu sync.Mutex
	var targetErr error

	err := c.eachUser(ctx, "", "affinity", func(user string) error {
		list, err := c.topEntries(ctx, user, EntityArtists, period, music.AffinityArtistLimit)
		isTarget := strings.EqualFold(user, username)
		if err != nil {
			if isTarget {
				mu.Lock()
				targetErr = err
				mu.Unlock()
			}
			return err
		}

		vector := make(map[string]int, len(list))
		mu.Lock()
		defer mu.Unlock()
		for _, e := range list {
			key := normalize(e.Artist)
			vector[key] = e.Count
			if _, ok := canonical[key]; !ok || isTarget {
				canonical[key] = e.Artist
			}
		}
		vectors[strings.ToLower(user)] = vector
		display[strings.ToLower(user)] = user
		return nil
	})
	if err != nil {
		return nil, err
	}
	if targetErr != nil {
		return nil, userError("get listening data", username, targetErr)
	}

	return music.ComputeAffinity(username, vectors, canonical, display), nil
}

// FetchGroupRecapData gathers each user's top artists plus the group's top albums and tracks.
func (c *Client) FetchGroupRecapData(ctx context.Context, period string) (*types.GroupRecapData, error) {
	if period == "" {
		period = "7d"
	}

	var users []types.UserRecapEntry
	var mu sync.Mutex

	err := c.eachUser(ctx, "", "recap", func(user string) error {
		list, err := c.topEntries(ctx, user, EntityArtists, period, recapArtists)
		if err != nil {
			return err
		}
		e := types.UserRecapEntry{Username: user}
		for _, a := range list {
			e.TopArtists = append(e.TopArtists, a.Artist)
			e.TotalPlays += a.Count
		}
		if e.TotalPlays > 0 {
			mu.Lock()
			users = append(users, e)
			mu.Unlock()
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Slice(users, func(i, j int) bool {
		if users[i].TotalPlays != users[j].TotalPlays {
			return users[i].TotalPlays > users[j].TotalPlays
		}
		return strings.ToLower(users[i].Username) < strings.ToLower(users[j].Username)
	})

	albums, err := c.GetTopAlbumsAcrossUsers(ctx, period, 10)
	if err != nil {
		c.logger.Warn("Could not fetch group top albums for recap", "error", err)
	}
	tracks, err := c.GetTopTracksAcrossUsers(ctx, period, 10)
	if err != nil {
		c.logger.Warn("Could not fetch group top tracks for recap", "error", err)
	}

	return &types.GroupRecapData{Period: period, Users: users, TopAlbums: albums, TopTracks: tracks}, nil
}
