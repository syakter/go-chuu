// Package music defines what the bot needs from a listening-data service, so commands can run
// against Last.fm or ListenBrainz without knowing which one is configured.
package music

import (
	"context"

	"github.com/syakter/go-chuu/internal/types"
)

// Provider is a source of listening data for every configured user. Periods are the
// user-facing strings the command parser accepts (24h, 7d, 1m, 3m, 6m, 1y, overall); each
// provider maps them onto whatever its API supports.
type Provider interface {
	GetNowPlaying(ctx context.Context) (map[string]string, error)
	GetUserRecentTracks(ctx context.Context, username string, limit int) ([]string, error)

	GetUserTopTracks(ctx context.Context, username, period string, limit int) ([]string, error)
	GetUserTopAlbums(ctx context.Context, username, period string, limit int) ([]string, error)
	GetUserTopArtists(ctx context.Context, username, period string, limit int) ([]string, error)
	GetUserTopArtistsWithPlaycounts(ctx context.Context, username, period string, limit int) ([]types.ArtistPlay, error)
	GetUserTopGenres(ctx context.Context, username, period string, limit int) ([]types.GenreCount, error)
	GetUserTopAlbumsByArtist(ctx context.Context, username, artistName string, limit int) ([]string, error)
	GetUserTopTracksByArtist(ctx context.Context, username, artistName string, limit int) ([]string, error)

	GetArtistScrobbles(ctx context.Context, artistName string) ([]types.UserCount, error)
	GetAlbumScrobbles(ctx context.Context, artistName, albumName string) ([]types.UserCount, error)
	GetTrackScrobbles(ctx context.Context, artistName, trackName string) ([]types.UserCount, error)

	GetWeeklyLeaderboard(ctx context.Context) ([]types.LeaderboardEntry, error)
	GetTopAlbumsAcrossUsers(ctx context.Context, period string, limit int) ([]types.AlbumCount, error)
	GetTopTracksAcrossUsers(ctx context.Context, period string, limit int) ([]types.TrackCount, error)

	GetGroupRecommendations(ctx context.Context, username, period string) ([]types.RecommendedArtist, error)
	GetHiddenGem(ctx context.Context, username, period string) ([]types.HiddenGemArtist, error)
	GetAffinity(ctx context.Context, username, period string) ([]types.AffinityScore, error)
	FetchGroupRecapData(ctx context.Context, period string) (*types.GroupRecapData, error)
}

// LastPlayedProvider is implemented by providers whose "playing now" can lag (ListenBrainz's
// Spotify import), so !np can show each user's latest listen when nobody appears to be playing.
type LastPlayedProvider interface {
	// GetLastPlayed returns each user's most recent listen, most recent first. Users without
	// listens are left out.
	GetLastPlayed(ctx context.Context) ([]types.LastPlayed, error)
}
