package types

import (
	"encoding/json"
	"strconv"
	"time"
)

// User statistics types
// LastPlayed is a user's most recent listen and when it was played.
type LastPlayed struct {
	Username string
	Track    string // "Artist - Track"
	At       time.Time
}

type UserCount struct {
	Username  string `json:"username"`
	Playcount int    `json:"playcount"`
}

type AlbumCount struct {
	AlbumName string `json:"album_name"`
	Playcount int    `json:"playcount"`  // Total scrobbles across all users
	UserCount int    `json:"user_count"` // Number of users who have this album in their top list
}

type TrackCount struct {
	TrackName string `json:"track_name"`
	Playcount int    `json:"playcount"`  // Total scrobbles across all users
	UserCount int    `json:"user_count"` // Number of users who have this track in their top list
}

type RecommendedArtist struct {
	Name          string  `json:"name"`
	GroupTotal    int     `json:"group_total"`
	UserPlaycount int     `json:"user_playcount"`
	Score         float64 `json:"score"`
}

type HiddenGemArtist struct {
	Name          string  `json:"name"`
	UserPlaycount int     `json:"user_playcount"`
	OthersTotal   int     `json:"others_total"`
	OthersCount   int     `json:"others_count"`
	Score         float64 `json:"score"`
}

// ArtistPlay is a single artist with the playcount a user has for it
type ArtistPlay struct {
	Name      string `json:"name"`
	Playcount int    `json:"playcount"`
}

// AffinityScore is one other user's taste similarity to the target user
type AffinityScore struct {
	Username    string   `json:"username"`
	Score       float64  `json:"score"`        // cosine similarity, 0.0–1.0
	SharedCount int      `json:"shared_count"` // artists present in both top lists
	TopShared   []string `json:"top_shared"`   // canonical artist names, strongest contribution first
}

// Chart types
type Album struct {
	Name   string `json:"name"`
	Artist string `json:"artist"`
	Image  string `json:"image"`
}

type Track struct {
	TrackName string `json:"track_name"`
	Artist    string `json:"artist"`
}

// Command types
type CommandType string

const (
	CommandHelp           CommandType = "help"
	CommandUptime         CommandType = "uptime"
	CommandChart          CommandType = "chart"
	CommandNowPlaying     CommandType = "np"
	CommandTopTracks      CommandType = "track"
	CommandTopAlbums      CommandType = "top"
	CommandTopArtists     CommandType = "ta"
	CommandRecentTracks   CommandType = "rp"
	CommandLeaderboard    CommandType = "leaderboard"
	CommandArtistFans     CommandType = "artist"
	CommandAlbumFans      CommandType = "album"
	CommandTrackFans      CommandType = "trackfans"
	CommandTopAlbumsAll   CommandType = "kga"
	CommandTopTracksAll   CommandType = "kgt"
	CommandDisco          CommandType = "disco"
	CommandDiscoveryTrack CommandType = "dt"
	CommandRecommend      CommandType = "rec"
	CommandHiddenGem      CommandType = "hidden"
	CommandProfile        CommandType = "profile"
	CommandTopGenres      CommandType = "genres"
	CommandVibe           CommandType = "vibe"
	CommandAIRec          CommandType = "airec"
	CommandRecap          CommandType = "recap"
	CommandAffinity       CommandType = "affinity"
	CommandLogs           CommandType = "logs"
	CommandSpotify        CommandType = "spotify"
	CommandUnknown        CommandType = "unknown"
)

// Command represents a parsed user command
type Command struct {
	Type      CommandType `json:"type"`
	User      string      `json:"user,omitempty"`
	Period    string      `json:"period,omitempty"`
	Artist    string      `json:"artist,omitempty"`
	Album     string      `json:"album,omitempty"`
	Track     string      `json:"track,omitempty"`
	Limit     int         `json:"limit,omitempty"`
	ChartSize int         `json:"chart_size,omitempty"`
	Action    string      `json:"action,omitempty"` // sub-command, e.g. !spotify link
	Link      string      `json:"link,omitempty"`   // a pasted address, e.g. for !spotify
	RawInput  string      `json:"raw_input"`
}

// Response types
type BotResponse struct {
	Type    ResponseType `json:"type"`
	Content string       `json:"content,omitempty"`
	File    *FileUpload  `json:"file,omitempty"`
	Error   string       `json:"error,omitempty"`
}

type ResponseType string

const (
	ResponseTypeText  ResponseType = "text"
	ResponseTypeFile  ResponseType = "file"
	ResponseTypeError ResponseType = "error"
)

type FileUpload struct {
	Filename string   `json:"filename"`
	Path     string   `json:"path"`
	Channels []string `json:"channels"`
	Title    string   `json:"title"`
}

// Statistics types
type UserStats struct {
	Username       string    `json:"username"`
	TotalScrobbles int       `json:"total_scrobbles"`
	LastUpdated    time.Time `json:"last_updated"`
}

type LeaderboardEntry struct {
	Username   string    `json:"username"`
	Scrobbles  int       `json:"scrobbles"`
	Rank       int       `json:"rank"`
	PeriodFrom time.Time `json:"period_from"`
	PeriodTo   time.Time `json:"period_to"`
}

// Cache types
type CacheKey struct {
	Type   string `json:"type"`
	User   string `json:"user,omitempty"`
	Period string `json:"period,omitempty"`
	Artist string `json:"artist,omitempty"`
	Album  string `json:"album,omitempty"`
	Track  string `json:"track,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

func (c CacheKey) String() string {
	return c.Type + ":" + c.User + ":" + c.Period + ":" + c.Artist + ":" + c.Album + ":" + c.Track + ":" + strconv.Itoa(c.Limit)
}

type CacheEntry struct {
	Key       CacheKey  `json:"key"`
	Data      []byte    `json:"data"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
}

// Implement MarshalJSON for cacheable types
type UserCounts []UserCount

func (uc UserCounts) MarshalJSON() ([]byte, error) {
	return json.Marshal([]UserCount(uc))
}

type StringSlice []string

func (ss StringSlice) MarshalJSON() ([]byte, error) {
	return json.Marshal([]string(ss))
}

type LeaderboardEntries []LeaderboardEntry

func (le LeaderboardEntries) MarshalJSON() ([]byte, error) {
	return json.Marshal([]LeaderboardEntry(le))
}

type AlbumCounts []AlbumCount

func (ac AlbumCounts) MarshalJSON() ([]byte, error) {
	return json.Marshal([]AlbumCount(ac))
}

type TrackCounts []TrackCount

func (tc TrackCounts) MarshalJSON() ([]byte, error) {
	return json.Marshal([]TrackCount(tc))
}

type RecommendedArtists []RecommendedArtist

func (ra RecommendedArtists) MarshalJSON() ([]byte, error) {
	return json.Marshal([]RecommendedArtist(ra))
}

type HiddenGemArtists []HiddenGemArtist

func (hg HiddenGemArtists) MarshalJSON() ([]byte, error) {
	return json.Marshal([]HiddenGemArtist(hg))
}

type ArtistPlays []ArtistPlay

func (ap ArtistPlays) MarshalJSON() ([]byte, error) {
	return json.Marshal([]ArtistPlay(ap))
}

type GenreCount struct {
	Name  string `json:"name"`
	Score int    `json:"score"`
}

type GenreCounts []GenreCount

func (gc GenreCounts) MarshalJSON() ([]byte, error) {
	return json.Marshal([]GenreCount(gc))
}

// UserRecapEntry holds per-user listening data for a recap period.
type UserRecapEntry struct {
	Username   string
	TopArtists []string // names of top artists by playcount
	TotalPlays int      // sum of top-artist playcounts (proxy for activity)
}

// GroupRecapData holds aggregated group listening data for a recap period.
type GroupRecapData struct {
	Period    string
	Users     []UserRecapEntry // sorted by TotalPlays descending
	TopAlbums []AlbumCount     // top 10 albums across the group
	TopTracks []TrackCount     // top 10 tracks across the group
}
